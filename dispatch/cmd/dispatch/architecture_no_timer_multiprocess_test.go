//go:build multiprocess && testhooks

package main

import (
	"testing"

	"github.com/cybermonklabs/legion/dispatch/internal/store/storetest"
	"github.com/cybermonklabs/legion/internal/testkit/testnats"
	"github.com/cybermonklabs/legion/internal/testkit/testwait"
)

// A source the import read at the process's start is not read again while no push or other event
// names it and its last answer is less than a day old: not when that answer is two hours old, past
// the hourly cover the importer once kept, and not over three lease periods of another duty. Each
// lease period here is one second (DISPATCH_TEST_LEASE_INTERVAL), the five minutes of production;
// the importer's hourly mark and its claim each minute keep their production periods.
func TestAnArchitectureSourceReadAtStartIsNotReadAgainWithoutAPush(t *testing.T) {
	t.Parallel()
	dispatchSlots.reserve(t, 1)
	const commit = "3333333333333333333333333333333333333333"
	github := startArchitectureGitHub(t, commit, map[string]map[string]string{
		commit: {"queue.md": "---\ntitle: Queue\n---\nThe queue.\n"},
	})
	database := storetest.Open(t)
	if _, err := database.Pool.Exec(t.Context(), `
		insert into projects (key, name, default_assignee) values ('NOTIMER', 'No timer', 'alice');
		insert into architecture_sources (project_key, repo, branch, enabled, installation_id, created_by)
		values ('NOTIMER', 'acme/notimer', 'main', true, 77, '{"kind":"user","id":"alice"}');
	`); err != nil {
		t.Fatalf("seed the architecture source: %v", err)
	}
	_, natsURL := testnats.Start(t)
	env := githubAppEnv(t, github.server.URL)
	env["DISPATCH_TEST_HOOKS"] = "1"
	env["DISPATCH_TEST_LEASE_INTERVAL"] = "1s"
	process := startDispatchProcessWith(t, database.Pool.Config().ConnString(), dispatchOptions{NATSURL: natsURL, Env: env})
	process.waitHealthy(t)

	imported := func() bool {
		var done bool
		if err := database.Pool.QueryRow(testwait.Context(t), `
			select exists (select from architecture_sources where project_key = 'NOTIMER' and last_commit = $1)
		`, commit).Scan(&done); err != nil {
			t.Fatalf("read the source's import: %v", err)
		}
		return done
	}
	testwait.Eventually(t, "the pass at the process's start to import the source", imported)
	if reads := github.readsOf("acme/notimer"); reads == 0 {
		t.Fatal("the fake served no read of acme/notimer, yet the source holds its commit: the count sees nothing")
	}

	before, passes := github.readsOf("acme/notimer"), countLease(process, leaseRan, "document-compaction")
	if _, err := database.Pool.Exec(testwait.Context(t), `
		update architecture_sources
		set last_sync_at = last_sync_at - interval '2 hours', succeeded_at = succeeded_at - interval '2 hours',
		    answered_at = answered_at - interval '2 hours'
		where project_key = 'NOTIMER'
	`); err != nil {
		t.Fatalf("age the source's last answer past the hourly cover: %v", err)
	}
	testwait.Eventually(t, "three more lease periods, each served by a pass of the document compaction sweep", func() bool {
		return countLease(process, leaseRan, "document-compaction") >= passes+3
	})
	if reads := github.readsOf("acme/notimer") - before; reads != 0 {
		t.Errorf("GitHub served %d requests about acme/notimer after its read at start, with no push; want none", reads)
	}
	var owed bool
	if err := database.Pool.QueryRow(testwait.Context(t), `
		select read_owed_at is not null from architecture_sources where project_key = 'NOTIMER'
	`).Scan(&owed); err != nil {
		t.Fatalf("read the source's owed read: %v", err)
	}
	if owed {
		t.Error("the source is owed a read after its answer at start, with no push; want none owed")
	}
}
