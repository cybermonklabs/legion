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
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/treelifecycle"
)

type unreadableWaitingStore struct {
	record.Store
	rows []record.OutboxRow
}

func (s unreadableWaitingStore) WaitingNotices(context.Context, pgx.Tx, string, time.Time) ([]record.OutboxRow, error) {
	return s.rows, nil
}

// unreadableCrit starts from a readable row, so the unknown crit name alone causes refusal.
func unreadableCrit(t *testing.T, row record.OutboxRow) record.OutboxRow {
	t.Helper()
	if _, unreadable := record.DecodeOutboxPayload(row); unreadable != nil {
		t.Fatalf("control row is unreadable: %v", unreadable)
	}
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(row.Payload, &fields); err != nil { t.Fatal(err) }
	fields["crit"] = json.RawMessage(`["future"]`)
	var err error
	row.Payload, err = json.Marshal(fields)
	if err != nil { t.Fatal(err) }
	if _, unreadable := record.DecodeOutboxPayload(row); unreadable == nil || unreadable.Why != record.UnreadableCrit {
		t.Fatalf("planted crit = %v, want crit refusal", unreadable)
	}
	return row
}

func TestEveryReaderOfAnOutboxRowLeavesAnUnreadableRowAlone(t *testing.T) {
	t.Parallel()
	t.Run("inventory", outboxReaderInventory)
	t.Run("state and releaseWaiting", unreadableWaitingNoticeDoesNotBreakStateOrRelease)
	t.Run("stateEvents", unreadableStateEventEndsThePublishedBatch)
	t.Run("RoleRuns and admission", admissionDoesNotDuplicateAnUnreadableStart)
	t.Run("QueuedLookStarts and RoleRuns", unreadableLookAndRoleRuns)
	t.Run("eachSetBack", unreadableSetBackIsSkipped)
	t.Run("NameUndeliveredHookPrompt", unreadableHookOpensNewMessage)
	t.Run("queuedChanges", unreadableChangesAreSkipped)
	t.Run("pauseHeldClaim", unreadablePauseClaimIsOpaque)
	t.Run("countIntakeGiveUp", unreadableIntakeNoticeOpensNewNotice)
	row := unreadableCrit(t, mustOutboxRow(t, "LEGION-1", record.Notice{
		Kind: "catch-up", Role: claim.RoleArchitect, CatchUp: &record.CatchUp{Generation: 1, Launch: 1},
	}, time.Now().Add(time.Hour)))
	row.ID = 5
	t.Run("pacedCatchUps", func(t *testing.T) {
		wakes, err := pacedCatchUps(context.Background(), nil, unreadableWaitingStore{rows: []record.OutboxRow{row}}, "legion", "LEGION", time.Now(), nil)
		if err != nil || len(wakes) != 0 { t.Fatalf("wakes = %v, %v; want no wakes and no error", wakes, err) }
	})
	t.Run("earlierNoticeFor", func(t *testing.T) {
		id, _, _ := earlierNoticeFor(treeSnapshot{earlier: []record.OutboxRow{row}}, claim.Token("architect"), func(claim.Token) bool { return true })
		if id != 0 { t.Fatalf("unreadable notice blocks row as %d", id) }
	})
	for name, run := range map[string]func() error{
		"run": func() error { return (&outbox{}).run(context.Background(), row) },
		"finishRefused": func() error { return (&outbox{}).finishRefused(context.Background(), row, errors.New("refused")) },
	} {
		t.Run(name, func(t *testing.T) {
			var unreadable *record.Unreadable
			if err := run(); !errors.As(err, &unreadable) { t.Errorf("%s = %v, want unreadable", name, err) }
		})
	}
	t.Run("ownerStepOfRow", func(t *testing.T) {
		clean := mustOutboxRow(t, "LEGION-1", ownerStepOf("default", 1, 0), time.Now())
		if ownerStepOfRow(clean) == nil { t.Fatal("control owner step was not found") }
		if ownerStepOfRow(unreadableCrit(t, clean)) != nil { t.Fatal("unreadable notice counted as an owner step") }
	})
	t.Run("finishesItsOwnRow", func(t *testing.T) {
		clean := mustOutboxRow(t, "LEGION-1", record.IssueWorkspaceCheck{
			Tree: "LEGION-1", Generation: 1, TreeGeneration: 1, Launcher: true, Close: true,
		}, time.Now())
		if !finishesItsOwnRow(clean) { t.Fatal("control close check does not finish its row") }
		if finishesItsOwnRow(unreadableCrit(t, clean)) { t.Fatal("unreadable row counted as finishing itself") }
	})
}

