package store

import (
	"errors"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/pods"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/wait"
)

const outboxCastOverflow = `18446744073709551616` // A JSON number outside both bigint and uint64.

var outboxBadNumbers = [...]struct{ name, raw string }{
	{"wrong_type", `"future"`},
	{"out_of_range", outboxCastOverflow},
}

func TestIssueSuspensionSkipsUnreadableRestarts(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		field string
		start record.SuperviseRequest
	}{
		{"checkLook", record.SuperviseRequest{Op: "start", Tree: rootIssue, Role: claim.RoleImplementer, Generation: 1, CheckLook: 1}},
		{"retroRun", record.SuperviseRequest{Op: "start", Tree: rootIssue, Role: claim.RoleImplementer, Generation: 1, RetroRun: 1}},
		{"retroWake", record.SuperviseRequest{Op: "start", Tree: rootIssue, Role: claim.RoleArchitect, Generation: 1, RetroWake: true, WakeKind: pods.WakeRoleMessage}},
	} {
		for _, bad := range outboxBadNumbers {
			// Every JSON boolean converts to PostgreSQL boolean; only the wrong-type case applies.
			if tc.field == "retroWake" && bad.name == "out_of_range" {
				continue
			}
			t.Run(tc.field+"/"+bad.name, func(t *testing.T) {
				t.Parallel()
				st := migratedStore(t)
				openLingeringTree(t, st)
				close := queueCastTestSuspension(t, st)
				id := queueSupervise(t, st, tc.start)
				before := corruptOutboxCastField(t, st, id, tc.field, bad.raw)

				// Check the unreadable row alone so EXISTS cannot visit a valid match first.
				if act, err := st.IssueSuspension(t.Context(), "legion", close, record.OutOfWorkflow); err != nil || !act {
					t.Errorf("suspension with only the unreadable start = %t, %v; want true, nil", act, err)
				}
				queueSupervise(t, st, tc.start)
				if act, err := st.IssueSuspension(t.Context(), "legion", close, record.OutOfWorkflow); err != nil || act {
					t.Errorf("suspension with a readable restart after the unreadable start = %t, %v; want false, nil", act, err)
				}
				if after := outboxCastRowSnapshot(t, st, id); after != before {
					t.Errorf("unreadable start %d changed: got %q, want %q", id, after, before)
				}
			})
		}
	}
}

func TestIssueSuspensionSkipsUnreadableStopGenerations(t *testing.T) {
	t.Parallel()
	for _, bad := range outboxBadNumbers {
		t.Run(bad.name, func(t *testing.T) {
			t.Parallel()
			st := migratedStore(t)
			openLingeringTree(t, st)
			stop := record.SuperviseRequest{Op: "suspend", Tree: rootIssue, Role: claim.RoleArchitect, Generation: 1}
			id := queueSupervise(t, st, stop)
			before := corruptOutboxCastField(t, st, id, "generation", bad.raw)

			// The first close has only the unreadable stop below it. The second also sees a
			// readable stop for the same generation, queued after the unreadable one.
			close := queueCastTestSuspension(t, st)
			if act, err := st.IssueSuspension(t.Context(), "legion", close, record.OutOfWorkflow); err != nil || !act {
				t.Errorf("suspension with only the unreadable stop below its fence = %t, %v; want true, nil", act, err)
			}
			queueSupervise(t, st, stop)
			close = queueCastTestSuspension(t, st)
			if act, err := st.IssueSuspension(t.Context(), "legion", close, record.OutOfWorkflow); act || !errors.Is(err, wait.ErrWaiting) || !strings.Contains(err.Error(), "role stop effects") {
				t.Errorf("suspension with a readable stop after the unreadable stop = %t, %v; want a wait for role stop effects", act, err)
			}
			if after := outboxCastRowSnapshot(t, st, id); after != before {
				t.Errorf("unreadable stop %d changed: got %q, want %q", id, after, before)
			}
		})
	}
}

