package blockers

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/testpg"
)

const testProject = "LEGION"

func TestMirrorWritesTheRowOfADispatchIssueFact(t *testing.T) {
	pool := migratedPool(t)
	records := record.NewStore()
	mirror := NewMirror(records, testProject)
	fact := intake.DispatchIssue{
		Key: "LEGION-900", Seq: 4, Status: "todo", Title: "a blocked child", Rank: "U",
		Blockers: []string{"LEGION-901", "LEGION-902"}, Labels: []string{"design"},
	}
	inTx(t, pool, func(tx pgx.Tx) {
		result, err := mirror.Apply(context.Background(), tx, fact)
		if err != nil {
			t.Fatalf("apply the issue fact: %v", err)
		}
		if result.Refusal != nil {
			t.Fatalf("the mirror refused %#v; it decides nothing", result.Refusal)
		}
	})
	want := []record.DispatchIssueRow{{
		Key: "LEGION-900", Project: testProject, Status: "todo",
		Blockers: []string{"LEGION-901", "LEGION-902"}, Seq: 4, Labels: []string{"design"}, Rank: "U",
	}}
	if got := mirrored(t, pool, records); !reflect.DeepEqual(got, want) {
		t.Fatalf("the mirror holds %#v, want %#v", got, want)
	}
}

func TestOnlyAReadingOfDispatchWritesTheCopy(t *testing.T) {
	pool := migratedPool(t)
	mirror := NewMirror(record.NewStore(), testProject)
	type row struct {
		name         string
		fact         intake.Fact
		rows, claims []string
	}
	rows := []row{
		{fact: intake.DispatchIssue{Key: "LEGION-900", Seq: 4, Status: "todo"}, rows: []string{"LEGION-900"}},
		{name: "ControllerTick with observations", fact: intake.ControllerTick{Observed: []intake.IssueStatus{
			{Key: "LEGION-901", Project: testProject, Status: "done", Seq: 6}}}, rows: []string{"LEGION-901"}},
		{name: "ControllerTick with no observation", fact: intake.ControllerTick{}},
		{fact: intake.ChildAdoption{Tree: "LEGION-800", Children: []intake.AdoptedChild{
			{Issue: "LEGION-902", Parent: "LEGION-800", Status: "todo", Seq: 7}}}, rows: []string{"LEGION-902"}},
		{fact: intake.DispatchClaim{Key: "LEGION-903", Seq: 3, ClaimedBy: "user:alice"}, claims: []string{"LEGION-903"}},
		{fact: intake.DispatchCheckState{Key: "LEGION-904", Mark: record.EventMark{Seq: 8}, Repo: "acme/widgets",
			Head: "1111111111111111111111111111111111111111", Checks: []string{"k1"}, Check: "k1", State: "yes"}},
		{name: "TreeLeave with a parent Dispatch sent", fact: intake.TreeLeave{Issue: intake.DispatchIssue{Key: "LEGION-905", Seq: 4, Status: "in_progress",
			Parent: "LEGION-800", ParentKnown: true, Blockers: []string{"LEGION-900"}}}, rows: []string{"LEGION-905"}},
		{name: "TreeLeave with a null parent on an event that did not move it", fact: intake.TreeLeave{Issue: intake.DispatchIssue{Key: "LEGION-906", Seq: 4,
			Status: "in_progress"}}},
	}
	for _, fact := range []intake.Fact{
		intake.Handover{}, intake.DispatchArtifact{}, intake.GateAboveDispatch{},
		intake.DispatchAskOpened{}, intake.DispatchAskRestored{}, intake.DispatchAskClosed{}, intake.DispatchAskReply{},
		intake.DispatchApprovalMoved{}, intake.DispatchReport{}, intake.DispatchConsumerPosition{}, intake.ProjectResumed{}, intake.SignalDeadline{},
		intake.ProjectUpdated{Project: testProject, Seq: 4},
		intake.ForeignIssue{Key: "OTHER-1", Seq: 4, Status: "todo", Blockers: []string{"LEGION-900"}},
		intake.RankDecisionRead{}, intake.RankExpired{},
		intake.P0BoundChanged{},
		intake.HandoffComplete{}, intake.DefectReport{}, intake.DefectWithdrawal{}, intake.BackwardMove{}, intake.RestartPhase{}, intake.SignOff{},
		intake.GateRegistered{}, intake.PlanGiven{}, intake.TaskStopped{}, intake.CloseRoot{}, intake.ClaimFailed{}, intake.ChildArchitectStopped{},
		intake.SessionLost{}, intake.SessionStoreFault{}, intake.ClaimWriteRefused{},
		intake.MemoryGuardKill{}, intake.ControllerMemoryGuardKill{}, intake.VolumeNearFull{}, intake.ClaimLaunched{}, intake.ClaimReady{}, intake.TaskConfirmed{},
		intake.OlderPluginTask{},
		intake.GateRequestFound{},
		intake.CatchUpApplied{}, intake.LingerExpired{}, intake.LingerDeadline{}, intake.OwedPass{}, intake.DaemonBooted{}, intake.KeptNotice{},
		intake.OwnersAcceptanceRepair{}, intake.CheckReport{}, intake.CheckWakeDue{}, intake.CheckLookEnded{},
		intake.CheckBound{}, intake.RetroReport{}, intake.ListenerWake{},
		intake.PendingBasisRead{}, intake.BasisChangesRead{},
		intake.ReparentRead{}, intake.WaitDeclared{}, intake.WaitNews{}, intake.WaitDue{},
		intake.GoalCheckDue{},
	} {
		rows = append(rows, row{fact: fact})
	}
	for _, tc := range rows {
		kind := reflect.TypeOf(tc.fact).Name()
		name := tc.name
		if name == "" {
			name = kind
		}
		t.Run(name, func(t *testing.T) {
			ctx := context.Background()
			tx, err := pool.Begin(ctx)
			if err != nil {
				t.Fatalf("begin transaction: %v", err)
			}
			defer func() {
				if err := tx.Rollback(ctx); err != nil {
					t.Errorf("roll back transaction: %v", err)
				}
			}()
			result, err := mirror.Apply(ctx, tx, tc.fact)
			if err != nil {
				t.Fatalf("apply %#v: %v", tc.fact, err)
			}
			if result.Refusal != nil {
				t.Fatalf("the mirror refused %#v; it decides nothing", result.Refusal)
			}
			if got := keysOf(t, tx, `select key from dispatch_issues order by key`); !slices.Equal(got, tc.rows) {
				t.Errorf("the copy holds rows of %v after %#v, want %v", got, tc.fact, tc.rows)
			}
			if got := keysOf(t, tx, `select key from dispatch_claims order by key`); !slices.Equal(got, tc.claims) {
				t.Errorf("the copy holds claims of %v after %#v, want %v", got, tc.fact, tc.claims)
			}
		})
	}
}