func outboxReaderInventory(t *testing.T) {
	t.Parallel()
	choices := map[string]string{
		"record/intake_failures.go:countIntakeGiveUp": "skip",
		"record/project.go:eachSetBack": "skip",
		"record/store.go:queuedChanges": "skip",
		"record/store.go:pauseHeldClaim": "opaque",
		"record/store.go:NameUndeliveredHookPrompt": "skip",
		"record/store.go:RoleRuns": "opaque",
		"record/store.go:QueuedLookStarts": "opaque",
		"record/outbox.go:decodeOutboxJSON": "not-a-stored-row",
		"store/workspace_release.go:noReaderNoticeRow": "not-a-stored-row",
		"daemon/daemon.go:pacedCatchUps": "skip",
		"daemon/notice_exceptions.go:exceptionNotice": "not-a-stored-row",
		"daemon/notice_exceptions.go:releaseWaiting": "skip",
		"daemon/notice_routing.go:earlierNoticeFor": "skip",
		"daemon/outbox.go:finishRefused": "never",
		"daemon/outbox.go:run": "never",
		"daemon/outbox.go:stateEvents": "end-batch",
		"daemon/outbox_lanes.go:finishesItsOwnRow": "never",
		"daemon/owner_step_notice.go:ownerStepOfRow": "never",
		"daemon/notice_exceptions.go:rehold": "not-a-stored-row",
		"dispatch/client.go:MessageBodiesSince": "not-a-stored-row",
		"intake/decode.go:decodeDispatchEvent": "not-a-stored-row",
		"intake/decode.go:decodeAskPayload": "not-a-stored-row",
		"intake/event_log.go:walkIssueEvents": "not-a-stored-row",
		"intake/status_change.go:StatusChangeOf": "not-a-stored-row",
	}
	root := filepath.Join("..", "..")
	found := make(map[string]int)
	err := filepath.WalkDir(root, func(path string, entry fs.DirEntry, walkErr error) error {
		if walkErr != nil { return walkErr }
		if entry.IsDir() {
			if path != root && (entry.Name() == "testdata" || strings.HasPrefix(entry.Name(), ".")) { return filepath.SkipDir }
			return nil
		}
		if !strings.HasSuffix(path, ".go") || strings.HasSuffix(path, "_test.go") { return nil }
		set := token.NewFileSet()
		tree, err := parser.ParseFile(set, path, nil, 0)
		if err != nil { return err }
		rel, err := filepath.Rel(root, path)
		if err != nil { return err }
		for _, decl := range tree.Decls {
			fn, ok := decl.(*ast.FuncDecl)
			if !ok || fn.Body == nil { continue }
			ast.Inspect(fn.Body, func(n ast.Node) bool {
				call, ok := n.(*ast.CallExpr)
				if !ok { return true }
				isDecode := false
				switch name := call.Fun.(type) {
				case *ast.Ident:
					isDecode = name.Name == "DecodeOutboxPayload"
				case *ast.SelectorExpr:
					if x, ok := name.X.(*ast.Ident); ok {
						isDecode = x.Name == "record" && name.Sel.Name == "DecodeOutboxPayload"
						if x.Name == "json" && (name.Sel.Name == "Unmarshal" || name.Sel.Name == "NewDecoder") {
							for _, arg := range call.Args {
								ast.Inspect(arg, func(n ast.Node) bool {
									selector, ok := n.(*ast.SelectorExpr)
									if !ok || selector.Sel.Name != "Payload" { return true }
									isDecode = true
									return true
								})
							}
						}
					}
				}
				if isDecode {
					key := strings.TrimPrefix(filepath.ToSlash(rel), "internal/") + ":" + fn.Name.Name
					found[key]++
					if _, ok := choices[key]; !ok { t.Errorf("reader %s:%s has no choice", set.Position(call.Pos()), fn.Name.Name) }
				}
				return true
			})
		}
		return nil
	})
	if err != nil { t.Fatal(err) }
	for site, choice := range choices {
		want := 1
		if site == "intake/decode.go:decodeDispatchEvent" { want = 7 }
		if found[site] != want { t.Errorf("%s (%s) has %d readers, want %d", site, choice, found[site], want) }
	}
}

