package store

import (
	"errors"
	"strings"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/pods"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/wait"
)

const outboxCastOverflow = `18446744073709551616` // A JSON number outside both bigint and uint64.

var outboxBadNumbers = [...]struct{ name, raw string }{
	{"wrong_type", `"future"`},
	{"numeric_string", `"1"`},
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
			// retroWake tests JSON boolean typing, not a number's range.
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
			stop := record.SuperviseRequest{Op: "end_session", Tree: rootIssue, Role: claim.RoleArchitect, Generation: 1}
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

// Cancelling an unowned release clears its mark without rewriting or deleting any queued starts.
func TestCancelIssueReleaseLeavesQueuedStartsUntouched(t *testing.T) {
	t.Parallel()
	st := migratedStore(t)
	openRunningTree(t, st)
	releaseThroughTheStore(t, st, rootIssue)

	start := record.SuperviseRequest{Op: "start", Tree: rootIssue, Role: claim.RoleArchitect, Generation: 1,
		WakeKind: pods.WakeRoleMessage, WakeDetail: "the retro's finding", Task: "read the retro's finding", RetroWake: true}
	wrongType := queueSupervise(t, st, start)
	beforeWrongType := corruptOutboxCastField(t, st, wrongType, "retroWake", `"future"`)
	overflow := queueSupervise(t, st, start)
	beforeOverflow := corruptOutboxCastField(t, st, overflow, "generation", outboxCastOverflow)
	good := queueSupervise(t, st, start)
	beforeGood := outboxCastRowSnapshot(t, st, good)
	if beforeGood == "" {
		t.Fatalf("readable start %d was not queued", good)
	}

	cancelled, err := st.CancelIssueRelease(t.Context(), "legion", rootIssue)
	if err != nil || !cancelled.Cancelled || releaseMarked(t, st) {
		t.Fatalf("cancel unowned release = %+v, %v; want the mark cleared", cancelled, err)
	}
	for id, before := range map[int64]string{wrongType: beforeWrongType, overflow: beforeOverflow, good: beforeGood} {
		if after := outboxCastRowSnapshot(t, st, id); after != before {
			t.Errorf("queued start %d changed: got %q, want %q", id, after, before)
		}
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
