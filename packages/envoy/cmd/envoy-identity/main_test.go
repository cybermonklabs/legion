package main

import (
	"bytes"
	"context"
	"strings"
	"testing"
)

func TestEachCommandGoesToItsOwnPart(t *testing.T) {
	for _, row := range []struct {
		name string
		args []string
		code int
		says string
	}{
		{"the issuer, refusing a start with none of its flags", []string{"issuer"}, 2, "envoy-identity issuer: --key, --url and --listen are required"},
		{"the STS writer, refusing a start with none of its flags", []string{"sts"}, 2, "envoy-identity sts: --audience is required"},
		{"the issuer's usage", []string{"issuer", "--help"}, 0, "usage: envoy-identity issuer"},
		{"the STS writer's usage", []string{"sts", "--help"}, 0, "usage: envoy-identity sts"},
	} {
		t.Run(row.name, func(t *testing.T) {
			var stdout, stderr bytes.Buffer
			code := run(context.Background(), row.args, &stdout, &stderr)
			if code != row.code || !strings.HasPrefix(stderr.String(), row.says) {
				t.Fatalf("envoy-identity %q exited %d with:\n%s\nwant %d and a start of %q", row.args, code, stderr.String(), row.code, row.says)
			}
		})
	}
}

func TestTheVersionHelpAndWordsItDoesNotTake(t *testing.T) {
	var stdout, stderr bytes.Buffer
	if code := run(context.Background(), []string{"--version"}, &stdout, &stderr); code != 0 || !strings.HasPrefix(stdout.String(), "envoy-identity ") || stderr.Len() != 0 {
		t.Fatalf("--version exited %d with %q and %q, want 0 and envoy-identity <release>", code, stdout.String(), stderr.String())
	}
	for _, row := range []struct {
		args []string
		code int
	}{
		{[]string{"--help"}, 0},
		{nil, 2},
		{[]string{"session"}, 2},
		{[]string{"--version", "issuer"}, 2},
	} {
		var stdout, stderr bytes.Buffer
		code := run(context.Background(), row.args, &stdout, &stderr)
		for _, usage := range []string{"usage: envoy-identity --version", "usage: envoy-identity issuer", "usage: envoy-identity sts"} {
			if !strings.Contains(stderr.String(), usage) {
				t.Errorf("envoy-identity %q printed no %q:\n%s", row.args, usage, stderr.String())
			}
		}
		if code != row.code || (row.code == 2) != strings.Contains(stderr.String(), "the command is issuer or sts") {
			t.Errorf("envoy-identity %q exited %d, want %d, naming the commands only where it refuses:\n%s", row.args, code, row.code, stderr.String())
		}
	}
}
