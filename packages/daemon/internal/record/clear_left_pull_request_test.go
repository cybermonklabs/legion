package record_test

import (
	"context"
	"fmt"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/phase"
	. "github.com/sjawhar/legion/daemon/internal/record"
)

func TestAClearKeepsAPullRequestItsIssueLeftWhoseEndWasWrittenAlone(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	records := NewStore()
	st := migratedStore(t)
	at := time.Date(2026, 12, 18, 1, 0, 0, 0, time.UTC)
	caseNumber := 0
	for _, clear := range []struct {
		name  string
		clear func(tx pgx.Tx, issue Issue) error
	}{
		{"the issue's clear", func(tx pgx.Tx, issue Issue) error {
			_, err := records.ClearGeneration(ctx, tx, issue, forgetNothing)
			return err
		}},
		{"the tree's clear", func(tx pgx.Tx, issue Issue) error {
			_, err := records.ClearTreeGeneration(ctx, tx, issue.Tree, issue.Generation, forgetNothing)
			return err
		}},
		{"the clear of a next change", func(tx pgx.Tx, issue Issue) error {
			return records.ClearChangeGeneration(ctx, tx, issue.Key, issue.Generation)
		}},
	} {
		for _, planned := range []bool{true, false} {
			for _, marked := range []bool{true, false} {
				name := clear.name
				if planned {
					name += ", with plan rows"
				} else {
					name += ", with no plan rows"
				}
				if !marked {
					name = "control: " + name + ", the row unmarked"
				}
				caseNumber++
				issue := issueFixture(fmt.Sprintf("LEGION-%d", 208+caseNumber))
				left := PullRequest{Issue: issue.Key, Repo: "acme/gizmos", Number: 86 + caseNumber, Branch: "legion/" + issue.Key, Base: "main",
					HeadSHA: strings.Repeat("a", 40), HeadUpdatedAt: at, MergeSHA: strings.Repeat("b", 40), State: PullRequestMerged,
					MergedAt: at.Add(43 * time.Minute), Failing: []string{}}
				pull := fmt.Sprintf("acme/gizmos#%d", left.Number)
				t.Run(name, func(t *testing.T) {
					inTx(t, st, func(tx pgx.Tx) {
						if planned {
							putPlan(t, tx, PlanVersion{Issue: issue.Key, Generation: issue.Generation, Version: 1, ArtifactID: planAuthor,
								Source: PlanSourceOwner, GivenBy: planOwner, GivenAt: planGivenAt}, []PlanTask{
								{Issue: issue.Key, Generation: issue.Generation, Task: "a", PlanVersion: 1, BlockText: "Build the widget.", State: TaskRunning},
								{Issue: issue.Key, Generation: issue.Generation, Task: "b", PlanVersion: 1, BlockText: "Ship the widget.", Needs: []string{"a"},
									Merges: true, State: TaskWaiting},
							}, nil)
							seedAt(t, tx, issue, issue.Phase)
						} else {
							seedAt(t, tx, issue, phase.Admitted)
						}
						must(t, records.PutPullRequest(ctx, tx, left))
						if marked {
							must(t, records.MarkPullRequestEndedWhileLeft(ctx, tx, left.Repo, left.Number))
						}
					})
					inTx(t, st, func(tx pgx.Tx) { must(t, clear.clear(tx, issue)) })
					inTx(t, st, func(tx pgx.Tx) {
						got, err := records.Issue(ctx, tx, issue.Key)
						must(t, err)
						rows := rowsText(t, tx, `select repo || '#' || number || ' ' || state || ' ' || ended_while_left from pull_requests where issue = $1`, issue.Key)
						clocks := rowsText(t, tx, `select repo || '#' || number from cleared_pull_requests where issue = $1`, issue.Key)
						if marked {
							if want := []string{pull + " merged true"}; !reflect.DeepEqual(rows, want) {
								t.Fatalf("the pull requests of %s after %s = %v, want %v: the row its end was written on alone stays", issue.Key, name, rows, want)
							}
							if got.Merge.Merged() {
								t.Fatalf("the snapshot of %s after %s = %+v, want none: a merge written while its issue worked elsewhere is no merge of the issue", issue.Key, name, got.Merge)
							}
							if len(clocks) != 0 {
								t.Fatalf("the clocks of %s after %s = %v, want none: the clear deletes no row", issue.Key, name, clocks)
							}
							return
						}
						if len(rows) != 0 {
							t.Fatalf("the pull requests of %s after %s = %v, want none", issue.Key, name, rows)
						}
						if want := []string{pull}; !reflect.DeepEqual(clocks, want) {
							t.Fatalf("the clocks of %s after %s = %v, want %v", issue.Key, name, clocks, want)
						}
						want := Merge{}
						if !planned {
							want = Merge{Number: left.Number, Head: left.HeadSHA, SHA: left.MergeSHA, Base: left.Base, Repo: left.Repo, MergedAt: left.MergedAt}
						}
						if got.Merge != want {
							t.Fatalf("the snapshot of %s after %s = %+v, want %+v", issue.Key, name, got.Merge, want)
						}
					})
				})
			}
		}
	}
}
