package blockers

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"reflect"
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
		if err := Reconcile(context.Background(), tx, records, testProject, []dispatch.IssueSummary{
			{Key: "LEGION-900", Status: "todo", LastSeq: 4},
			{Key: "LEGION-901", Status: "done", LastSeq: 6, BlockedBy: []string{"LEGION-902"}},
		}); err != nil {
			t.Fatalf("reconcile the listing: %v", err)
		}
	})
	want := []record.DispatchIssueRow{
		{Key: "LEGION-900", Project: testProject, Status: "in_progress", Blockers: []string{}, Seq: 9, ClaimSeq: 4, Labels: []string{}},
		{Key: "LEGION-901", Project: testProject, Status: "done", Blockers: []string{"LEGION-902"}, Seq: 6, ClaimSeq: 6, Labels: []string{}},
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