func unreadableWaitingNoticeDoesNotBreakStateOrRelease(t *testing.T) {
	t.Parallel()
	r := newStateRig(t)
	now := time.Now().UTC().Truncate(time.Microsecond)
	due := now.Add(time.Hour)
	var id int64
	r.seed(t, func(ctx context.Context, tx pgx.Tx, records *record.Postgres) error {
		var err error
		id, err = records.EnqueueID(ctx, tx, record.OutboxRow{
			Issue: "LEGION-1", Kind: record.OutboxKindNotice, NextAt: due,
			Payload: json.RawMessage(`{"kind":"catch-up","crit":["future"]}`),
		})
		return err
	})
	r.serveState(t, source{runtime: "tmux", admissionCap: 1, startedAt: now})
	r.getState(t)
	if err := r.runner.releaseWaiting(context.Background(), claim.Token("architect")); err != nil {
		t.Fatalf("releaseWaiting: %v", err)
	}
	var after time.Time
	err := store.Transact(context.Background(), r.pool, func(ctx context.Context, tx pgx.Tx) error {
		return tx.QueryRow(ctx, "select next_at from outbox where id = $1", id).Scan(&after)
	})
	if err != nil { t.Fatal(err) }
	if !after.Equal(due) { t.Fatalf("unreadable notice moved from %s to %s", due, after) }
}

func unreadableStateEventEndsThePublishedBatch(t *testing.T) {
	t.Parallel()
	r := newStateRig(t)
	issue := stateIssue()
	r.commit(t, r.records, func(ctx context.Context, tx pgx.Tx, records record.Store) error {
		if err := records.PutIssue(ctx, tx, issue); err != nil { return err }
		return records.PutSlot(ctx, tx, record.Slot{Issue: issue.Key, Index: 0, AdmittedAt: time.Now()})
	})
	r.drain(t)
	before := len(r.publisher.publishes())
	ids := r.commit(t, r.records, func(ctx context.Context, tx pgx.Tx, records record.Store) error {
		if err := records.ReleaseSlot(ctx, tx, issue.Key); err != nil { return err }
		if err := records.PutSlot(ctx, tx, record.Slot{Issue: issue.Key, Index: 1, AdmittedAt: time.Now()}); err != nil { return err }
		issue.Phase = phase.Planning
		return records.PutIssue(ctx, tx, issue)
	})
	if len(ids) != 3 { t.Fatalf("state rows = %v, want three", ids) }
	rows := r.stateRows(t)
	if _, err := r.pool.Exec(context.Background(), `update outbox set payload = payload || '{"crit":["future"]}'::jsonb where id = $1`, ids[1]); err != nil { t.Fatal(err) }
	r.drain(t)
	published := statesPublished(t, r.publisher, before)
	if len(published) != 1 || len(published[0].events) != 1 || published[0].message.Seq != rows[0].seq || !published[0].message.More {
		t.Fatalf("published = %+v, want the first event only, with more", published)
	}
	left := r.stateRows(t)
	if len(left) != 2 || left[0].id != ids[1] || left[1].id != ids[2] {
		t.Fatalf("remaining state rows = %+v, want unreadable row and its successor", left)
	}
}