func TestAReadingLeavesTheValuesItDoesNotCarry(t *testing.T) {
	pool := migratedPool(t)
	records := record.NewStore()
	mirror := NewMirror(records, testProject)
	parent, blockedBy, labels := "LEGION-810", []string{"LEGION-902", "LEGION-903"}, []string{"legion", "urgent"}
	a := copyRow{Status: "backlog", StatusSeq: 10, Parent: "LEGION-800", ParentSeq: 10, Blockers: []string{"LEGION-901"}, BlockersSeq: 10,
		Labels: []string{"design"}, LabelsSeq: 10, Rank: "a0", RankSeq: 10, Seq: 10}
	b := copyRow{Status: "todo", StatusSeq: 20, Parent: parent, ParentSeq: 20, Blockers: blockedBy, BlockersSeq: 20,
		Labels: labels, LabelsSeq: 20, Rank: "UUU", RankSeq: 20, Seq: 20, AppliedSeq: 20}
	read := b
	read.AppliedSeq = 0
	released := read
	released.Labels, released.LabelsSeq, released.Rank, released.RankSeq = a.Labels, a.LabelsSeq, a.Rank, a.RankSeq
	leaving := a
	leaving.Parent, leaving.ParentSeq, leaving.Seq = parent, 20, 20
	apply := func(fact intake.Fact) func(pgx.Tx) error {
		return func(tx pgx.Tx) error {
			result, err := mirror.Apply(context.Background(), tx, fact)
			if err == nil && result.Refusal != nil {
				err = fmt.Errorf("the mirror refused %#v; it decides nothing", result.Refusal)
			}
			return err
		}
	}
	for _, tc := range []struct {
		name, key string
		read      func(pgx.Tx) error
		want      copyRow
	}{
		{name: "an issue event", key: testProject + "-3", read: apply(capturedIssueEvent(t, 20, parent, blockedBy, labels)), want: b},
		{name: "an Observed fact", key: "LEGION-911", read: apply(intake.ObservedIssue(dispatch.Issue{Key: "LEGION-911", Project: testProject,
			Status: "todo", Parent: &parent, Rank: "UUU", Labels: labels, BlockedBy: blockedBy, LastSeq: 20})), want: b},
		{name: "the turn's re-read", key: "LEGION-912", read: apply(intake.ControllerTick{Observed: []intake.IssueStatus{{Key: "LEGION-912",
			Project: testProject, Status: "todo", Blockers: blockedBy, Seq: 20, Parent: parent, Labels: labels, Rank: "UUU"}}}), want: read},
		{name: "a listing", key: "LEGION-913", read: func(tx pgx.Tx) error {
			return Reconcile(context.Background(), tx, records, testProject, []dispatch.IssueSummary{{Key: "LEGION-913", Status: "todo",
				Parent: &parent, Rank: "UUU", Labels: labels, LastSeq: 20, BlockedBy: blockedBy}})
		}, want: read},
		{name: "the release's read", key: "LEGION-914", read: apply(intake.ChildAdoption{Tree: parent, Children: []intake.AdoptedChild{
			{Issue: "LEGION-914", Parent: parent, Status: "todo", BlockedBy: blockedBy, Seq: 20}}}), want: released},
		{name: "a tree leave", key: "LEGION-915", read: apply(intake.TreeLeave{Issue: intake.DispatchIssue{Key: "LEGION-915", Seq: 20, Status: "todo",
			Parent: parent, ParentKnown: true, Blockers: blockedBy, Labels: labels, Rank: "UUU"}}), want: leaving},
	} {
		t.Run(tc.name, func(t *testing.T) {
			inTx(t, pool, func(tx pgx.Tx) {
				if err := records.PutDispatchIssue(context.Background(), tx, record.DispatchReading{Key: tc.key, Project: testProject, Seq: 10,
					Status: record.Carry(a.Status), Parent: record.Carry(a.Parent), Blockers: record.Carry(a.Blockers),
					Labels: record.Carry(a.Labels), Rank: record.Carry(a.Rank)}); err != nil {
					t.Fatalf("write the reading at 10: %v", err)
				}
				if err := tc.read(tx); err != nil {
					t.Fatalf("apply %s at 20: %v", tc.name, err)
				}
			})
			if got := copiedRow(t, pool, tc.key); !reflect.DeepEqual(got, tc.want) {
				t.Fatalf("after %s the row of %s = %+v, want %+v", tc.name, tc.key, got, tc.want)
			}
		})
	}
}

