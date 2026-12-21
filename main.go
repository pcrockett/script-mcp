package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"log/slog"
	"net/http"
	"os"
	"os/signal"
	"syscall"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

const version = "0.1.0"

func newLogger(debug bool) *slog.Logger {
	level := slog.LevelInfo
	if debug {
		level = slog.LevelDebug
	}
	return slog.New(slog.NewTextHandler(os.Stderr, &slog.HandlerOptions{Level: level}))
}

func main() {
	if err := run(); err != nil {
		fmt.Fprintln(os.Stderr, "script-mcp:", err)
		os.Exit(1)
	}
}

func run() error {
	envAddr := envString("SCRIPT_MCP_ADDR", defaultAddr)
	envToolsDir := resolveToolsDir()
	envTimeout, err := envDuration("SCRIPT_MCP_TIMEOUT", defaultTimeout)
	if err != nil {
		fmt.Fprintln(os.Stderr, "script-mcp:", err)
	}
	envDebug, err := envBool("SCRIPT_MCP_DEBUG", false)
	if err != nil {
		fmt.Fprintln(os.Stderr, "script-mcp:", err)
	}

	addr := flag.String("addr", envAddr, "listen address (env: SCRIPT_MCP_ADDR)")
	toolsDir := flag.String("tools-dir", envToolsDir, "directory of executable tool scripts (env: SCRIPT_MCP_TOOLS_DIR)")
	timeout := flag.Duration("timeout", envTimeout, "per-call execution timeout (env: SCRIPT_MCP_TIMEOUT)")
	debug := flag.Bool("debug", envDebug, "enable debug logging (env: SCRIPT_MCP_DEBUG)")
	flag.Parse()

	if *timeout <= 0 {
		return fmt.Errorf("--timeout must be positive, got %s", *timeout)
	}

	logger := newLogger(*debug)
	slog.SetDefault(logger)

	s := newScriptServer(*toolsDir, *timeout, logger)
	defer s.shutdown()
	if _, err := s.syncTools(context.Background()); err != nil {
		logger.Warn("initial tools dir sync failed", "dir", *toolsDir, "err", err)
	}

	mcpHandler := mcp.NewStreamableHTTPHandler(func(*http.Request) *mcp.Server { return s.server }, &mcp.StreamableHTTPOptions{
		Stateless:    true,
		JSONResponse: true,
	})
	mux := http.NewServeMux()
	mux.Handle("/mcp", s.syncOnToolsList(mcpHandler))

	srv := &http.Server{
		Addr:              *addr,
		Handler:           mux,
		ReadHeaderTimeout: 10 * time.Second,
		ReadTimeout:       30 * time.Second,
		IdleTimeout:       120 * time.Second,
	}

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	errCh := make(chan error, 1)
	go func() {
		logger.Info("serving", "addr", *addr, "tools-dir", *toolsDir, "timeout", *timeout)
		errCh <- srv.ListenAndServe()
	}()

	select {
	case err := <-errCh:
		if err != nil && !errors.Is(err, http.ErrServerClosed) {
			return err
		}
	case <-ctx.Done():
		// Kill in-flight tool calls first so Shutdown does not wait on them.
		s.shutdown()
	}

	shutdownCtx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	if err := srv.Shutdown(shutdownCtx); err != nil {
		return fmt.Errorf("shutdown: %w", err)
	}
	return nil
}