func admissionDoesNotDuplicateAnUnreadableStart(t *testing.T) {
	t.Parallel()
	for _, queued := range []bool{false, true} {
		name := "control without queued start"
		if queued { name = "unreadable queued start" }
		t.Run(name, func(t *testing.T) {
			r := newAdmissionStateRig(t)
			root := r.root("LEGION-100", "A", "needs_review")
			root.Phase, root.DispatchStatus, root.LastDispatchSeq = phase.Accepting, "needs_review", 1
			member := r.root("LEGION-101", "B", "in_progress")
			member.Tree, member.Parent, member.Phase, member.DispatchStatus, member.LastDispatchSeq = root.Key, &root.Key, phase.Testing, "in_progress", 2
			project, err := claim.ProjectToken("LEGION")
			if err != nil { t.Fatal(err) }
			token, err := claim.NewToken(project, member.Key, claim.RoleTester)
			if err != nil { t.Fatal(err) }
			r.seed(t, func(ctx context.Context, tx pgx.Tx, records *record.Postgres) error {
				if err := records.PutIssue(ctx, tx, root); err != nil { return err }
				if _, err := records.OpenTreeLifecycle(ctx, tx, "legion", root.Key, treelifecycle.AuthorityWorkflow); err != nil { return err }
				if err := records.PutIssue(ctx, tx, member); err != nil { return err }
				if err := records.PutSlot(ctx, tx, record.Slot{Issue: member.Key, Index: 0, AdmittedAt: time.Now()}); err != nil { return err }
				if err := records.PutPhase(ctx, tx, record.PhaseRow{Issue: member.Key, Role: claim.RoleTester, Claim: token, Entry: 1, EntryTask: "Test the change.", EntryRaisedAt: time.Now()}); err != nil { return err }
				if queued {
					return records.Enqueue(ctx, tx, record.OutboxRow{Issue: member.Key, Kind: record.OutboxKindSupervise, NextAt: time.Now(),
						Payload: json.RawMessage(`{"op":"start","tree":"LEGION-100","role":"tester","generation":1,"phase":"testing","task":"Test the change.","entry":1,"crit":["future"]}`)})
				}
				return nil
			})
			r.apply(t, "entry-sweep", "unreadable-start", intake.EntrySweep{})
			var count int
			err = r.pool.QueryRow(context.Background(), `select count(*) from outbox where issue = $1 and kind = 'supervise' and payload->>'op' = 'start' and payload->>'role' = 'tester'`, member.Key).Scan(&count)
			if err != nil { t.Fatal(err) }
			if count != 1 { t.Fatalf("tester starts = %d, want exactly one", count) }
		})
	}
}

func unreadableLookAndRoleRuns(t *testing.T) {
	t.Parallel()
	r := newStateRig(t)
	ctx := context.Background()
	issue := record.Issue{Key: "LEGION-208", Tree: "LEGION-208", Generation: 1}
	key := record.RunKey("legion-legion-legion-208-tester", issue, claim.RoleTester)
	err := store.Transact(ctx, r.pool, func(ctx context.Context, tx pgx.Tx) error {
		id, err := r.records.EnqueueID(ctx, tx, record.OutboxRow{Issue: issue.Key, Kind: record.OutboxKindSupervise, Attempts: 2, NextAt: time.Now(),
			Payload: json.RawMessage(`{"op":"start","tree":"LEGION-208","role":"tester","generation":1,"checkLook":1,"crit":["future"]}`)})
		if err != nil { return err }
		runs, err := r.records.RoleRuns(ctx, tx, []record.RoleRunKey{key})
		if err != nil { return err }
		queued := runs[key.Token()].Queued
		if len(queued) != 1 || queued[0].ID != id || queued[0].Unreadable == nil || queued[0].Attempts != 2 {
			t.Errorf("queued run = %+v, want unreadable row %d with two attempts", queued, id)
		}
		starts, unreadable, err := r.records.QueuedLookStarts(ctx, tx, issue.Key, claim.RoleTester)
		if err != nil { return err }
		if !unreadable || len(starts) != 0 { t.Errorf("look starts = %+v, unreadable %t", starts, unreadable) }
		return nil
	})
	if err != nil { t.Fatal(err) }
}