func TestOnlyTheTurnsReReadTakesOtherBlockersAtTheSequenceTheCopyHolds(t *testing.T) {
	pool := migratedPool(t)
	records := record.NewStore()
	mirror := NewMirror(records, testProject)
	const hidden = "OTHER-1"
	ctx := context.Background()
	apply := func(tx pgx.Tx, fact intake.Fact) error {
		_, err := mirror.Apply(ctx, tx, fact)
		return err
	}
	turn := func(tx pgx.Tx, key string, blockedBy ...string) error {
		return apply(tx, intake.ControllerTick{Observed: []intake.IssueStatus{{Key: key, Project: testProject, Status: "todo", Seq: 4, Blockers: blockedBy}}})
	}
	for _, tc := range []struct {
		name, key string
		read      func(tx pgx.Tx, key string) error
		want      []string
	}{
		{name: "an issue event", key: "LEGION-920", read: func(tx pgx.Tx, key string) error {
			return apply(tx, intake.DispatchIssue{Key: key, Seq: 4, Status: "todo", Blockers: []string{hidden}})
		}},
		{name: "a listing", key: "LEGION-921", read: func(tx pgx.Tx, key string) error {
			return Reconcile(ctx, tx, records, testProject, []dispatch.IssueSummary{{Key: key, Status: "todo", LastSeq: 4, BlockedBy: []string{hidden}}})
		}},
		{name: "the turn's re-read", key: "LEGION-922", read: func(tx pgx.Tx, key string) error {
			return turn(tx, key, hidden)
		}, want: []string{hidden}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			inTx(t, pool, func(tx pgx.Tx) {
				if err := turn(tx, tc.key, hidden); err != nil {
					t.Fatalf("read %s while Dispatch shows %s: %v", tc.key, hidden, err)
				}
				if err := records.ForgetDispatchIssue(ctx, tx, testProject, hidden); err != nil {
					t.Fatalf("forget %s: %v", hidden, err)
				}
				if err := turn(tx, tc.key); err != nil {
					t.Fatalf("read %s while Dispatch hides %s: %v", tc.key, hidden, err)
				}
				if err := tc.read(tx, tc.key); err != nil {
					t.Fatalf("apply %s that names %s: %v", tc.name, hidden, err)
				}
			})
			if row := copiedRow(t, pool, tc.key); !slices.Equal(row.Blockers, tc.want) || row.BlockersSeq != 4 {
				t.Fatalf("after %s the copy holds %s waiting on %q at %d, want %q at 4", tc.name, tc.key, row.Blockers, row.BlockersSeq, tc.want)
			}
		})
	}
}

