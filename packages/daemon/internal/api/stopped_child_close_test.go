package api

import (
	"context"
	"encoding/json"
	"net/http"
	"reflect"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/blockers"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/testrollback"
)

const stopMarksVersion = 20261225183748

func TestAStoppedChildDispatchShowsOpenHoldsItsParentsCloseAndTheWayBack(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name       string
		moves      []string
		mirrorLags bool
		open       bool
	}{
		{name: "closed, then reopened, the mirror caught up", moves: []string{record.DoneStatus, "in_progress"}, open: true},
		{name: "closed, then reopened, the mirror still at its close", moves: []string{record.DoneStatus, "in_progress"}, mirrorLags: true, open: true},
		{name: "in icebox", moves: []string{"icebox"}, open: true},
		{name: "control: closed", moves: []string{record.DoneStatus}},
		{name: "control: closed, the mirror still at its backlog", moves: []string{record.DoneStatus}, mirrorLags: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			h, handlers, statuses := statusHarness(t)
			root := statusRoot
			architect := newLiveClaim(t, h, root, claim.RoleArchitect)
			var unmirrored []intake.Handler
			for _, handler := range handlers {
				if _, mirror := handler.(*blockers.Mirror); !mirror {
					unmirrored = append(unmirrored, handler)
				}
			}
			shows := ""
			move := func(status string, mirrored bool) {
				t.Helper()
				child := statuses.issues[statusChild]
				child.Status, child.LastSeq = status, child.LastSeq+1
				statuses.issues[statusChild] = child
				fact := statusEcho(child.LastSeq, status)
				fact.DaemonActor, fact.ClaimKnown, fact.PersonActor, fact.StatusChanged = false, false, "smoke", true
				if status == record.DoneStatus {
					fact.Type = "issue.closed"
				}
				apply := handlers
				if !mirrored {
					apply = unmirrored
				}
				if _, err := intake.ApplyFact(t.Context(), h.store.Pool(), "dispatch", "person-"+status, fact, apply...); err != nil {
					t.Fatalf("apply the person's %s of %s: %v", status, statusChild, err)
				}
				settleOwedPasses(t, h.store.Pool(), handlers...)
				shows = status
			}
			move("backlog", true)
			for at, status := range tc.moves {
				move(status, !tc.mirrorLags || at < len(tc.moves)-1)
			}
			child := recordedChild(t, h, statusChild)
			if child.StoppedBy != statusChild || child.DispatchStatus != shows || child.Phase != phase.Done {
				t.Fatalf("%s after the person's moves stands at %s, shown %s, stopped by %q; want done, shown %s, stopped by itself",
					statusChild, child.Phase, child.DispatchStatus, child.StoppedBy, shows)
			}
			if tc.moves[0] == record.DoneStatus && child.Status != record.DoneStatus {
				t.Fatalf("%s after the person's close holds status %s, want done: the reopen of a stopped child keeps it", statusChild, child.Status)
			}
			h.recordIssue(record.Issue{Key: statusRoot, Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets", Tree: statusRoot,
				Project: testDispatchProject, Title: statusRoot, Phase: phase.Admitted, Generation: 1, Status: "in_progress", DispatchStatus: "in_progress",
				Rank: "A", HandedOver: true, LastDispatchSeq: 3})
			if err := store.Transact(context.Background(), h.store.Pool(), func(ctx context.Context, tx pgx.Tx) error {
				return record.NewStore().PutGate(ctx, tx, record.DesignGate{Issue: statusRoot, ArtifactID: "7d1e3a5c-9b2f-4c6e-8a40-3f5d7b9e1c26", LatestVersion: 1})
			}); err != nil {
				t.Fatalf("hold %s at admitted behind its unapproved spec: %v", statusRoot, err)
			}

			// close_root asks Dispatch's verified close and judges no child itself (contract
			// 20261225061236): Dispatch refuses CLOSE_CHILD_OPEN for every child it shows at a status
			// but done (envoy TestAVerifiedCloseRefusesEachChildNotDoneInIceboxParkedOrOfAnotherProject).
			// Here the request is accepted and queued with its identity, and nothing closes locally.
			writes := len(statuses.writes)
			closed := h.request(http.MethodPost, "/legion/v1/roots/close", map[string]any{
				"grantId": architect.grant(t), "issue": statusRoot, "reason": "moot",
			}, nil)
			if closed.Code != http.StatusOK {
				t.Fatalf("close_root over %s, stopped and shown %s, = %d %s; want the verified close request accepted", statusChild, shows, closed.Code, closed.Body)
			}
			want := record.CloseRequest("in_progress", intake.CloseRoot{Issue: statusRoot, Reason: "moot"}.Message(), 1)
			if queued := queuedStatusWrites(t, h, statusRoot); !reflect.DeepEqual(queued, []record.StatusWrite{want}) {
				t.Fatalf("the status rows queued for %s = %+v, want only its verified close request %+v", statusRoot, queued, want)
			}
			if got := statuses.writes[writes:]; len(got) != 0 {
				t.Fatalf("close_root wrote %+v to Dispatch, want no status write: Dispatch's verified close decides", got)
			}
			if got := recordedChild(t, h, statusRoot); got == nil || got.Phase != phase.Admitted || got.Status != "in_progress" || got.DispatchStatus != "in_progress" || got.Lingers() {
				t.Fatalf("%s after its close request = %+v, want it at admitted, in_progress and not lingering: nothing closes before Dispatch does", statusRoot, got)
			}

			before := stopMarksHeld(t, h)
			err := runGroupedWayBack(t, h)
			if !tc.open {
				if err != nil {
					t.Fatalf("the grouped way back over %s, stopped and shown done, = %v; want it run", statusChild, err)
				}
				if after := stopMarksHeld(t, h); after.columns != 2 || after.versions != 0 || after.mark != statusChild {
					t.Fatalf("the grouped way back that ran left %+v, want both columns kept with %s's mark and every version from %d gone", after, statusChild, stopMarksVersion)
				}
				return
			}
			if err == nil || !strings.Contains(err.Error(), "a stop holds "+statusChild+",") {
				t.Fatalf("the grouped way back while Dispatch shows stopped %s %s = %v; want the refusal naming it", statusChild, shows, err)
			}
			if after := stopMarksHeld(t, h); !reflect.DeepEqual(after, before) || after.mark != statusChild || !after.seenTable {
				t.Fatalf("the store after the refusal = %+v, want it as it was, %+v, with %s's mark and the replay table", after, before, statusChild)
			}
		})
	}
}

