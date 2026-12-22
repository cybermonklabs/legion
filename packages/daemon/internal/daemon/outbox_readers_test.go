package daemon

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"go/types"
	"io/fs"
	"path/filepath"
	"regexp"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/testcheckout"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/platform/pg"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/record/recordtest"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/testpg"
	"github.com/sjawhar/legion/daemon/internal/treelock"
)

type unreadableWaitingStore struct {
	record.Store
	rows []record.OutboxRow
}

func (s unreadableWaitingStore) WaitingNotices(context.Context, pgx.Tx, string, time.Time) ([]record.OutboxRow, error) {
	return s.rows, nil
}

func TestEveryReaderOfAnOutboxRowLeavesAnUnreadableRowAlone(t *testing.T) {
	t.Parallel()
	testRecordOutboxReaders(t)
	t.Run("pacedCatchUps", func(t *testing.T) {
		now := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
		due := now.Add(time.Hour)
		row, err := record.NewOutboxRow("LEGION-208", record.Notice{
			Kind: "catch-up", Role: claim.RoleArchitect, PacedAt: due, PacedFrom: now,
			CatchUp: &record.CatchUp{Generation: 1, Launch: 1},
		}, due)
		if err != nil {
			t.Fatal(err)
		}
		row.ID = 1
		wakes, err := pacedCatchUps(t.Context(), nil, unreadableWaitingStore{rows: []record.OutboxRow{row}}, "legion", "LEGION", now, nil)
		if err != nil || len(wakes) != 1 {
			t.Fatalf("readable waiting notice = %v, %v; want one wake", wakes, err)
		}
		var fields map[string]json.RawMessage
		if err := json.Unmarshal(row.Payload, &fields); err != nil {
			t.Fatal(err)
		}
		fields["crit"] = json.RawMessage(`["probeKey"]`)
		fields["probeKey"] = json.RawMessage(`1`)
		row.Payload, err = json.Marshal(fields)
		if err != nil {
			t.Fatal(err)
		}
		wakes, err = pacedCatchUps(t.Context(), nil, unreadableWaitingStore{rows: []record.OutboxRow{row}}, "legion", "LEGION", now, nil)
		if err != nil || len(wakes) != 0 {
			t.Fatalf("unreadable waiting notice = %v, %v; want no wake and no error", wakes, err)
		}
	})
	t.Run("state-route-with-unreadable-waiting-notice", func(t *testing.T) {
		r := newStateRig(t)
		issue := stateIssue()
		r.seed(t, func(ctx context.Context, tx pgx.Tx, records *record.Postgres) error {
			return recordtest.WriteIssue(ctx, tx, records, issue)
		})
		now := time.Now()
		due := now.Add(time.Hour)
		row, err := record.NewOutboxRow(issue.Key, record.Notice{
			Kind: "catch-up", Role: claim.RoleArchitect, PacedAt: due, PacedFrom: now,
			CatchUp: &record.CatchUp{Generation: 1, Launch: 1},
		}, due)
		if err != nil {
			t.Fatal(err)
		}
		enqueueOutbox(t, r.pool, r.records, row)
		r.serveState(t, source{runtime: "tmux", admissionCap: 1, startedAt: now})
		readWakes := func() []struct {
			Issue string `json:"issue"`
		} {
			var state struct {
				Wakes []struct {
					Issue string `json:"issue"`
				} `json:"wakesWaiting"`
			}
			if err := json.Unmarshal(r.getState(t), &state); err != nil {
				t.Fatal(err)
			}
			return state.Wakes
		}
		if wakes := readWakes(); len(wakes) != 1 || wakes[0].Issue != issue.Key {
			t.Fatalf("readable waiting notice is listed as %#v", wakes)
		}
		var fields map[string]json.RawMessage
		if err := json.Unmarshal(row.Payload, &fields); err != nil {
			t.Fatal(err)
		}
		fields["crit"] = json.RawMessage(`["probeKey"]`)
		fields["probeKey"] = json.RawMessage(`1`)
		row.Payload, err = json.Marshal(fields)
		if err != nil {
			t.Fatal(err)
		}
		enqueueOutbox(t, r.pool, r.records, row)
		if wakes := readWakes(); len(wakes) != 1 || wakes[0].Issue != issue.Key {
			t.Fatalf("state with unreadable notice lists %#v, want only the readable notice", wakes)
		}
	})
	t.Run("releaseWaiting", func(t *testing.T) {
		pool := isolatedOutboxPool(t)
		records := record.NewStore()
		noticeTree(t, pool, records, false)
		sup, _ := newOutboxSupervisor(t, "legion", t.TempDir())
		architectClaimOn(t, sup, "LEGION-1", supervise.StateRegistered, "ses_arch")
		now := time.Now()
		later := now.Add(time.Hour)
		readable := mustOutboxRow(t, "LEGION-1", record.Notice{Kind: "pr-merged", Role: claim.RoleArchitect}, later)
		unreadable := readable
		var fields map[string]json.RawMessage
		if err := json.Unmarshal(unreadable.Payload, &fields); err != nil {
			t.Fatal(err)
		}
		fields["crit"] = json.RawMessage(`["probeKey"]`)
		fields["probeKey"] = json.RawMessage(`1`)
		var err error
		unreadable.Payload, err = json.Marshal(fields)
		if err != nil {
			t.Fatal(err)
		}
		enqueueOutbox(t, pool, records, readable)
		enqueueOutbox(t, pool, records, unreadable)
		runner := &outbox{log: quietLogger(), pool: pool, dispatchProject: "LEGION", records: records, supervisor: sup, project: "legion", now: func() time.Time { return now }}
		if err := runner.releaseWaiting(t.Context(), architectTopicToken(t, "LEGION-1")); err != nil {
			t.Fatal(err)
		}
		rows, err := pool.Query(t.Context(), `select payload ? 'crit', next_at <= $1 from outbox where issue = 'LEGION-1' order by id`, now)
		if err != nil {
			t.Fatal(err)
		}
		defer rows.Close()
		count := 0
		for rows.Next() {
			var critical, due bool
			if err := rows.Scan(&critical, &due); err != nil {
				t.Fatal(err)
			}
			if due == critical {
				t.Errorf("critical=%v due=%v; want only the readable notice due", critical, due)
			}
			count++
		}
		if err := rows.Err(); err != nil {
			t.Fatal(err)
		}
		if count != 2 {
			t.Fatalf("read %d notices, want two", count)
		}
	})
	t.Run("earlierNoticeFor", func(t *testing.T) {
		issue := record.Issue{Key: "LEGION-208", Tree: "LEGION-208"}
		architect, err := claim.NewToken("legion", issue.Key, claim.RoleArchitect)
		if err != nil {
			t.Fatal(err)
		}
		tree := treeSnapshot{
			noticeRoute: noticeRoute{project: "legion", root: issue, issues: map[string]record.Issue{issue.Key: issue}},
			earlier: []record.OutboxRow{{
				ID: 1, Issue: issue.Key, Kind: record.OutboxKindNotice,
				Payload: []byte(`{"kind":"phase-finished","role":"tester","phase":"testing","summary":"passed","verdict":"pass","version":4}`),
			}},
		}
		runs := func(claim.Token) bool { return true }
		if id, _, _ := earlierNoticeFor(tree, architect, runs); id != 1 {
			t.Fatalf("readable earlier notice = %d, want it to hold the later notice", id)
		}
		tree.earlier[0].Payload = []byte(`{"kind":"phase-finished","role":"tester","phase":"testing","summary":"passed","verdict":"pass","version":4,"crit":["probeKey"],"probeKey":1}`)
		id, due, held := earlierNoticeFor(tree, architect, runs)
		if id != 0 || !due.IsZero() || held {
			t.Fatalf("unreadable earlier notice held a later notice: id=%d due=%v held=%v", id, due, held)
		}
	})
	// The four readers below never see a row this build cannot read, since each reads only a row
	// the runner claimed, and the claim leases only a row that decodes (record.Postgres.ClaimRow).
	// So each answers an error, and writes nothing, for such a row of the kinds it reads if it is
	// handed one: finishesItsOwnRow an issue bundle, ownerStepOfRow a notice, refusedNoReaderEnd a
	// notice or a controller notice, and expediteNextRoleMessage a role message. A row of another
	// kind never reaches its decode.
	t.Run("finishesItsOwnRow", func(t *testing.T) {
		row := record.OutboxRow{ID: 9, Kind: record.OutboxKindIssueBundle, Issue: "LEGION-208", Payload: []byte(`{"tree":"LEGION-208","generation":3,"treeGeneration":7,"role":"tester","closeRoles":["tester"]}`)}
		if finishes, err := finishesItsOwnRow(row); err != nil || !finishes {
			t.Fatalf("readable close check = %v, %v; want it to finish itself", finishes, err)
		}
		for name, unreadable := range map[string]record.OutboxRow{
			"crit":  criticalReaderRow(t, row),
			"shape": readerRowWith(t, row, "closeRoles", `5`),
		} {
			if finishes, err := finishesItsOwnRow(unreadable); err == nil {
				t.Errorf("close check unreadable by %s = %v and no error; a reader that never sees such a row answers an error", name, finishes)
			}
		}
	})
	t.Run("ownerStepOfRow", func(t *testing.T) {
		readable := mustOutboxRow(t, "LEGION-208", ownerStepOf("default", 2, 0), time.Now())
		readable.ID = 9
		if step, err := ownerStepOfRow(readable); err != nil || step == nil || step.Starts != 2 {
			t.Fatalf("readable owner step = %#v, %v; want run 2", step, err)
		}
		plain := mustOutboxRow(t, "LEGION-208", record.Notice{Kind: "pr-merged", Role: claim.RoleArchitect}, time.Now())
		if step, err := ownerStepOfRow(plain); err != nil || step != nil {
			t.Fatalf("readable notice with no owner step = %#v, %v; want none", step, err)
		}
		for name, unreadable := range map[string]record.OutboxRow{
			"crit":  criticalReaderRow(t, readable),
			"value": readerRowWith(t, readable, "kind", `"probe-kind"`),
			"shape": readerRowWith(t, readable, "ownerStep", `5`),
			// A notice that holds no owner step is read all the same, so it answers an error too.
			"crit-without-owner-step": criticalReaderRow(t, plain),
		} {
			if step, err := ownerStepOfRow(unreadable); err == nil {
				t.Errorf("owner step unreadable by %s = %#v and no error; a reader that never sees such a row answers an error", name, step)
			}
		}
	})
	t.Run("refusedNoReaderEnd", func(t *testing.T) {
		reason := "The daemon keeps the pod pod-a of LEGION-1. No path of the pod can read its workspace."
		r := &outbox{}
		for _, payload := range []record.OutboxPayload{
			record.Notice{Kind: record.WorkspaceNoReaderNotice, Role: claim.RoleArchitect, Reason: reason},
			record.ControllerNotice{Kind: record.WorkspaceNoReaderNotice, Reason: reason},
		} {
			row := mustOutboxRow(t, "LEGION-1", payload, time.Now())
			row.ID = 9
			if write, err := r.refusedNoReaderEnd(row, "refused"); err != nil || write == nil {
				t.Fatalf("readable %s of a pod no path can read = write %t, %v; want its record's end written", row.Kind, write != nil, err)
			}
			if write, err := r.refusedNoReaderEnd(criticalReaderRow(t, row), "refused"); err == nil || write != nil {
				t.Errorf("unreadable %s of a pod no path can read = write %t, %v; want no write and an error", row.Kind, write != nil, err)
			}
		}
	})
	t.Run("expediteNextRoleMessage", func(t *testing.T) {
		pool := isolatedOutboxPool(t)
		records := record.NewStore()
		// Postgres keeps microseconds, so the clock is cut to them: a later next_at read back then
		// compares as written.
		now := time.Now().UTC().Truncate(time.Microsecond)
		later := now.Add(time.Hour)
		role := string(mustClaimToken(t, "LEGION-208", claim.RoleImplementer))
		finishing := mustOutboxRow(t, "LEGION-208", record.RoleMessage{Role: role, Body: "CI settled at head"}, now)
		finishing.ID = enqueueReaderRow(t, pool, records, finishing)
		next := mustOutboxRow(t, "LEGION-208", record.RoleMessage{Role: role, Body: "the next message"}, later)
		next.ID = enqueueReaderRow(t, pool, records, next)
		runner := &outbox{log: quietLogger(), pool: pool, records: records, now: func() time.Time { return now }}
		nextDue := func() bool {
			var nextAt time.Time
			if err := pool.QueryRow(t.Context(), `select next_at from outbox where id = $1`, next.ID).Scan(&nextAt); err != nil {
				t.Fatal(err)
			}
			return !nextAt.After(now)
		}
		expedite := func(row record.OutboxRow) error {
			return store.Transact(t.Context(), pool, func(ctx context.Context, tx pgx.Tx) error {
				return runner.expediteNextRoleMessage(ctx, tx, row)
			})
		}
		if nextDue() {
			t.Fatal("the next role message is due before any finish, so no expedite can be read")
		}
		if err := expedite(criticalReaderRow(t, finishing)); err == nil {
			t.Fatal("unreadable finishing role message answered no error")
		}
		if err := expedite(finishing); err != nil || !nextDue() {
			t.Fatalf("readable finishing role message = %v, next due %t; want the next one due", err, nextDue())
		}
	})
	t.Run("claimed-row-refusals", func(t *testing.T) {
		row := record.OutboxRow{Kind: "probe_unknown_kind", Issue: "LEGION-208", Payload: []byte(`{}`)}
		r := &outbox{log: quietLogger()}
		if err := r.execute(context.Background(), row); err == nil {
			t.Fatal("run accepted an unreadable claimed row")
		}
		if err := r.finishRefused(context.Background(), row, errors.New("refused")); err == nil {
			t.Fatal("finishRefused accepted an unreadable claimed row")
		}
	})
	t.Run("stateEvents", func(t *testing.T) {
		r := newStateRig(t)
		issue := stateIssue()
		r.commit(t, r.records, func(ctx context.Context, tx pgx.Tx, records record.Store) error {
			if err := recordtest.WriteIssue(ctx, tx, records, issue); err != nil {
				return err
			}
			return records.PutSlot(ctx, tx, record.Slot{Issue: issue.Key, Index: 0, AdmittedAt: time.Now()})
		})
		r.drain(t)
		writeBatch := func(index int, next phase.Phase) []int64 {
			return r.commit(t, r.records, func(ctx context.Context, tx pgx.Tx, records record.Store) error {
				if err := records.ReleaseSlot(ctx, tx, issue.Key); err != nil {
					return err
				}
				if err := records.PutSlot(ctx, tx, record.Slot{Issue: issue.Key, Index: index, AdmittedAt: time.Now()}); err != nil {
					return err
				}
				issue.Phase = next
				_, err := seedIssueAt(ctx, tx, records, issue, next)
				return err
			})
		}
		before := len(r.publisher.publishes())
		if ids := writeBatch(1, phase.Planning); len(ids) != 3 {
			t.Fatalf("readable batch = %v, want three rows", ids)
		}
		r.drain(t)
		if sent := statesPublished(t, r.publisher, before); len(sent) != 1 || len(sent[0].events) != 3 {
			t.Fatalf("readable batch published %#v, want one message with three events", sent)
		}
		before = len(r.publisher.publishes())
		ids := writeBatch(0, phase.Testing)
		if len(ids) != 3 {
			t.Fatalf("batch = %v, want three rows", ids)
		}
		if _, err := r.pool.Exec(t.Context(), `update outbox set payload = payload || '{"crit":["probeKey"],"probeKey":1}'::jsonb where id = $1`, ids[1]); err != nil {
			t.Fatal(err)
		}
		rows := r.stateRows(t)
		var head record.OutboxRow
		if err := store.Transact(t.Context(), r.pool, func(ctx context.Context, tx pgx.Tx) error {
			var claimed bool
			var err error
			head, claimed, err = r.records.ClaimRow(ctx, tx, ids[0], time.Now(), time.Minute)
			if err != nil {
				return err
			}
			if !claimed {
				t.Fatal("readable first row was not claimed")
			}
			return nil
		}); err != nil {
			t.Fatal(err)
		}
		if err := r.runner.execute(t.Context(), head); err != nil {
			t.Fatal(err)
		}
		sent := statesPublished(t, r.publisher, before)
		if len(sent) != 1 || len(sent[0].events) != 1 || sent[0].message.Seq != rows[0].seq || !sent[0].message.More {
			t.Fatalf("unreadable batch published %#v, want its first event only", sent)
		}
		remaining := r.stateRows(t)
		if len(remaining) != 2 || remaining[0].id != ids[1] || remaining[1].id != ids[2] {
			t.Fatalf("remaining state rows = %#v, want unreadable row and its successor", remaining)
		}
	})
	t.Run("RoleRuns-admission-does-not-duplicate-a-start", func(t *testing.T) {
		for _, unreadable := range []bool{false, true} {
			t.Run(map[bool]string{false: "no-queued-start", true: "unreadable-start"}[unreadable], func(t *testing.T) {
				ctx := t.Context()
				pool := isolatedOutboxPool(t)
				records := record.NewStore()
				st, err := testpg.OpenStore(ctx, pool.Config().ConnString())
				if err != nil {
					t.Fatal(err)
				}
				t.Cleanup(st.Close)
				st.Pool().UseProject(pool.Project())
				project, err := claim.ProjectToken(bootProject)
				if err != nil {
					t.Fatal(err)
				}
				root, child := "LEGION-1", "LEGION-2"
				if err := store.Transact(pg.InClass(ctx, pg.ClassFacts), pool, func(ctx context.Context, tx pgx.Tx) error {
					if err := recordtest.WriteIssue(ctx, tx, records, bootIssue(root, root, "in_progress", phase.Admitted)); err != nil {
						return err
					}
					if _, err := seedIssueAt(ctx, tx, records, bootIssue(child, root, "in_progress", phase.Implementing), phase.Implementing); err != nil {
						return err
					}
					if err := records.PutSlot(ctx, tx, record.Slot{Issue: root, Index: 0, AdmittedAt: time.Now()}); err != nil {
						return err
					}
					return openTreeTx(ctx, tx, bootProject, root)
				}); err != nil {
					t.Fatal(err)
				}
				token, err := claim.NewToken(project, child, claim.RoleImplementer)
				if err != nil {
					t.Fatal(err)
				}
				if _, err := st.AdmitClaim(ctx, supervise.Claim{Token: token, Project: project, Tree: root, Issue: child,
					Role: claim.RoleImplementer, Generation: 1, State: supervise.StateQueued,
					Session: "ses_implementer", SessionFile: "/dev/null"}); err != nil {
					t.Fatal(err)
				}
				var original record.OutboxRow
				if unreadable {
					row := mustOutboxRow(t, child, record.SuperviseRequest{Op: "start", Tree: root, Role: claim.RoleImplementer,
						Phase: phase.Implementing, Generation: 1, NeedsSlot: true, Task: "resume the implementer"}, time.Now())
					var fields map[string]json.RawMessage
					if err := json.Unmarshal(row.Payload, &fields); err != nil {
						t.Fatal(err)
					}
					fields["crit"] = json.RawMessage(`["probeKey"]`)
					fields["probeKey"] = json.RawMessage(`1`)
					row.Payload, err = json.Marshal(fields)
					if err != nil {
						t.Fatal(err)
					}
					row.ID = enqueueReaderRow(t, pool, records, row)
					original = row
				}
				if _, err := intake.ApplyFact(ctx, pool, "daemon", "boot-opaque-reader", intake.DaemonBooted{Boot: 1}, bootHandlers(t, records, 1)...); err != nil {
					t.Fatalf("apply admission pass: %v", err)
				}
				var starts int
				if err := pool.QueryRow(ctx, `select count(*) from outbox where issue = $1 and kind = 'supervise'
					and payload->>'op' = 'start' and payload->>'role' = 'implementer'`, child).Scan(&starts); err != nil {
					t.Fatal(err)
				}
				if starts != 1 {
					t.Fatalf("admission left %d implementer starts, want one", starts)
				}
				if unreadable {
					var unchanged bool
					err := pool.QueryRow(ctx, `select payload = $2::jsonb from outbox where id = $1`, original.ID, string(original.Payload)).Scan(&unchanged)
					if err != nil || !unchanged {
						t.Fatalf("original unreadable start %d unchanged = %v, %v", original.ID, unchanged, err)
					}
				}
			})
		}
	})
	t.Run("recovery readers leave unreadable starts alone", func(t *testing.T) {
		ctx, pool := t.Context(), isolatedOutboxPool(t)
		records := record.NewStore()
		noticeTree(t, pool, records, false)
		const tree = "LEGION-1"
		readable := mustOutboxRow(t, tree, record.SuperviseRequest{Op: "start", Tree: tree, Role: claim.RoleImplementer,
			Phase: phase.Implementing, Generation: 1, Entry: 11, Task: "continue", FreshSession: true, RecoveryRestart: true}, time.Now())
		malformed := readable
		malformed.Payload = json.RawMessage(`{"op":"start","tree":"LEGION-1","role":"implementer",
			"generation":"future","freshSession":true,"recoveryRestart":true}`)
		opaque := readable
		opaque.Payload = json.RawMessage(`{"op":"start","tree":"LEGION-1","role":"implementer","generation":1,
			"needsSlot":true,"freshSession":true,"recoveryRestart":true,"crit":["future"],"future":true}`)
		invalidClaim := readable
		invalidClaim.Payload = slices.Concat([]byte(`{"claim":"not/a/claim",`), readable.Payload[1:])
		readable.ID = enqueueReaderRow(t, pool, records, readable)
		malformed.ID = enqueueReaderRow(t, pool, records, malformed)
		opaque.ID = enqueueReaderRow(t, pool, records, opaque)
		invalidClaim.ID = enqueueReaderRow(t, pool, records, invalidClaim)
		if err := store.TransactScoped(ctx, pool, "probe the readable recovery starts", treelock.Exclusive(), func(ctx context.Context, tx pgx.Tx) error {
			owed, err := records.OwedStarts(ctx, tx, "LEGION")
			if err != nil {
				return fmt.Errorf("the unreadable recovery start blocked the admission reader: %w", err)
			}
			if len(owed) != 1 || owed[0].ID != readable.ID || !owed[0].RecoveryRestart {
				t.Fatalf("owed starts = %+v, want only the readable restart", owed)
			}
			closing, err := records.RecoveryRestartsOfTree(ctx, tx, "LEGION", tree)
			if err != nil {
				return err
			}
			if len(closing) != 1 || closing[0].ID != readable.ID {
				t.Fatalf("closing starts = %+v, want only readable restart %d", closing, readable.ID)
			}
			return records.DropTreeRecoveryRestarts(ctx, tx, "LEGION", tree, []int64{readable.ID, malformed.ID, opaque.ID, invalidClaim.ID})
		}); err != nil {
			t.Fatal(err)
		}
		var exists bool
		if err := pool.QueryRow(ctx, `select exists (select 1 from outbox where id = $1)`, readable.ID).Scan(&exists); err != nil || exists {
			t.Fatalf("readable restart %d still present = %t, %v, want it gone", readable.ID, exists, err)
		}
		for _, row := range []record.OutboxRow{malformed, opaque, invalidClaim} {
			var unchanged bool
			if err := pool.QueryRow(ctx, `select payload = $2::jsonb from outbox where id = $1`, row.ID, string(row.Payload)).Scan(&unchanged); err != nil || !unchanged {
				t.Fatalf("unreadable restart %d unchanged = %t, %v, want it intact", row.ID, unchanged, err)
			}
		}
	})
	// An added reader needs an explicit choice rather than inheriting another reader's behavior.
	choices := map[string]string{
		"daemon/daemon_state.go:pacedCatchUps":                   "skip",
		"daemon/notice_exceptions.go:releaseWaiting":             "skip",
		"daemon/notice_exceptions.go:rehold":                     "not-a-stored-row",
		"daemon/notice_exceptions.go:refusedNoReaderEnd":         "never",
		"dispatch/client.go:MessageBodiesSince":                  "not-a-stored-row",
		"intake/decode.go:decodeDispatchEvent":                   "not-a-stored-row",
		"intake/decode.go:decodeAskPayload":                      "not-a-stored-row",
		"intake/decode.go:decoded":                               "not-a-stored-row",
		"intake/decode.go:decodeCheckState":                      "not-a-stored-row",
		"intake/decode.go:decodeMessage":                         "not-a-stored-row",
		"intake/decode.go:decodeListenerWake":                    "not-a-stored-row",
		"intake/decode.go:decodeForeignIssueEvent":               "not-a-stored-row",
		"intake/decode.go:decodeDispatchIssueEvent":              "not-a-stored-row",
		"intake/decode.go:decodeGitHubFact":                      "not-a-stored-row",
		"intake/decode.go:decodeStreamConflict":                  "not-a-stored-row",
		"intake/decode.go:decodeStreamRead":                      "not-a-stored-row",
		"intake/decode.go:decodeStreamUnwatched":                 "not-a-stored-row",
		"intake/decode.go:isJSONObject":                          "not-a-stored-row",
		"intake/event_log.go:walkIssueEvents":                    "not-a-stored-row",
		"intake/handoff.go:DispatchOf":                           "not-a-stored-row",
		"intake/status_change.go:StatusChangeOf":                 "not-a-stored-row",
		"intake/watched_workflows.go:completedRun":               "not-a-stored-row",
		"reopenreport/report.go:readLog":                         "not-a-stored-row",
		"reopenreport/report.go:versionOf":                       "not-a-stored-row",
		"daemon/notice_exceptions.go:exceptionNotice":            "not-a-stored-row",
		"daemon/notice_routing.go:earlierNoticeFor":              "skip",
		"daemon/outbox.go:expediteNextRoleMessage":               "never",
		"daemon/outbox.go:finishRefused":                         "never",
		"daemon/outbox.go:stateEvents":                           "end-batch",
		"daemon/outbox_lanes.go:finishesItsOwnRow":               "never",
		"daemon/outbox_lanes.go:releaseHolds":                    "skip",
		"daemon/outbox_unreadable.go:unreadableListed":           "end-batch",
		"daemon/owner_step_notice.go:ownerStepOfRow":             "never",
		"outbox/registry.go:Run":                                 "never",
		"record/intake_failures.go:countIntakeGiveUp":            "skip",
		"record/merge_reads.go:PendingMergeRead":                 "opaque",
		"record/merge_reads.go:UnreadMergeReads":                 "skip",
		"record/outbox.go:decodeOutboxJSON":                      "decoder",
		"record/outbox_readable.go:init":                         "decoder",
		"record/project.go:eachSetBack":                          "skip",
		"record/store_generation.go:queuedChanges":               "skip",
		"record/store_outbox_readers.go:pauseHeldClaim":          "opaque",
		"record/store_outbox_queue.go:NameUndeliveredHookPrompt": "skip",
		"record/store_outbox_queue.go:OwedStarts":                "skip",
		"record/store_outbox_queue.go:RecoveryRestartsOfTree":    "skip",
		"record/store_role_runs.go:RoleRuns":                     "opaque",
		"record/store_outbox_readers.go:QueuedLookStarts":        "opaque",
		"store/noticelog/noticelog.go:Queued":                    "not-a-stored-row",
		"store/workspace_release.go:noReaderNoticeRow":           "not-a-stored-row",
		"workflow/linger.go:dropUnwaitedBasisSeeds":              "end-batch",
	}
	// A function that reads the payload at more than one call names each call.
	sites := map[string]int{
		"intake/decode.go:decodeDispatchEvent": 7,
		"intake/handoff.go:DispatchOf":         2,
		"reopenreport/report.go:versionOf":     2,
	}
	_, file, _, ok := runtime.Caller(0)
	if !ok {
		t.Fatal("cannot locate daemon sources")
	}
	root := filepath.Dir(filepath.Dir(filepath.Dir(testcheckout.Runfile(file))))
	found := map[string]int{}
	raw := map[string][]token.Position{}
	for _, site := range outboxReaderSites(t, root) {
		found[site.key]++
		if _, ok := choices[site.key]; !ok {
			t.Errorf("unclassified reader %s at %s", site.key, site.at)
		}
		if site.raw {
			raw[site.key] = append(raw[site.key], site.at)
		}
	}
	stored := 0
	for key, choice := range choices {
		want := 1
		if n, ok := sites[key]; ok {
			want = n
		}
		if found[key] != want {
			t.Errorf("reader table %s has %d sites, want %d", key, found[key], want)
		}
		if choice == "not-a-stored-row" || choice == "decoder" {
			continue
		}
		// Only the decoder's verdict tells a row this build cannot read, so every reader of a stored
		// row takes it, whatever its choice: a raw read sees a row with an unknown value as a
		// readable one, and a reader that never sees one answers an error for one.
		if len(raw[key]) > 0 {
			t.Errorf("reader %s reads a stored outbox row with encoding/json at %v; a reader whose choice is %s takes record.DecodeOutboxPayload's verdict", key, raw[key], choice)
		}
		stored += found[key]
		t.Logf("outbox reader %s: %s", key, choice)
	}
	t.Logf("stored outbox reader sites: %d", stored)
	t.Run("statements", everyOutboxChangeHasReadableGuard)
}