func TestAnOlderReReadOfTheTurnKeepsTheBlockersOfALaterReading(t *testing.T) {
	pool := migratedPool(t)
	records := record.NewStore()
	mirror := NewMirror(records, testProject)
	const waiting, hidden, added = "LEGION-923", "OTHER-1", "LEGION-924"
	ctx := context.Background()
	inTx(t, pool, func(tx pgx.Tx) {
		if err := records.PutDispatchIssue(ctx, tx, record.DispatchReading{Key: waiting, Project: testProject, Seq: 5,
			Status: record.Carry("todo"), Parent: record.Carry(""), Blockers: record.Carry([]string{hidden, added})}); err != nil {
			t.Fatalf("write the reading at 5 that adds %s: %v", added, err)
		}
		if err := records.ForgetDispatchIssue(ctx, tx, testProject, hidden); err != nil {
			t.Fatalf("forget %s: %v", hidden, err)
		}
		if _, err := mirror.Apply(ctx, tx, intake.ControllerTick{Observed: []intake.IssueStatus{
			{Key: waiting, Project: testProject, Status: "todo", Seq: 4, Blockers: []string{hidden}}}}); err != nil {
			t.Fatalf("apply the turn that read %s at 4: %v", waiting, err)
		}
	})
	if row := copiedRow(t, pool, waiting); !slices.Equal(row.Blockers, []string{added}) {
		t.Fatalf("after the turn's older re-read the copy holds %s waiting on %q, want %s alone", waiting, row.Blockers, added)
	}
}

func TestMirrorWritesEveryRowAControllerTickObserved(t *testing.T) {
	pool := migratedPool(t)
	records := record.NewStore()
	mirror := NewMirror(records, testProject)
	inTx(t, pool, func(tx pgx.Tx) {
		if err := records.PutDispatchIssue(context.Background(), tx, record.DispatchReading{Key: "LEGION-900", Project: testProject, Seq: 9,
			Status: record.Carry("in_progress"), Parent: record.Carry(""), Blockers: record.Carry[[]string](nil)}); err != nil {
			t.Fatalf("seed a fresher event's row: %v", err)
		}
		result, err := mirror.Apply(context.Background(), tx, intake.ControllerTick{Observed: []intake.IssueStatus{
			{Key: "LEGION-900", Project: testProject, Status: "todo", Seq: 4},
			{Key: "LEGION-901", Project: testProject, Status: "done", Blockers: []string{"LEGION-902"}, Seq: 6},
		}})
		if err != nil {
			t.Fatalf("apply the controller tick: %v", err)
		}
		if result.Refusal != nil {
			t.Fatalf("the mirror refused %#v; it decides nothing", result.Refusal)
		}
	})
	want := []record.DispatchIssueRow{
		{Key: "LEGION-900", Project: testProject, Status: "in_progress", Blockers: []string{}, Seq: 9, Labels: []string{}},
		{Key: "LEGION-901", Project: testProject, Status: "done", Blockers: []string{"LEGION-902"}, Seq: 6, Labels: []string{}},
	}
	if got := mirrored(t, pool, records); !reflect.DeepEqual(got, want) {
		t.Fatalf("the mirror holds %#v, want %#v", got, want)
	}
}

