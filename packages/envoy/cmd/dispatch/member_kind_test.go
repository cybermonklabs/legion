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
	if _, err := database.Pool.Exec(ctx, `
		insert into projects (key, name, default_assignee) values ('OWNED', 'Owned', $1)
	`, member); err != nil {
		t.Fatal(err)
	}
	if _, err := database.Pool.Exec(ctx, `insert into access_groups (name, owner) values ('member-crew', $1)`, member); err != nil {
		t.Fatal(err)
	}
	run(2, "projects: OWNED and groups: member-crew", member, "limited")
	state(member, "full", true)
	// Move both kinds of ownership to a different signed-in full member and retry.
	if _, err := database.Pool.Exec(ctx, `insert into people (email) values ($1)`, newbie); err != nil {
		t.Fatal(err)
	}
	if _, err := database.Pool.Exec(ctx, `update projects set owner = $1 where key = 'OWNED'`, newbie); err != nil {
		t.Fatal(err)
	}
	if _, err := database.Pool.Exec(ctx, `update access_groups set owner = $1 where name = 'member-crew'`, newbie); err != nil {
		t.Fatal(err)
	}
	run(0, "set member@example.com to limited", member, "limited")
	state(member, "restricted", true)
	const preregistered = "preregistered@example.com"
	run(0, "set preregistered@example.com to limited", preregistered, "limited")
	state(preregistered, "restricted", false)
	run(2, "must be full or limited", "wrong-kind@example.com", "restricted")
	run(2, memberKindUsage, "missing-kind@example.com")
	run(2, "email", "not-email", "full")
	var count int
	if err := database.Pool.QueryRow(ctx, `select count(*) from people`).Scan(&count); err != nil || count != 3 {
		t.Fatalf("after refused commands: %d people (%v), want just the three members", count, err)
	}
}

// An admin's member-kind of a signed-in person, naming the kind their row holds already, registers
// them: the command writes the registration, keeps the kind and the sign-in, and says it wrote; only
// the repeat, once the registration stands, says nothing was written, and leaves it as it was.
func TestMemberKindCommandRecordsTheRegistration(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	database := storetest.Open(t)
	const person = "signed-in@example.com"
	if _, err := database.Pool.Exec(ctx, `insert into people (email) values ($1)`, person); err != nil {
		t.Fatal(err)
	}
	env := envGetter(map[string]string{"DATABASE_URL": database.Pool.Config().ConnString(), "DISPATCH_NATS_DISABLED": "1"})
	run := func(args ...string) string {
		t.Helper()
		var stdout, stderr bytes.Buffer
		if code := runSubcommand(ctx, append([]string{"member-kind"}, args...), env, &stdout, &stderr); code != 0 {
			t.Fatalf("member-kind %q: exit %d, output %q; want exit 0", args, code, stdout.String()+stderr.String())
		}
		return stdout.String() + stderr.String()
	}
	row := func() (kind string, signedIn time.Time, registered *time.Time) {
		t.Helper()
		if err := database.Pool.QueryRow(ctx, `select member_kind, signed_in_at, registered_at from people where email = $1`, person).Scan(&kind, &signedIn, &registered); err != nil {
			t.Fatal(err)
		}
		return kind, signedIn, registered
	}
	kind, signedIn, registered := row()
	if kind != "full" || registered != nil {
		t.Fatalf("before the command: kind %q, registered %v; want a full row with no registration", kind, registered)
	}
	if out := run(person, "full"); !strings.Contains(out, "set "+person+" to full") || strings.Contains(out, "nothing written") {
		t.Fatalf("the registration of the kind the row holds printed %q, want it to say it set %s to full", out, person)
	}
	kind, at, first := row()
	if kind != "full" || first == nil || !at.Equal(signedIn) {
		t.Fatalf("after the command: kind %q, signed in at %v, registered %v; want full, signed in at %v, registered", kind, at, first, signedIn)
	}
	if out := run(person, "full"); !strings.Contains(out, "nothing written") {
		t.Fatalf("the repeat printed %q, want it to say nothing was written", out)
	}
	if _, _, again := row(); again == nil || !again.Equal(*first) {
		t.Fatalf("after the repeat: registered %v, want %v as before", again, *first)
	}
}