func readerRowWith(t *testing.T, row record.OutboxRow, key, raw string) record.OutboxRow {
	t.Helper()
	row.Payload = setKey(key, raw).apply(t, row.Payload)
	return row
}

var (
	outboxSelectList = regexp.MustCompile(`(?is)\bselect\b(.*?)\bfrom\s+(?:public\.)?outbox\b`)
	payloadColumn    = regexp.MustCompile(`(?is)^(?:\w+\.)?payload(?:\s*::\s*\w+)?(?:\s+(?:as\s+)?\w+)?$`)
)

// payloadColumns is the position of outbox's payload column in each select list of sql that reads
// from outbox.
func payloadColumns(sql string) []int {
	var positions []int
	for _, match := range outboxSelectList.FindAllStringSubmatch(sql, -1) {
		depth, start, column := 0, 0, 0
		list := match[1] + ","
		for i, r := range list {
			switch {
			case r == '(':
				depth++
			case r == ')':
				depth--
			case r == ',' && depth == 0:
				if payloadColumn.MatchString(strings.TrimSpace(list[start:i])) {
					positions = append(positions, column)
				}
				start, column = i+1, column+1
			}
		}
	}
	return positions
}

type outboxReaderSite struct {
	key string // the file under internal/, then its function
	at  token.Position
	raw bool // encoding/json reads the payload, rather than record.DecodeOutboxPayload
}