func TestMirrorWritesTheParentAnAdoptionRead(t *testing.T) {
	pool := migratedPool(t)
	records := record.NewStore()
	mirror := NewMirror(records, testProject)
	inTx(t, pool, func(tx pgx.Tx) {
		if err := records.PutDispatchIssue(context.Background(), tx, record.DispatchReading{Key: "LEGION-900", Project: testProject, Seq: 4,
			Status: record.Carry("todo"), Parent: record.Carry("LEGION-800"), Blockers: record.Carry[[]string](nil)}); err != nil {
			t.Fatalf("seed the child's row: %v", err)
		}
		result, err := mirror.Apply(context.Background(), tx, intake.ChildAdoption{Tree: "LEGION-800",
			Children: []intake.AdoptedChild{{Issue: "LEGION-900", Parent: "LEGION-800", Status: "todo",
				BlockedBy: []string{"LEGION-901"}, Seq: 7}}})
		if err != nil {
			t.Fatalf("apply the adoption: %v", err)
		}
		if result.Refusal != nil {
			t.Fatalf("the mirror refused %#v; it decides nothing", result.Refusal)
		}
	})
	want := []record.DispatchIssueRow{{Key: "LEGION-900", Project: testProject, Status: "todo",
		Blockers: []string{"LEGION-901"}, Seq: 7, Parent: "LEGION-800", Labels: []string{}}}
	if got := mirrored(t, pool, records); !reflect.DeepEqual(got, want) {
		t.Fatalf("the mirror holds %#v, want %#v", got, want)
	}
}

func TestReconcileMirrorsEverySummaryUnderTheFence(t *testing.T) {
	pool := migratedPool(t)
	records := record.NewStore()
	inTx(t, pool, func(tx pgx.Tx) {
		if err := records.PutDispatchIssue(context.Background(), tx, record.DispatchReading{Key: "LEGION-900", Project: testProject, Seq: 9,
			Status: record.Carry("in_progress"), Parent: record.Carry(""), Blockers: record.Carry[[]string](nil)}); err != nil {
			t.Fatalf("seed a fresher event's row: %v", err)
		}
		if err := records.PutDispatchIssue(context.Background(), tx, record.DispatchReading{Key: "LEGION-903", Project: testProject, Seq: 8,
			Status: record.Carry("done"), Parent: record.Carry(""), Blockers: record.Carry[[]string](nil),
			Labels: record.Carry[[]string](nil), Rank: record.Carry("")}); err != nil {
			t.Fatalf("seed the issue whose claim was unread: %v", err)
		}
		if err := Reconcile(context.Background(), tx, records, testProject, []dispatch.IssueSummary{
			{Key: "LEGION-900", Status: "todo", LastSeq: 4},
			{Key: "LEGION-901", Status: "done", LastSeq: 6, BlockedBy: []string{"LEGION-902"}},
			{Key: "LEGION-903", Status: "todo", LastSeq: 4, ClaimedBy: "session-3"},
		}); err != nil {
			t.Fatalf("reconcile the listing: %v", err)
		}
	})
	want := []record.DispatchIssueRow{
		{Key: "LEGION-900", Project: testProject, Status: "in_progress", Blockers: []string{}, Seq: 9, ClaimSeq: 4, Labels: []string{}},
		{Key: "LEGION-901", Project: testProject, Status: "done", Blockers: []string{"LEGION-902"}, Seq: 6, ClaimSeq: 6, Labels: []string{}},
		{Key: "LEGION-903", Project: testProject, Status: "done", Blockers: []string{}, Seq: 8, ClaimedBy: "session-3", ClaimSeq: 4, Labels: []string{}},
	}
	if got := mirrored(t, pool, records); !reflect.DeepEqual(got, want) {
		t.Fatalf("the mirror holds %#v, want %#v", got, want)
	}
}