type stopMarks struct {
	mark      string
	columns   int
	seenTable bool
	versions  int
}

func stopMarksHeld(t *testing.T, h *harness) stopMarks {
	t.Helper()
	var held stopMarks
	if err := h.store.Pool().QueryRow(context.Background(), `select
		(select count(*) from information_schema.columns where table_schema = current_schema() and column_name in ('stopped_by', 'stopped_start_row')),
		to_regclass('issue_stops_seen') is not null,
		(select count(*) from schema_version where version >= $1)`, stopMarksVersion).Scan(&held.columns, &held.seenTable, &held.versions); err != nil {
		t.Fatalf("read what the stop marks' way back leaves: %v", err)
	}
	if held.columns != 0 {
		if err := h.store.Pool().QueryRow(context.Background(), "select stopped_by from issues where key = $1", statusChild).Scan(&held.mark); err != nil {
			t.Fatalf("read %s's stop mark: %v", statusChild, err)
		}
	}
	return held
}

func runGroupedWayBack(t *testing.T, h *harness) error {
	t.Helper()
	conn, err := pgx.ConnectConfig(t.Context(), h.store.Pool().Config().ConnConfig.Copy())
	if err != nil {
		t.Fatalf("open a connection for the way back: %v", err)
	}
	defer func() { _ = conn.Close(context.Background()) }()
	_, err = conn.Exec(t.Context(), testrollback.Grouped(t, stopMarksVersion-1, 0, []string{testDispatchProject}))
	if err != nil {
		if _, rollback := conn.Exec(t.Context(), "rollback"); rollback != nil {
			t.Fatalf("end the refused way back's transaction: %v", rollback)
		}
	}
	return err
}

func queuedStatusWrites(t *testing.T, h *harness, issue string) []record.StatusWrite {
	t.Helper()
	rows, err := h.store.Pool().Query(context.Background(), "select payload from outbox where kind = 'dispatch_status' and issue = $1 order by id", issue)
	if err != nil {
		t.Fatalf("read the status rows queued for %s: %v", issue, err)
	}
	defer rows.Close()
	var writes []record.StatusWrite
	for rows.Next() {
		var payload []byte
		var write record.StatusWrite
		if err := rows.Scan(&payload); err != nil {
			t.Fatalf("scan a status row of %s: %v", issue, err)
		}
		if err := json.Unmarshal(payload, &write); err != nil {
			t.Fatalf("decode a status row of %s: %v", issue, err)
		}
		writes = append(writes, write)
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("read the status rows queued for %s: %v", issue, err)
	}
	return writes
}