// outboxReaderSites is each call in the production Go files under root that reads an outbox
// payload: a call of record.DecodeOutboxPayload, and a call of json.Unmarshal or json.NewDecoder on
// a payload. A payload is a Payload field, a value its function scanned from SQL that selects the
// payload column of outbox, or a parameter that some call in the tree passes either of those to.
// That SQL is a string literal, a sum of them, or a package-level constant or variable of the
// function's package.
func outboxReaderSites(t *testing.T, root string) []outboxReaderSite {
	t.Helper()
	type source struct {
		relative string
		dir      string
		fset     *token.FileSet
		file     *ast.File
		imports  map[string]string
		json     map[string]bool
	}
	var sources []source
	values := map[string]map[string]ast.Expr{}
	functions := map[string]map[string][]*ast.FuncDecl{}
	methods := map[string]map[string][]*ast.FuncDecl{}
	dirs := map[string]string{}
	err := filepath.WalkDir(root, func(path string, entry fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if entry.IsDir() {
			if entry.Name() == "testdata" || strings.HasPrefix(entry.Name(), ".") {
				return filepath.SkipDir
			}
			return nil
		}
		if !strings.HasSuffix(path, ".go") || strings.HasSuffix(path, "_test.go") {
			return nil
		}
		fset := token.NewFileSet()
		file, err := parser.ParseFile(fset, path, nil, 0)
		if err != nil {
			return err
		}
		relative, err := filepath.Rel(root, path)
		if err != nil {
			return err
		}
		dir := filepath.Dir(path)
		dirs[filepath.ToSlash(filepath.Dir(relative))] = dir
		if values[dir] == nil {
			values[dir], functions[dir], methods[dir] = map[string]ast.Expr{}, map[string][]*ast.FuncDecl{}, map[string][]*ast.FuncDecl{}
		}
		imports, jsonAliases := map[string]string{}, map[string]bool{}
		for _, imported := range file.Imports {
			importPath, err := strconv.Unquote(imported.Path.Value)
			if err != nil {
				return err
			}
			alias := importPath[strings.LastIndex(importPath, "/")+1:]
			if imported.Name != nil {
				alias = imported.Name.Name
			}
			imports[alias] = importPath
			if importPath == "encoding/json" {
				jsonAliases[alias] = true
			}
		}
		for _, declaration := range file.Decls {
			switch declaration := declaration.(type) {
			case *ast.FuncDecl:
				if declaration.Recv == nil {
					functions[dir][declaration.Name.Name] = append(functions[dir][declaration.Name.Name], declaration)
				} else {
					methods[dir][declaration.Name.Name] = append(methods[dir][declaration.Name.Name], declaration)
				}
			case *ast.GenDecl:
				if declaration.Tok != token.CONST && declaration.Tok != token.VAR {
					continue
				}
				for _, spec := range declaration.Specs {
					value := spec.(*ast.ValueSpec)
					for i, name := range value.Names {
						if i < len(value.Values) {
							values[dir][name.Name] = value.Values[i]
						}
					}
				}
			}
		}
		sources = append(sources, source{strings.TrimPrefix(filepath.ToSlash(relative), "internal/"), dir, fset, file, imports, jsonAliases})
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	// scan is what a declaration scanned from SQL that selects outbox payloads, by expression.
	scan := map[ast.Decl]map[string]bool{}
	// passed is each parameter of a function that some call passes a payload to, by name.
	passed := map[*ast.FuncDecl]map[string]bool{}
	// payload says whether expr, in declaration, holds a payload; a parameter counts only with
	// viaParameters, so a payload is followed through one call.
	payload := func(declaration ast.Decl, expr ast.Expr, viaParameters bool) bool {
		fn, _ := declaration.(*ast.FuncDecl)
		found := false
		ast.Inspect(expr, func(node ast.Node) bool {
			switch node := node.(type) {
			case *ast.SelectorExpr:
				found = found || node.Sel.Name == "Payload" || scan[declaration][types.ExprString(node)]
			case *ast.Ident:
				found = found || scan[declaration][node.Name] || viaParameters && passed[fn][node.Name]
			}
			return true
		})
		return found
	}
	for _, src := range sources {
		var text func(expr ast.Expr, depth int) (string, bool)
		text = func(expr ast.Expr, depth int) (string, bool) {
			if depth > 8 {
				return "", false
			}
			switch expr := expr.(type) {
			case *ast.BasicLit:
				if expr.Kind != token.STRING {
					return "", false
				}
				value, err := strconv.Unquote(expr.Value)
				return value, err == nil
			case *ast.ParenExpr:
				return text(expr.X, depth+1)
			case *ast.BinaryExpr:
				left, ok := text(expr.X, depth+1)
				if !ok || expr.Op != token.ADD {
					return "", false
				}
				right, ok := text(expr.Y, depth+1)
				return left + right, ok
			case *ast.Ident:
				if value, ok := values[src.dir][expr.Name]; ok {
					return text(value, depth+1)
				}
			}
			return "", false
		}
		for _, declaration := range src.file.Decls {
			columns := map[int]bool{}
			ast.Inspect(declaration, func(node ast.Node) bool {
				switch node := node.(type) {
				case *ast.BasicLit, *ast.BinaryExpr, *ast.Ident:
					if sql, ok := text(node.(ast.Expr), 0); ok {
						for _, column := range payloadColumns(sql) {
							columns[column] = true
						}
					}
				}
				return true
			})
			if len(columns) == 0 {
				continue
			}
			scanned := map[string]bool{}
			ast.Inspect(declaration, func(node ast.Node) bool {
				call, ok := node.(*ast.CallExpr)
				if !ok {
					return true
				}
				if selector, ok := call.Fun.(*ast.SelectorExpr); ok && selector.Sel.Name == "Scan" {
					for i, arg := range call.Args {
						if address, ok := arg.(*ast.UnaryExpr); ok && address.Op == token.AND {
							arg = address.X
						}
						if columns[i] {
							scanned[types.ExprString(arg)] = true
						}
					}
				}
				return true
			})
			scan[declaration] = scanned
		}
	}
	for _, src := range sources {
		for _, declaration := range src.file.Decls {
			ast.Inspect(declaration, func(node ast.Node) bool {
				call, ok := node.(*ast.CallExpr)
				if !ok {
					return true
				}
				var callees []*ast.FuncDecl
				switch fun := call.Fun.(type) {
				case *ast.Ident:
					callees = functions[src.dir][fun.Name]
				case *ast.SelectorExpr:
					callees = methods[src.dir][fun.Sel.Name]
					if pkg, ok := fun.X.(*ast.Ident); ok {
						if importPath, imported := src.imports[pkg.Name]; imported {
							callees = nil
							for relative, dir := range dirs {
								if strings.HasSuffix(importPath, "/"+relative) {
									callees = functions[dir][fun.Sel.Name]
								}
							}
						}
					}
				}
				for _, callee := range callees {
					var params []string
					for _, field := range callee.Type.Params.List {
						for _, name := range field.Names {
							params = append(params, name.Name)
						}
					}
					for i, arg := range call.Args {
						if i < len(params) && payload(declaration, arg, false) {
							if passed[callee] == nil {
								passed[callee] = map[string]bool{}
							}
							passed[callee][params[i]] = true
						}
					}
				}
				return true
			})
		}
	}
	var sites []outboxReaderSite
	for _, src := range sources {
		for _, declaration := range src.file.Decls {
			name := "<package>"
			if fn, ok := declaration.(*ast.FuncDecl); ok {
				name = fn.Name.Name
			}
			key := src.relative + ":" + name
			ast.Inspect(declaration, func(node ast.Node) bool {
				call, ok := node.(*ast.CallExpr)
				if !ok {
					return true
				}
				name := ""
				switch fun := call.Fun.(type) {
				case *ast.Ident:
					name = fun.Name
					if src.json["."] && (name == "Unmarshal" || name == "NewDecoder") {
						name = "json." + name
					}
				case *ast.SelectorExpr:
					if fun.Sel.Name == "DecodeOutboxPayload" {
						name = "DecodeOutboxPayload"
					} else if pkg, ok := fun.X.(*ast.Ident); ok && src.json[pkg.Name] {
						name = "json." + fun.Sel.Name
					}
				}
				site := outboxReaderSite{key: key, at: src.fset.Position(call.Pos())}
				match := name == "DecodeOutboxPayload"
				if name == "json.Unmarshal" || name == "json.NewDecoder" {
					site.raw = slices.ContainsFunc(call.Args, func(arg ast.Expr) bool { return payload(declaration, arg, true) })
					match = site.raw
				}
				if match {
					sites = append(sites, site)
				}
				return true
			})
		}
	}
	return sites
}