func mirrored(t *testing.T, pool *pgxpool.Pool, records record.Store) []record.DispatchIssueRow {
	t.Helper()
	var rows []record.DispatchIssueRow
	inTx(t, pool, func(tx pgx.Tx) {
		var err error
		if rows, err = records.DispatchIssues(context.Background(), tx, testProject); err != nil {
			t.Fatalf("list the mirror: %v", err)
		}
	})
	return rows
}

func keysOf(t *testing.T, tx pgx.Tx, query string) []string {
	t.Helper()
	rows, err := tx.Query(context.Background(), query)
	if err != nil {
		t.Fatalf("read %q: %v", query, err)
	}
	keys, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		t.Fatalf("read %q: %v", query, err)
	}
	return keys
}

type copyRow struct {
	Status      string
	StatusSeq   int64
	Parent      string
	ParentSeq   int64
	Blockers    []string
	BlockersSeq int64
	Labels      []string
	LabelsSeq   int64
	Rank        string
	RankSeq     int64
	Seq         int64
	AppliedSeq  int64
}

func copiedRow(t *testing.T, pool *pgxpool.Pool, key string) copyRow {
	t.Helper()
	var row copyRow
	if err := pool.QueryRow(context.Background(), `select status, status_seq, coalesce(parent, ''), parent_seq, blockers, blockers_seq,
		labels, labels_seq, rank, rank_seq, dispatch_seq, applied_seq from dispatch_issues where key = $1`, key).Scan(&row.Status, &row.StatusSeq,
		&row.Parent, &row.ParentSeq, &row.Blockers, &row.BlockersSeq, &row.Labels, &row.LabelsSeq, &row.Rank, &row.RankSeq, &row.Seq,
		&row.AppliedSeq); err != nil {
		t.Fatalf("read the row of %s: %v", key, err)
	}
	return row
}

func capturedIssueEvent(t *testing.T, seq int64, parent string, blockedBy, labels []string) intake.Fact {
	t.Helper()
	captured, err := os.ReadFile("../intake/testdata/dispatch/issue-updated.json")
	if err != nil {
		t.Fatalf("read the captured Dispatch issue.updated event: %v", err)
	}
	var envelope struct {
		Payload string `json:"payload"`
	}
	if err := json.Unmarshal(captured, &envelope); err != nil {
		t.Fatalf("decode the captured envelope: %v", err)
	}
	text := func(value any) string {
		t.Helper()
		encoded, err := json.Marshal(value)
		if err != nil {
			t.Fatalf("encode %#v: %v", value, err)
		}
		return string(encoded)
	}
	event := strings.ReplaceAll(envelope.Payload, "CAPTURE", testProject)
	for _, edit := range []struct{ from, to string }{
		{`"seq":2,`, fmt.Sprintf(`"seq":%d,`, seq)},
		{`"parent":null`, `"parent":` + text(parent)},
		{`"labels":[]`, `"blocked_by":` + text(blockedBy) + `,"labels":` + text(labels)},
	} {
		edited := strings.Replace(event, edit.from, edit.to, 1)
		if edited == event {
			t.Fatalf("the captured event has no %s to replace", edit.from)
		}
		event = edited
	}
	fact, _, err := intake.DecodeDispatchEvent(testProject, testProject+"-3", []byte(event))
	if err != nil || fact == nil {
		t.Fatalf("decode the captured event = %#v, %v; want an issue fact", fact, err)
	}
	return fact
}

func inTx(t *testing.T, pool *pgxpool.Pool, fn func(pgx.Tx)) {
	t.Helper()
	tx, err := pool.Begin(context.Background())
	if err != nil {
		t.Fatalf("begin transaction: %v", err)
	}
	defer func() {
		if err := tx.Rollback(context.Background()); err != nil && err != pgx.ErrTxClosed {
			t.Errorf("rollback transaction: %v", err)
		}
	}()
	fn(tx)
	if err := tx.Commit(context.Background()); err != nil {
		t.Fatalf("commit transaction: %v", err)
	}
}

func migratedPool(t *testing.T) *pgxpool.Pool {
	t.Helper()
	return testpg.ClonePool(t, "legion_blockers_test")
}
