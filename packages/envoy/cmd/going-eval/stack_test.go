package main

import (
	"context"
	"os/exec"
	"strings"
	"testing"
	"time"
)

func TestAServerThatExitsWhileItStartsFailsItsStart(t *testing.T) {
	binary, err := exec.LookPath("true")
	if err != nil {
		t.Skip("no true binary to stand in for a server that exits")
	}
	ctx, cancel := context.WithTimeout(t.Context(), time.Minute)
	defer cancel()
	started := time.Now()
	server, err := startServer(ctx, serverSettings{binary: binary}, t.TempDir(), "postgres://unused", "http://unused")
	if err == nil {
		server.stop()
		t.Fatal("a server that exited at once started")
	}
	if !strings.Contains(err.Error(), "exited while it started") || time.Since(started) > 30*time.Second {
		t.Fatalf("the start answered %v after %s, want the exit named within seconds", err, time.Since(started))
	}
}
