package main

import (
	"bytes"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

func TestMemberKindCommand(t *testing.T) {
	ctx := t.Context()
	database := storetest.Open(t)
	const (
		member = "member@example.com"
		newbie = "newbie@example.com"
	)
	if _, err := database.Pool.Exec(ctx, `insert into people (email) values ($1)`, member); err != nil {
		t.Fatal(err)
	}
	// DISPATCH_NATS_DISABLED=1: this deployment serves no bus, so the command writes no bucket
	// (commandBucket), as the server writes none.
	env := envGetter(map[string]string{"DATABASE_URL": database.Pool.Config().ConnString(), "DISPATCH_NATS_DISABLED": "1"})
	run := func(wantCode int, wantOutput string, args ...string) {
		t.Helper()
		var stdout, stderr bytes.Buffer
		code := runSubcommand(ctx, append([]string{"member-kind"}, args...), env, &stdout, &stderr)
		if out := stdout.String() + stderr.String(); code != wantCode || !strings.Contains(out, wantOutput) {
			t.Fatalf("member-kind %q: exit %d, output %q; want exit %d naming %q", args, code, out, wantCode, wantOutput)
		}
	}
	state := func(email, wantKind string, signedIn bool) time.Time {
		t.Helper()
		var kind string
		var at *time.Time
		if err := database.Pool.QueryRow(ctx, `select member_kind, signed_in_at from people where email = $1`, email).Scan(&kind, &at); err != nil {
			t.Fatal(err)
		}
		if kind != wantKind || (at != nil) != signedIn {
			t.Fatalf("%s: kind %q, sign-in %v, want %q, signed in=%t", email, kind, at, wantKind, signedIn)
		}
		if at == nil {
			return time.Time{}
		}
		return *at
	}
	at := state(member, "full", true)
	run(0, "set member@example.com to limited", " Member@Example.com ", "limited")
	state(member, "restricted", true)
	run(0, "nothing written", member, "limited")
	run(0, "set member@example.com to full", member, "full")
	if got := state(member, "full", true); !got.Equal(at) {
		t.Errorf("member-kind changed the sign-in timestamp from %v to %v", at, got)
	}
	run(0, "set newbie@example.com to limited", newbie, "limited")
	state(newbie, "restricted", false)
	run(2, "must be full or limited", "wrong-kind@example.com", "restricted")
	run(2, memberKindUsage, "missing-kind@example.com")
	run(2, "email", "not-email", "full")
	var count int
	if err := database.Pool.QueryRow(ctx, `select count(*) from people`).Scan(&count); err != nil || count != 2 {
		t.Fatalf("after refused commands: %d people (%v), want just the two members", count, err)
	}
}
