package main

import (
	"strings"
	"testing"
)

func TestVersionStringPrefix(t *testing.T) {
	if got, want := versionString(), "script-mcp "+version; !strings.HasPrefix(got, want) {
		t.Errorf("versionString() = %q, want prefix %q", got, want)
	}
}
