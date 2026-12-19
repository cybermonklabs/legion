package daemon

import (
	"context"
	"encoding/json"
	"errors"
	"go/ast"
	"go/parser"
	"go/token"
	"io/fs"
	"path/filepath"
	"runtime"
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
		readable := mustOutboxRow(t, "LEGION-1", record.Notice{Kind: "pr-blocked", Role: claim.RoleArchitect}, later)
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
	t.Run("finishesItsOwnRow", func(t *testing.T) {
		row := record.OutboxRow{Kind: record.OutboxKindIssueBundle, Issue: "LEGION-208", Payload: []byte(`{"tree":"LEGION-208","generation":3,"treeGeneration":7,"role":"tester","closeRoles":["tester"]}`)}
		if !finishesItsOwnRow(row) {
			t.Fatal("readable close check should finish itself")
		}
		row.Payload = []byte(`{"tree":"LEGION-208","generation":3,"treeGeneration":7,"role":"tester","closeRoles":["tester"],"crit":["probeKey"],"probeKey":1}`)
		if finishesItsOwnRow(row) {
			t.Fatal("unreadable row counted as one that finishes itself")
		}
	})
	t.Run("ownerStepOfRow", func(t *testing.T) {
		readable := record.OutboxRow{Kind: record.OutboxKindNotice, Payload: []byte(`{"ownerStep":{"task":"default","kind":"step","place":1,"starts":2}}`)}
		if got := ownerStepOfRow(readable); got == nil || got.Starts != 2 {
			t.Fatalf("readable owner step = %#v", got)
		}
		row := record.OutboxRow{Kind: record.OutboxKindNotice, Payload: []byte(`{"ownerStep":5}`)}
		if ownerStepOfRow(row) != nil {
			t.Fatal("malformed owner step was read")
		}
	})
	t.Run("claimed-row-refusals", func(t *testing.T) {
		row := record.OutboxRow{Kind: "probe_unknown_kind", Issue: "LEGION-208", Payload: []byte(`{}`)}
		r := &outbox{}
		if err := r.run(context.Background(), row); err == nil {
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
		if err := r.runner.run(t.Context(), head); err != nil {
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
				st, err := store.Open(ctx, pool.Config().ConnString())
				if err != nil {
					t.Fatal(err)
				}
				t.Cleanup(st.Close)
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
					Role: claim.RoleImplementer, Generation: 1, State: supervise.StateSuspended,
					SuspendedBy: supervise.SuspendedByDaemon, Session: "ses_implementer", SessionFile: "/dev/null"}); err != nil {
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
		"intake/event_log.go:walkIssueEvents":                    "not-a-stored-row",
		"intake/handoff.go:DispatchOf":                           "not-a-stored-row",
		"intake/status_change.go:StatusChangeOf":                 "not-a-stored-row",
		"intake/watched_workflows.go:failedRun":                  "not-a-stored-row",
		"reopenreport/report.go:readLog":                         "not-a-stored-row",
		"reopenreport/report.go:versionOf":                       "not-a-stored-row",
		"daemon/notice_exceptions.go:exceptionNotice":            "not-a-stored-row",
		"daemon/notice_routing.go:earlierNoticeFor":              "skip",
		"daemon/outbox.go:expediteNextRoleMessage":               "never",
		"daemon/outbox.go:finishRefused":                         "never",
		"daemon/outbox.go:run":                                   "never",
		"daemon/outbox.go:stateEvents":                           "end-batch",
		"daemon/outbox_lanes.go:finishesItsOwnRow":               "never",
		"daemon/outbox_unreadable.go:unreadableListed":           "hold",
		"daemon/owner_step_notice.go:ownerStepOfRow":             "never",
		"record/intake_failures.go:countIntakeGiveUp":            "skip",
		"record/outbox.go:decodeOutboxJSON":                      "decoder",
		"record/project.go:eachSetBack":                          "skip",
		"record/store_generation.go:queuedChanges":               "skip",
		"record/store_outbox_readers.go:pauseHeldClaim":          "opaque",
		"record/store_outbox_queue.go:NameUndeliveredHookPrompt": "skip",
		"record/store_role_runs.go:RoleRuns":                     "opaque",
		"record/store_outbox_readers.go:QueuedLookStarts":        "opaque",
		"store/workspace_release.go:noReaderNoticeRow":           "not-a-stored-row",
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
		relative = strings.TrimPrefix(filepath.ToSlash(relative), "internal/")
		jsonAliases := map[string]bool{}
		for _, imported := range file.Imports {
			name, err := strconv.Unquote(imported.Path.Value)
			if err != nil {
				return err
			}
			if name == "encoding/json" {
				alias := "json"
				if imported.Name != nil {
					alias = imported.Name.Name
				}
				jsonAliases[alias] = true
			}
		}
		for _, declaration := range file.Decls {
			name := "<package>"
			if fn, ok := declaration.(*ast.FuncDecl); ok {
				name = fn.Name.Name
			}
			key := relative + ":" + name
			ast.Inspect(declaration, func(node ast.Node) bool {
				call, ok := node.(*ast.CallExpr)
				if !ok {
					return true
				}
				name := ""
				switch fun := call.Fun.(type) {
				case *ast.Ident:
					name = fun.Name
					if jsonAliases["."] && (name == "Unmarshal" || name == "NewDecoder") {
						name = "json." + name
					}
				case *ast.SelectorExpr:
					if fun.Sel.Name == "DecodeOutboxPayload" {
						name = "DecodeOutboxPayload"
					} else if pkg, ok := fun.X.(*ast.Ident); ok && jsonAliases[pkg.Name] {
						name = "json." + fun.Sel.Name
					}
				}
				match := name == "DecodeOutboxPayload"
				if name == "json.Unmarshal" || name == "json.NewDecoder" {
					for _, arg := range call.Args {
						ast.Inspect(arg, func(n ast.Node) bool {
							if selector, ok := n.(*ast.SelectorExpr); ok && selector.Sel.Name == "Payload" {
								match = true
							}
							return true
						})
					}
				}
				if match {
					found[key]++
					if _, ok := choices[key]; !ok {
						t.Errorf("unclassified reader %s at %s", key, fset.Position(call.Pos()))
					}
				}
				return true
			})
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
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
		if choice != "not-a-stored-row" && choice != "decoder" {
			stored += found[key]
			t.Logf("outbox reader %s: %s", key, choice)
		}
	}
	t.Logf("stored outbox reader sites: %d", stored)
}
