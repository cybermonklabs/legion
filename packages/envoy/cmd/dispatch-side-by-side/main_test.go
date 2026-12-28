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