func unreadableSetBackIsSkipped(t *testing.T) {
	t.Parallel()
	r := newStateRig(t)
	err := store.Transact(context.Background(), r.pool, func(ctx context.Context, tx pgx.Tx) error {
		for i, observed := range []string{"done", "todo"} {
			row, err := record.NewOutboxRow("LEGION-208", record.ReassertStatusWrite("in_progress", observed, int64(i+1)), time.Now())
			if err != nil { return err }
			id, err := r.records.EnqueueID(ctx, tx, row)
			if err != nil { return err }
			if i == 1 {
				if _, err := tx.Exec(ctx, `update outbox set payload = payload || '{"crit":["future"]}'::jsonb where id = $1`, id); err != nil { return err }
			}
		}
		got, err := record.ReassertedStatuses(ctx, r.records, tx, "LEGION-208")
		if err != nil { return err }
		if !got["done"] || got["todo"] || len(got) != 1 { t.Errorf("reasserted statuses = %v, want only the readable done", got) }
		return nil
	})
	if err != nil { t.Fatal(err) }
}

func unreadableHookOpensNewMessage(t *testing.T) {
	t.Parallel()
	r := newStateRig(t)
	now := time.Now()
	err := store.Transact(context.Background(), r.pool, func(ctx context.Context, tx pgx.Tx) error {
		row, err := record.NewOutboxRow("LEGION-208", record.UndeliveredHookPrompts{Role: claim.RoleArchitect, Paragraphs: []string{"first"}}.Message("LEGION-208"), now.Add(time.Hour))
		if err != nil { return err }
		id, err := r.records.EnqueueID(ctx, tx, row)
		if err != nil { return err }
		if _, err := tx.Exec(ctx, `update outbox set payload = payload || '{"crit":["future"]}'::jsonb where id = $1`, id); err != nil { return err }
		var before, after []byte
		if err := tx.QueryRow(ctx, `select payload from outbox where id = $1`, id).Scan(&before); err != nil { return err }
		_, opened, err := r.records.NameUndeliveredHookPrompt(ctx, tx, "LEGION-208", claim.RoleArchitect, "second", now, time.Hour)
		if err != nil { return err }
		if !opened { t.Error("joined an unreadable hook message") }
		if err := tx.QueryRow(ctx, `select payload from outbox where id = $1`, id).Scan(&after); err != nil { return err }
		if string(before) != string(after) { t.Errorf("unreadable message changed: %s -> %s", before, after) }
		return nil
	})
	if err != nil { t.Fatal(err) }
}

func unreadableChangesAreSkipped(t *testing.T) {
	t.Parallel()
	r := newStateRig(t)
	err := store.Transact(context.Background(), r.pool, func(ctx context.Context, tx pgx.Tx) error {
		issue := stateIssue()
		if err := r.records.PutIssue(ctx, tx, issue); err != nil { return err }
		for i := range 2 {
			row, err := record.NewOutboxRow(issue.Key, record.Notice{Kind: "design-changes-requested", Version: 3, Actor: "user:alice", Ref: "dispatch://" + issue.Key + "/spec", Reason: "change it"}, time.Now())
			if err != nil { return err }
			id, err := r.records.EnqueueID(ctx, tx, row)
			if err != nil { return err }
			if i == 1 {
				if _, err := tx.Exec(ctx, `update outbox set payload = payload || '{"crit":["future"]}'::jsonb where id = $1`, id); err != nil { return err }
			}
		}
		stopped := errors.New("stop after inspecting the forget input")
		_, err := r.records.ClearTreeGeneration(ctx, tx, issue.Tree, issue.Generation, func(_ context.Context, _ pgx.Tx, _ string, _ record.KeptDecisions, changes []record.QueuedChanges) error {
			if len(changes) != 1 { t.Errorf("changes = %+v, want only the readable request", changes) }
			return stopped
		})
		if !errors.Is(err, stopped) { t.Errorf("clear returned %v, want inspection sentinel", err) }
		return nil
	})
	if err != nil { t.Fatal(err) }
}

