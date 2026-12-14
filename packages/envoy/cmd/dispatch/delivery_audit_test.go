package main

import (
	"bytes"
	"context"
	"net/url"
	"strings"
	"testing"
)

// `envoy-dispatch delivery-audit` answers -h and --help with the usage, which names both modes
// and their flags, and refuses each bad argument with exit 2 naming it, before it reads
// DATABASE_URL: every refusal below runs with an unreachable database set, so one that reached it
// would exit 1. With good arguments, a missing DATABASE_URL exits 1 naming it, and a database it
// cannot reach exits 1 with no password in what it prints. No database is needed.
func TestDeliveryAuditAnswersHelpAndRefusesBadArguments(t *testing.T) {
	t.Parallel()
	// marker is the URL's password: an unreachable database's error must not print it.
	const marker = "audit-7f3c-marker"
	dsn := url.URL{Scheme: "postgres", User: url.UserPassword("audit", marker), Host: "127.0.0.1:1", Path: "/none", RawQuery: "sslmode=disable&connect_timeout=1"}
	unreachable := map[string]string{"DATABASE_URL": dsn.String()}
	run := func(env map[string]string, args ...string) (int, string, string) {
		var stdout, stderr bytes.Buffer
		code := runSubcommand(context.Background(), newProcessIdentity(), append([]string{"delivery-audit"}, args...), envGetter(env), &stdout, &stderr)
		return code, stdout.String(), stderr.String()
	}
	const (
		from    = "2026-10-01T00:00:00Z"
		to      = "2026-11-01T00:00:00Z"
		comment = "03207432-749f-4211-9607-e378dc636807"
	)

	for _, args := range [][]string{{"--help"}, {"-h"}, {"comments", "--help"}, {"trace", "-h"}} {
		code, stdout, stderr := run(unreachable, args...)
		if code != 2 || stdout != "" {
			t.Errorf("delivery-audit %v: exit %d, stdout %q, want exit 2 and nothing on stdout", args, code, stdout)
		}
		for _, want := range []string{
			"envoy-dispatch delivery-audit comments --from <RFC 3339 time> --to <RFC 3339 time>",
			"envoy-dispatch delivery-audit trace --comment <comment uuid>",
			"DATABASE_URL",
		} {
			if !strings.Contains(stderr, want) {
				t.Errorf("delivery-audit %v: the usage %q lacks %q", args, stderr, want)
			}
		}
	}

	for _, refusal := range []struct {
		args   []string
		naming string
	}{
		{nil, "delivery-audit: name a mode, comments or trace"},
		{[]string{"census"}, `delivery-audit: unknown mode "census"`},
		{[]string{"comments", "--to", to}, "delivery-audit comments: --from is required"},
		{[]string{"comments", "--from", from}, "delivery-audit comments: --to is required"},
		{[]string{"trace"}, "delivery-audit trace: --comment is required"},
		{[]string{"comments", "--from", "yesterday", "--to", to}, `delivery-audit comments: --from "yesterday" is not an RFC 3339 time`},
		{[]string{"comments", "--from", from, "--to", "2026-11-01"}, `delivery-audit comments: --to "2026-11-01" is not an RFC 3339 time`},
		{[]string{"comments", "--from", to, "--to", from}, "delivery-audit comments: --from " + to + " is not before --to " + from},
		{[]string{"comments", "--from", from, "--to", from}, "delivery-audit comments: --from " + from + " is not before --to " + from},
		{[]string{"trace", "--comment", "not-a-uuid"}, `delivery-audit trace: --comment "not-a-uuid" is not a uuid`},
		{[]string{"trace", "--comment", comment, "extra"}, `delivery-audit trace: unexpected argument "extra"`},
		{[]string{"trace", "--since", "1h"}, "flag provided but not defined: -since"},
	} {
		code, stdout, stderr := run(unreachable, refusal.args...)
		if code != 2 || stdout != "" || !strings.Contains(stderr, refusal.naming) {
			t.Errorf("delivery-audit %v: exit %d, stdout %q, stderr %q, want exit 2 and a refusal naming %q", refusal.args, code, stdout, stderr, refusal.naming)
		}
	}

	modes := [][]string{{"comments", "--from", from, "--to", to}, {"trace", "--comment", comment}}
	for _, args := range modes {
		for _, env := range []map[string]string{nil, {"DATABASE_URL": " "}} {
			code, stdout, stderr := run(env, args...)
			if code != 1 || stdout != "" || !strings.Contains(stderr, "delivery-audit: DATABASE_URL is required") {
				t.Errorf("delivery-audit %v with DATABASE_URL %q: exit %d, stdout %q, stderr %q, want exit 1 naming DATABASE_URL", args, env["DATABASE_URL"], code, stdout, stderr)
			}
		}
		code, stdout, stderr := run(unreachable, args...)
		if code != 1 || stdout != "" || !strings.Contains(stderr, "delivery-audit "+args[0]+": connect to Postgres at 127.0.0.1:1") {
			t.Errorf("delivery-audit %v on an unreachable database: exit %d, stdout %q, stderr %q, want exit 1 and a connect failure", args, code, stdout, stderr)
		}
		if strings.Contains(stdout+stderr, marker) {
			t.Errorf("delivery-audit %v on an unreachable database printed the URL's password: %q", args, stdout+stderr)
		}
	}
}
