package main

import (
	"bytes"
	"strings"
	"testing"
)

func TestTheRunRefusesToStartWithoutBothCheckoutsAndAnOutput(t *testing.T) {
	t.Parallel()
	for _, args := range [][]string{
		{"--head", t.TempDir(), "--out", t.TempDir(), "--database-url", "postgres://localhost/postgres"},
		{"--base", t.TempDir(), "--out", t.TempDir(), "--database-url", "postgres://localhost/postgres"},
		{"--base", t.TempDir(), "--head", t.TempDir(), "--database-url", "postgres://localhost/postgres"},
		{"--base", t.TempDir(), "--head", t.TempDir(), "--out", t.TempDir(), "--database-url", "postgres://localhost/postgres", "stray"},
	} {
		var stdout, stderr bytes.Buffer
		if exit := run(t.Context(), args, &stdout, &stderr); exit != 2 || !strings.Contains(stderr.String(), "--base, --head, --out and --database-url") {
			t.Errorf("%q: exit %d, stderr %q; want exit 2 naming what the run needs", args, exit, stderr.String())
		}
	}
}

// A malformed route is refused as the flags are read, before the run builds either side's server.
func TestTheRunRefusesAMalformedRouteBeforeItBuilds(t *testing.T) {
	t.Parallel()
	var stdout, stderr bytes.Buffer
	args := []string{"--base", t.TempDir(), "--head", t.TempDir(), "--out", t.TempDir(), "--database-url", "postgres://localhost/postgres",
		"--route", "GET /api/v2/asks", "--route", "ANY */_test/*"}
	if exit := run(t.Context(), args, &stdout, &stderr); exit != 2 || !strings.Contains(stderr.String(), `the route "ANY */_test/*" is not <METHOD> <pattern>`) ||
		strings.Contains(stderr.String(), "build") {
		t.Errorf("exit %d, stderr %q; want exit 2 naming the malformed route, before any build", exit, stderr.String())
	}
}
