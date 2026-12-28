package main

import (
	"context"
	"fmt"
	"net/http"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

// TestZZTesterKeyedRepeatAfterTakeover: against the built server, the old leader's outbox comment,
// keyed and at epoch 2, waits on the issue's owner lock while the new leader raises the fence to 3.
// The new leader's repeat of the same key and body meets the running write (KEY_IN_FLIGHT); once
// the old write is refused at its commit, the repeat runs and is stored once, and a second repeat is
// answered from the key.
func TestZZTesterKeyedRepeatAfterTakeover(t *testing.T) {
	s := tStart(t, nil)
	p := s.process
	const P = servedFenceA
	p.createProject(t, P, "Tester's project "+P)
	issue, _ := p.createIssueIn(t, P, "Tester: an outbox comment across a takeover", "Body.\n")
	s.raise(t, P, 2)
	ctx := context.Background()
	const key = "legion-FENCEA-outbox-77"
	path := "/api/v1/issues/" + issue + "/comments"
	body := tJSON(t, map[string]any{"body": "The outbox row that a takeover overtook.", "actor": servedDaemonActor(P)})
	send := func(epoch int) httpAnswer {
		signed := s.daemon.Signed(t, http.MethodPost, servedFenceOrigin+path, servedDaemonToken(P))
		h := http.Header{"Authorization": {signed.Header.Get("Authorization")}, "Dpop": {signed.Header.Get("DPoP")},
			tEpochHeader: {fmt.Sprintf("%s/%d", P, epoch)}, "Idempotency-Key": {key}, "Content-Type": {"application/json"}}
		a, err := p.trySend(http.MethodPost, path, body, h)
		if err != nil {
			a = httpAnswer{status: -1, body: []byte(err.Error())}
		}
		return a
	}
	count := func(query string, args ...any) int {
		var n int
		if err := s.database.Pool.QueryRow(ctx, query, args...).Scan(&n); err != nil {
			t.Fatal(err)
		}
		return n
	}
	rows := func() (comments, keys int) {
		return count(`select count(*) from comments where issue_key = $1`, issue), count(`select count(*) from request_keys where idempotency_key = $1`, key)
	}
	holder := lockIssue(t, s.database, issue)
	done := make(chan httpAnswer, 1)
	go func() { done <- send(2) }()
	storetest.WaitForLockWaiters(t, holder, 1)
	s.raise(t, P, 3)
	during := send(3)
	t.Logf("OBS the new leader's repeat beside the running write -> %d %s", during.status, during.code())
	if during.status != 409 || !strings.HasSuffix(during.code(), "KEY_IN_FLIGHT") {
		t.Errorf("FAIL the repeat beside the running write: %s, want 409 KEY_IN_FLIGHT", during)
	}
	if err := holder.Rollback(ctx); err != nil {
		t.Fatal(err)
	}
	old := <-done
	comments, keys := rows()
	t.Logf("OBS the old leader's write -> %d %s; comments %d, key rows %d", old.status, old.code(), comments, keys)
	if old.status != 409 || old.code() != "STALE_EPOCH" || comments != 0 || keys != 0 {
		t.Errorf("FAIL the old leader's write: %s, comments %d, key rows %d; want 409 STALE_EPOCH, none and none", old, comments, keys)
	}
	again := send(2)
	comments, keys = rows()
	t.Logf("OBS the old leader again at 2 -> %d %s; comments %d, key rows %d", again.status, again.code(), comments, keys)
	if again.status != 409 || again.code() != "STALE_EPOCH" || comments != 0 || keys != 0 {
		t.Errorf("FAIL the old leader's repeat: %s, comments %d, key rows %d", again, comments, keys)
	}
	repeat := send(3)
	comments, keys = rows()
	t.Logf("OBS the new leader's repeat -> %d replayed %q; comments %d, key rows %d", repeat.status, repeat.header.Get("Idempotency-Replayed"), comments, keys)
	if repeat.status != 201 || repeat.header.Get("Idempotency-Replayed") != "" || comments != 1 || keys != 1 {
		t.Errorf("FAIL the new leader's repeat: %s, comments %d, key rows %d; want 201 run, one and one", repeat, comments, keys)
	}
	second := send(3)
	comments, keys = rows()
	t.Logf("OBS its second repeat -> %d replayed %q; comments %d, key rows %d", second.status, second.header.Get("Idempotency-Replayed"), comments, keys)
	if second.status != 201 || second.header.Get("Idempotency-Replayed") != "?1" || comments != 1 {
		t.Errorf("FAIL the second repeat: %s, comments %d; want the kept 201 and one comment", second, comments)
	}
}
