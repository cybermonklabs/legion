//go:build multiprocess && testhooks

package main

import (
	"encoding/json"
	"net/http"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/internal/contracts"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
)

func setKeyLeaseAge(t *testing.T, database *store.Store, key string, age time.Duration) {
	t.Helper()
	tag, err := database.Pool.Exec(t.Context(), `
		update request_keys set leased_at = clock_timestamp() - make_interval(secs => $2)
		where idempotency_key = $1 and status is null and leased_at is not null
	`, key, age.Seconds())
	if err != nil || tag.RowsAffected() != 1 {
		t.Fatalf("set the age of the %s lease: %v, %d affected rows; want one held key", key, err, tag.RowsAffected())
	}
}

const leaseMargin = 10 * time.Second

func TestAKeyedWriteAProcessDiedRunningIsTakenOverOnceItsLeaseLapses(t *testing.T) {
	t.Parallel()
	dispatchSlots.reserve(t, 2)
	pair := startPair(t, nil)
	project := uniqueProjectKey(t, "KIL")
	pair.a.createProject(t, project, "Killed mid-write")
	issue, _ := pair.a.createIssueIn(t, project, "A write a process died running", "spec")
	path := "/api/v1/issues/" + issue + "/comments"
	const body = `{"body":"Made once, whoever makes it."}`
	pair.a.call(t, http.MethodPost, "/api/v1/writes/_test/slow",
		`{"method":"POST","path":"`+path+`","delay_ms":600000}`, http.StatusOK)

	first := make(chan error, 1)
	go func() {
		_, err := pair.a.trySend(http.MethodPost, path, body, asKeyed(dispatchTestLogin, "killed-press"))
		first <- err
	}()
	testwait.Eventually(t, "process A to acquire the unfinished key lease", func() bool {
		var leased bool
		if err := pair.database.Pool.QueryRow(t.Context(), `
			select exists (select from request_keys where idempotency_key = 'killed-press' and status is null and leased_at is not null)
		`).Scan(&leased); err != nil {
			t.Fatal(err)
		}
		return leased
	})
	if err := pair.a.Cmd.Process.Kill(); err != nil {
		t.Fatalf("kill process A: %v", err)
	}
	testwait.Receive(t, "the holder process exit", pair.a.Exited)
	if err := testwait.Receive(t, "the interrupted client's result", first); err == nil {
		t.Fatal("the held write's client saw no failure when its process died")
	}

	repeat := func() httpAnswer {
		t.Helper()
		return pair.b.send(t, http.MethodPost, path, body, asKeyed(dispatchTestLogin, "killed-press"))
	}
	answer := repeat()
	if answer.status != http.StatusConflict || !json.Valid(answer.body) || answer.header.Get("Retry-After") != "1" {
		t.Fatalf("a repeat inside the dead run's lease: %v, want 409 %s with Retry-After: 1", answer, contracts.IdempotencyKeyInFlight)
	}
	if answer.code() != contracts.IdempotencyKeyInFlight {
		t.Fatalf("a repeat inside the dead run's lease: code %s, want %s", answer.code(), contracts.IdempotencyKeyInFlight)
	}
	setKeyLeaseAge(t, pair.database, "killed-press", contracts.IdempotencyLease-leaseMargin)
	if answer = repeat(); answer.status != http.StatusConflict || answer.code() != contracts.IdempotencyKeyInFlight {
		t.Fatalf("a repeat %v before the dead run's lease ends: %v, want 409 %s: the key is still the dead run's "+
			"until its %v lease is out", leaseMargin, answer, contracts.IdempotencyKeyInFlight, contracts.IdempotencyLease)
	}
	setKeyLeaseAge(t, pair.database, "killed-press", contracts.IdempotencyLease+time.Second)
	answer = repeat()
	if answer.status != http.StatusCreated || answer.header.Get(contracts.IdempotencyReplayedHeader) != "" {
		t.Fatalf("the repeat once the lease lapsed: %v replayed=%q, want the write made by process B", answer,
			answer.header.Get(contracts.IdempotencyReplayedHeader))
	}
	if answer = repeat(); answer.status != http.StatusCreated || answer.header.Get(contracts.IdempotencyReplayedHeader) != "?1" {
		t.Fatalf("a repeat after the takeover: %v, want the takeover's answer replayed", answer)
	}
	var comments int
	if err := pair.database.Pool.QueryRow(t.Context(),
		`select count(*) from comments where issue_key = $1 and body = 'Made once, whoever makes it.'`, issue).Scan(&comments); err != nil {
		t.Fatal(err)
	}
	if comments != 1 {
		t.Fatalf("the issue holds %d comments, want the one process B made", comments)
	}
}
