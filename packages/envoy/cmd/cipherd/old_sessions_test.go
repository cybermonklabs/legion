package main

import (
	"bytes"
	"strings"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/store"
	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/store/storetest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
)

func TestTheBinaryCountsOldSessionsAndNamesNone(t *testing.T) {
	t.Parallel()
	ctx := testwait.Context(t)
	binary := buildBroker(t)
	databaseURL := storetest.URL(t)
	st, err := store.Open(ctx, databaseURL)
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	if _, err := st.Pool.Exec(ctx, `insert into sessions_before_token_facts (session, principal) values
		('session-1', 'account:system:serviceaccount:example-ns:example-worker'),
		('session-2', 'account:system:serviceaccount:example-ns:example-worker'),
		('session-2', 'account:system:serviceaccount:other-ns:example-worker'),
		('session-3', 'person:ada@example.com'),
		('session-4', null)`); err != nil {
		t.Fatalf("seed the old sessions: %v", err)
	}
	out := runWithDatabase(t, binary, databaseURL, 0, oldSessionsCommand)
	if want := `old sessions: 4
no principal: 1
several principals, each counted below: 1
person: 1
Dispatch sign-in: 0
machine: 0
workflow: 0
other: 0
service account: 2
  account:system:serviceaccount:example-ns:example-worker: 2
  account:system:serviceaccount:other-ns:example-worker: 1
`; out != want {
		t.Errorf("broker %s printed\n%s\nwant\n%s", oldSessionsCommand, out, want)
	}

	if _, err := st.Pool.Exec(ctx, `drop table sessions_before_token_facts`); err != nil {
		t.Fatal(err)
	}
	if out := runWithDatabase(t, binary, databaseURL, exitUnknown, oldSessionsCommand); !strings.Contains(out, "sessions_before_token_facts") || strings.HasPrefix(out, "old sessions:") {
		t.Errorf("on a database of an earlier build, broker %s printed %q, want the missing table named and no count", oldSessionsCommand, out)
	}
}

func TestOldSessionsTakesNoArgument(t *testing.T) {
	t.Parallel()
	var stdout, stderr bytes.Buffer
	if exit := runSubcommand(t.Context(), []string{oldSessionsCommand, "extra"}, &stdout, &stderr); exit != 2 || stdout.Len() != 0 ||
		!strings.Contains(stderr.String(), "usage: broker "+oldSessionsCommand+", with no argument") {
		t.Errorf("broker %s extra = exit %d, %q, %q; want 2 and the usage line", oldSessionsCommand, exit, stdout.String(), stderr.String())
	}
}
