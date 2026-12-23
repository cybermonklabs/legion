//go:build twobuild

package main

import (
	"context"
	"net/http"
	"slices"
	"testing"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/testwait"
)

const includeParentRolloutBase = "62dcd0c3176ca25911611e2bb32d07d3f7bd01de"
const includeParentRolloutKey = "rolling-include-parent"

func TestIncludeParentPatchAcrossTwoBuilds(t *testing.T) {
	t.Parallel()
	base := openPinnedBuild(t, "DISPATCH_INCLUDE_PARENT_BUILD", includeParentRolloutBase, dispatchBuild, "include-parent", "includeParentRolloutBase")
	const beforeAnswer = "new-to-old-after-finish-before-answer-storage"
	for _, name := range []string{"old-to-new-after-ancestor-step", beforeAnswer} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			builds := newTwoBuildsOf(t, base)
			dispatchSlots.reserve(t, 2)
			old, current := builds.startPrevious(t, nil), builds.startCurrent(t, nil)
			first, retry := old, current
			trigger := `create trigger hold_include_parent before insert on request_key_steps
				for each row when (new.idempotency_key = '` + includeParentRolloutKey + `' and new.moved is null)
				execute function hold_include_parent()`
			wantParent, wantFirstChild, wantAttempt := "in_progress", "backlog", 2
			if name == beforeAnswer {
				first, retry = current, old
				// In the resuming route the finished mark commits before the answer is stored.
				trigger = `create trigger hold_include_parent before update of status on request_keys
					for each row when (new.idempotency_key = '` + includeParentRolloutKey + `' and new.status is not null)
					execute function hold_include_parent()`
				wantParent, wantFirstChild, wantAttempt = "backlog", "in_progress", 1
			}

			project := uniqueProjectKey(t, "INP")
			current.createProject(t, project, "Include parent across versions")
			parent, _ := current.createIssueIn(t, project, "Parent on the backlog", "spec")
			child, _ := current.createIssueIn(t, project, "Child that starts work", "spec")
			current.call(t, http.MethodPatch, "/api/v1/issues/"+child, jsonBody(t, map[string]string{
				"parent": parent, "status": "backlog",
			}), http.StatusOK)
			current.call(t, http.MethodPatch, "/api/v1/issues/"+parent, `{"status":"backlog"}`, http.StatusOK)

			path := "/api/v2/issues/" + child
			const body = `{"status":"in_progress","include_parent":true}`
			headers := asKeyed(dispatchTestLogin, includeParentRolloutKey)
			killIncludeParentWrite(t, builds.database, first, path, body, headers, trigger)
			read := func(key string) string {
				var issue struct{ Status string }
				getJSON(t, retry, "/api/v1/issues/"+key, &issue)
				return issue.Status
			}
			if p, c := read(parent), read(child); p != wantParent || c != wantFirstChild {
				t.Fatalf("at the crash parent=%q child=%q; want parent=%q child=%q", p, c, wantParent, wantFirstChild)
			}
			answer := retry.send(t, http.MethodPatch, path, body, headers)
			if answer.status != http.StatusOK {
				t.Fatalf("retry with lapsed lease and no stored answer: %s", answer)
			}
			if p, c := read(parent), read(child); p != wantParent || c != "in_progress" {
				t.Fatalf("after retry parent=%q child=%q; want parent=%q child=in_progress", p, c, wantParent)
			}
			var attempt int
			var steps []string
			if err := builds.database.Pool.QueryRow(t.Context(), `
				select k.attempt, array(select entry->>'key' from request_key_steps s
				    where (s.login, s.idempotency_key) = (k.login, k.idempotency_key) order by s.id)
				from request_keys k where idempotency_key = $1
			`, includeParentRolloutKey).Scan(&attempt, &steps); err != nil {
				t.Fatal(err)
			}
			wantSteps := []string{child}
			if first == old {
				wantSteps = []string{parent, child}
			}
			if attempt != wantAttempt || !slices.Equal(steps, wantSteps) {
				t.Fatalf("attempt=%d steps=%v; want attempt=%d steps=%v", attempt, steps, wantAttempt, wantSteps)
			}
		})
	}
}

// The isolated database parks the next write at its transaction boundary. End the exact
// blocked backend before releasing the lock: killing its client alone may leave it waiting.
func killIncludeParentWrite(t *testing.T, database *store.Store, first *dispatchProcess, path, body string, headers http.Header, trigger string) {
	t.Helper()
	ctx := t.Context()
	if _, err := database.Pool.Exec(ctx, `create function hold_include_parent() returns trigger language plpgsql as $$
		begin perform pg_advisory_xact_lock(9762); return new; end $$; `+trigger); err != nil {
		t.Fatal(err)
	}
	holder, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer holder.Rollback(context.Background())
	var holderPID int32
	if err := holder.QueryRow(ctx, `select pg_backend_pid() from pg_advisory_xact_lock(9762)`).Scan(&holderPID); err != nil {
		t.Fatal(err)
	}
	type result struct {
		answer httpAnswer
		err    error
	}
	pending := make(chan result, 1)
	go func() {
		answer, err := first.trySend(http.MethodPatch, path, body, headers)
		pending <- result{answer, err}
	}()
	pid := testwait.Until(t, "the keyed PATCH to reach the crash boundary", func() (int32, bool) {
		select {
		case got := <-pending:
			t.Fatalf("PATCH ended before the crash boundary: %s (%v)", got.answer, got.err)
		default:
		}
		var pid int32
		if err := database.Pool.QueryRow(ctx, `select coalesce(max(pid), 0) from pg_stat_activity
			where datname = current_database() and $1 = any(pg_blocking_pids(pid))`, holderPID).Scan(&pid); err != nil {
			t.Fatal(err)
		}
		return pid, pid != 0
	})
	if err := first.Cmd.Process.Kill(); err != nil {
		t.Fatal(err)
	}
	<-first.Exited
	if got := testwait.Receive(t, "the killed PATCH to disconnect", pending); got.err == nil {
		t.Fatalf("the killed PATCH returned an answer: %s", got.answer)
	}
	var terminated bool
	if err := database.Pool.QueryRow(ctx, `select coalesce((select pg_terminate_backend(pid, 5000)
		from pg_stat_activity where datname = current_database() and pid = $1), true)`, pid).Scan(&terminated); err != nil || !terminated {
		t.Fatalf("terminate the blocked backend %d: terminated=%t error=%v", pid, terminated, err)
	}
	if err := holder.Rollback(ctx); err != nil {
		t.Fatal(err)
	}
	if _, err := database.Pool.Exec(ctx, `drop function hold_include_parent() cascade`); err != nil {
		t.Fatal(err)
	}
	tag, err := database.Pool.Exec(ctx, `
		update request_keys set leased_at = now() - make_interval(secs => $2)
		where idempotency_key = $1 and status is null and leased_at is not null
		  and created_at >= now() - interval '1 hour' and committed_at is not null
	`, includeParentRolloutKey, (2 * contracts.IdempotencyLease).Seconds())
	if err != nil || tag.RowsAffected() != 1 {
		t.Fatalf("lapse the committed PATCH with no stored answer: %v (%d rows)", err, tag.RowsAffected())
	}
}