func unreadablePauseClaimIsOpaque(t *testing.T) {
	t.Parallel()
	r := newStateRig(t)
	ctx := context.Background()
	now := time.Now()
	st, err := store.Open(ctx, r.pool.Config().ConnString())
	if err != nil { t.Fatal(err) }
	defer st.Close()
	var id int64
	r.seed(t, func(ctx context.Context, tx pgx.Tx, records *record.Postgres) error {
		row, err := record.NewOutboxRow("LEGION-208", record.CapPrompt{Role: claim.RoleReviewer, Claim: "legion-legion-legion-208-reviewer", Body: "review"}, now)
		if err != nil { return err }
		id, err = records.EnqueueID(ctx, tx, row)
		if err != nil { return err }
		_, err = tx.Exec(ctx, `update outbox set payload = payload || '{"crit":["future"]}'::jsonb where id = $1`, id)
		return err
	})
	_, _, err = st.Pause(ctx, store.PauseRequest{Project: "LEGION", By: store.PauseActor{Kind: store.PauseByOperator}, Reason: "test pause", At: now,
		StopRow: func(store.Pause, store.PauseStopClaim) (store.PauseRow, error) { return store.PauseRow{}, errors.New("no claims expected") }})
	if err != nil { t.Fatal(err) }
	err = store.Transact(ctx, r.pool, func(ctx context.Context, tx pgx.Tx) error {
		held, err := r.records.PauseHeldRows(ctx, tx, "LEGION", now.Add(time.Second))
		if err != nil { return err }
		for _, row := range held {
			if row.ID == id {
				if row.Claim != "" { t.Errorf("unreadable held row claim = %s, want empty", row.Claim) }
				return nil
			}
		}
		t.Error("pause did not enumerate the unreadable held row")
		return nil
	})
	if err != nil { t.Fatal(err) }
}

func unreadableIntakeNoticeOpensNewNotice(t *testing.T) {
	t.Parallel()
	r := newStateRig(t)
	ctx := context.Background()
	now := time.Now().UTC()
	st, err := store.Open(ctx, r.pool.Config().ConnString())
	if err != nil { t.Fatal(err) }
	defer st.Close()
	project, err := claim.ProjectToken("LEGION")
	if err != nil { t.Fatal(err) }
	generation, err := st.MintController(ctx, project, []byte("capability"))
	if err != nil { t.Fatal(err) }
	registered, err := st.RegisterController(ctx, project, generation, "ses-controller", []byte("secret"), now, 0)
	if err != nil || !registered { t.Fatalf("register controller = %t, %v", registered, err) }
	err = store.Transact(ctx, r.pool, func(ctx context.Context, tx pgx.Tx) error {
		message := record.IntakeMessage{Project: "LEGION", Consumer: "legion-go-LEGION-dispatch", Subject: "notifications.dispatch.issue.LEGION-208.issue.updated", StreamSeq: 1, StoredAt: now, Payload: []byte("{}")}
		first, written, err := r.records.RecordUndecodable(ctx, tx, message, 1, "bad event", now)
		if err != nil { return err }
		if !written || first.NoticeID == 0 { t.Fatalf("first give-up = %+v, written %t", first, written) }
		if _, err := tx.Exec(ctx, `update outbox set payload = payload || '{"crit":["future"]}'::jsonb where id = $1`, first.NoticeID); err != nil { return err }
		var before, after []byte
		if err := tx.QueryRow(ctx, `select payload from outbox where id = $1`, first.NoticeID).Scan(&before); err != nil { return err }
		message.StreamSeq++
		second, written, err := r.records.RecordUndecodable(ctx, tx, message, 1, "bad event", now)
		if err != nil { return err }
		if !written || second.NoticeID == 0 || second.NoticeID == first.NoticeID { t.Errorf("second give-up = %+v, written %t; want a new notice", second, written) }
		if err := tx.QueryRow(ctx, `select payload from outbox where id = $1`, first.NoticeID).Scan(&after); err != nil { return err }
		if string(before) != string(after) { t.Errorf("unreadable notice changed: %s -> %s", before, after) }
		return nil
	})
	if err != nil { t.Fatal(err) }
}
