package blockers

import (
	"context"
	"slices"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/record/recordtest"
)

func TestJudgeLineOrdersTheLineByDispatchsCommittedOrder(t *testing.T) {
	pool := migratedPool(t)
	records := record.NewStore()
	ctx := context.Background()
	now := time.Date(2026, 12, 1, 14, 0, 0, 0, time.UTC)
	const first, second, other = "LEGION-1", "LEGION-2", "OTHER-1"
	issue := func(key, project, status string, at phase.Phase) record.Issue {
		return record.Issue{Key: key, Tree: key, Project: project, Title: key, Phase: at, Generation: 1, Status: status,
			HandedOver: true, Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets"}
	}
	inTx(t, pool, func(tx pgx.Tx) {
		for _, put := range []record.Issue{
			issue(first, testProject, "todo", phase.Admitted),
			issue(second, testProject, "todo", phase.Admitted),
			issue(other, "OTHER", "in_progress", phase.Implementing),
		} {
			if err := recordtest.WriteIssue(ctx, tx, records, put); err != nil {
				t.Fatalf("put %s: %v", put.Key, err)
			}
		}
		if err := records.PutSlot(ctx, tx, record.Slot{Issue: other, Index: 0, AdmittedAt: now.Add(-time.Hour)}); err != nil {
			t.Fatalf("put the slot of %s: %v", other, err)
		}
		for _, key := range []string{first, second} {
			if err := records.PutDispatchIssue(ctx, tx, record.DispatchReading{Key: key, Project: testProject, Seq: 1,
				Status: record.Carry("todo"), Unmet: record.Carry([]string{})}); err != nil {
				t.Fatalf("mirror %s: %v", key, err)
			}
		}
	})
	judge := func(label string) []string {
		t.Helper()
		var keys []string
		inTx(t, pool, func(tx pgx.Tx) {
			issues, err := records.LiveIssues(ctx, tx, testProject)
			if err != nil {
				t.Fatalf("list the issues of %s: %v", testProject, err)
			}
			slots, err := records.Slots(ctx, tx)
			if err != nil {
				t.Fatalf("list the slots: %v", err)
			}
			facts, err := record.ReadLineFacts(ctx, tx, records, testProject, issues, nil)
			if err != nil {
				t.Fatalf("read the line's facts: %v", err)
			}
			_, _, line, _, err := JudgeLine(ctx, tx, records, testProject, issues, record.OwnSlots(issues, slots), facts, nil, now)
			if err != nil {
				t.Fatalf("judge the line of %s: %v", testProject, err)
			}
			for i, entry := range line {
				if entry.PartPlace != i+1 {
					t.Errorf("%s: %s stands at place %d of its part, want %d", label, entry.Issue.Key, entry.PartPlace, i+1)
				}
				keys = append(keys, entry.Issue.Key)
			}
		})
		return keys
	}
	if got, want := judge("no order"), []string{first, second}; !slices.Equal(got, want) {
		t.Fatalf("the line with no committed order = %v, want %v by key", got, want)
	}
	inTx(t, pool, func(tx pgx.Tx) {
		if err := records.PutRankOrder(ctx, tx, testProject, 1, []string{second, first}); err != nil {
			t.Fatalf("put the committed order: %v", err)
		}
	})
	if got, want := judge("the committed order"), []string{second, first}; !slices.Equal(got, want) {
		t.Errorf("the line = %v, want %v in Dispatch's committed order", got, want)
	}
}

func TestWaitedOnNamesOnlyTheOpenChildrenOfStartedParents(t *testing.T) {
	t.Parallel()
	ctx, pool := t.Context(), migratedPool(t)
	now := time.Unix(100, 0).UTC()
	records := record.NewStore()
	const first, second, blocker, child, doneChild = "LEGION-1", "LEGION-2", "LEGION-3", "LEGION-4", "LEGION-5"
	var reads WaitReads
	inTx(t, pool, func(tx pgx.Tx) {
		check := func(err error) {
			t.Helper()
			if err != nil {
				t.Fatal(err)
			}
		}
		for i, key := range []string{second, first} {
			issue := record.Issue{Key: key, Tree: key, Project: testProject, Title: key, Generation: 1,
				Status: "in_progress", HandedOver: true, Repo: "acme/widgets", GitHubRepo: "acme/widgets", DefaultBranch: "main"}
			_, err := recordtest.SeedAt(ctx, tx, records, issue, phase.Implementing)
			check(err)
			check(records.PutSlot(ctx, tx, record.Slot{Issue: key, Index: i, AdmittedAt: now}))
			check(records.PutDispatchIssue(ctx, tx, record.DispatchReading{Key: key, Project: testProject,
				Seq: 1, Status: record.Carry(issue.Status), Unmet: record.Carry([]string{blocker})}))
		}
		for _, reading := range []record.DispatchReading{
			{Key: blocker, Project: testProject, Seq: 1, Status: record.Carry("in_progress"), Unmet: record.Carry([]string{})},
			{Key: child, Project: testProject, Seq: 1, Status: record.Carry("todo"), Parent: record.Carry(first), Unmet: record.Carry([]string{})},
			{Key: doneChild, Project: testProject, Seq: 1, Status: record.Carry(record.DoneStatus), Parent: record.Carry(second),
				Unmet: record.Carry([]string{})},
		} {
			check(records.PutDispatchIssue(ctx, tx, reading))
		}
		var err error
		reads, err = WaitedOn(ctx, tx, records, testProject, nil, now)
		check(err)
	})
	if want := []string{child}; !slices.Equal(reads.IssueKeys, want) {
		t.Errorf("the tick reads issues %v, want %v: the open child of a started parent, and no blocker Dispatch already judges", reads.IssueKeys, want)
	}
	if want := []string{first, second}; !slices.Equal(reads.ParentKeys, want) {
		t.Errorf("the tick reads the children of %v, want %v", reads.ParentKeys, want)
	}
}