// The cancel returns retroWake only from starts it locked and decoded. A matching unreadable
// start stays even when the same cancel deletes a readable start and returns its wake.
func TestCancelIssueReleaseDropsOnlyReadableWakeStarts(t *testing.T) {
	t.Parallel()
	st := migratedStore(t)
	ctx := t.Context()
	openRunningTree(t, st)
	rootClaim(t, st, claim.RoleImplementer, supervise.StateIdle, "")
	rootClaim(t, st, claim.RoleArchitect, supervise.StateIdle, "")
	boundary, stop, _ := releaseTwoRolesThroughTheStore(t, st)
	stoppedByTheRelease(t, st, claim.RoleImplementer, boundary)
	stoppedByTheRelease(t, st, claim.RoleArchitect, stop)

	// A retro alone keeps the closed root's pod live, so the cancel's builder receives the
	// architect's retroWake flag as returned by the delete, rather than clearing it.
	at := time.Now()
	moveRunIssue(t, st, rootIssue, phase.Done, func(root *record.Issue) {
		until := at.Add(time.Hour)
		root.Status, root.LingerUntil = "done", &until
	})
	if _, err := st.Pool().Exec(ctx, `insert into run_retros
		(issue, generation, tree, started_at, retro_started_at, opened_at, bound_at, agent)
		values ($1, 1, $1, $2::timestamptz - interval '2 hours', $2 - interval '1 hour', $2 - interval '1 hour',
			$2 + interval '23 hours', $3)`, rootIssue, at, string(releasedToken)); err != nil {
		t.Fatalf("open the retro after the root's close: %v", err)
	}
	architect := rootToken(claim.RoleArchitect)
	if taken, err := st.TakePodWake(ctx, "legion", rootIssue, architect, claim.RoleArchitect, pods.WakeRoleMessage, at, 0); err != nil || !taken {
		t.Fatalf("take the architect's wake = %t, %v; want true, nil", taken, err)
	}
	want := DroppedWake{Kind: pods.WakeRoleMessage, Detail: "the retro's finding", Task: "read the retro's finding", RetroWake: true}
	start := record.SuperviseRequest{Op: "start", Tree: rootIssue, Role: claim.RoleArchitect, Generation: 1,
		WakeKind: want.Kind, WakeDetail: want.Detail, Task: want.Task, RetroWake: true}
	wrongType := queueSupervise(t, st, start)
	beforeWrongType := corruptOutboxCastField(t, st, wrongType, "retroWake", `"future"`)
	overflow := queueSupervise(t, st, start)
	beforeOverflow := corruptOutboxCastField(t, st, overflow, "generation", outboxCastOverflow)
	good := queueSupervise(t, st, start)

	var got DroppedWake
	build := func(token claim.Token, role claim.Role, run IssueRun, wake DroppedWake) (IdleReleaseRow, error) {
		if token == architect {
			got = wake
		}
		return resumeRow(token, role, run, wake)
	}
	cancelled, err := st.CancelIssueRelease(ctx, "legion", rootIssue, build, record.OutOfWorkflow, ReleaseCancelPause{At: at})
	if err != nil || !slices.Equal(cancelled.Resumed, []claim.Role{claim.RoleArchitect, claim.RoleImplementer}) {
		t.Fatalf("cancelled release = %+v, %v; want both roles resumed", cancelled, err)
	}
	if got != want {
		t.Errorf("architect's dropped wake = %+v, want %+v", got, want)
	}
	if after := outboxCastRowSnapshot(t, st, good); after != "" {
		t.Errorf("readable wake start %d survived the cancel: %s", good, after)
	}
	for id, before := range map[int64]string{wrongType: beforeWrongType, overflow: beforeOverflow} {
		if after := outboxCastRowSnapshot(t, st, id); after != before {
			t.Errorf("unreadable wake start %d changed: got %q, want %q", id, after, before)
		}
	}
	if _, _, found, err := st.OpenPodResume(ctx, "legion", rootIssue, architect); err != nil || found {
		t.Errorf("architect's old wake resume exists = %t, error = %v; want false, nil", found, err)
	}
}

func queueCastTestSuspension(t *testing.T, st *Store) IssueClose {
	t.Helper()
	close := IssueClose{Issue: rootIssue, Tree: rootIssue, IssueGeneration: 1, TreeGeneration: 1}
	if err := st.Pool().QueryRow(t.Context(), `insert into outbox (kind, issue, payload, attempts, next_at, last_error)
		values ('issue_suspend', $1, '{"tree":"LEGION-208","generation":1,"treeGeneration":1}', 0, now(), '') returning id`,
		rootIssue).Scan(&close.Row); err != nil {
		t.Fatalf("queue the issue suspension: %v", err)
	}
	return close
}

func corruptOutboxCastField(t *testing.T, st *Store, id int64, field, raw string) string {
	t.Helper()
	row := record.OutboxRow{ID: id, Kind: record.OutboxKindSupervise, Issue: rootIssue}
	var snapshot string
	if err := st.Pool().QueryRow(t.Context(), `update outbox set payload = jsonb_set(payload, $2, $3::jsonb) where id = $1
		returning payload, to_jsonb(outbox)::text`, id, []string{field}, raw).Scan(&row.Payload, &snapshot); err != nil {
		t.Fatalf("corrupt outbox row %d at %s: %v", id, field, err)
	}
	if _, unreadable := record.DecodeOutboxPayload(row); unreadable == nil {
		t.Fatalf("control: outbox row %d with %s = %s still decodes", id, field, raw)
	}
	return snapshot
}

func outboxCastRowSnapshot(t *testing.T, st *Store, id int64) string {
	t.Helper()
	var snapshot string
	if err := st.Pool().QueryRow(t.Context(), `select coalesce((select to_jsonb(outbox)::text from outbox where id = $1), '')`, id).Scan(&snapshot); err != nil {
		t.Fatalf("read outbox row %d: %v", id, err)
	}
	return snapshot
}
