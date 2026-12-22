package record_test

import (
	"context"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/phase"
	. "github.com/sjawhar/legion/daemon/internal/record"
)

// A clear of a generation keeps a pull request its issue left on another repository whose merge
// was written on the row alone (ended_while_left), whether or not the generation it leaves has
// plan rows: the row stands merged and marked, the issue's merge snapshot stays empty, and no clock
// is kept for it, so a return or a link reopens the row and applies its end in full. LEGION-208
// works on acme/widgets and holds a merged row acme/gizmos#86 on its branch there. Control: the
// same row without the mark is deleted with its clock kept, and of a generation with no plan rows
// its merge is saved as the issue's, as before.
func TestAClearKeepsAPullRequestItsIssueLeftWhoseEndWasWrittenAlone(t *testing.T) {
	ctx := context.Background()
	records := NewStore()
	at := time.Date(2026, 12, 18, 1, 0, 0, 0, time.UTC)
	left := PullRequest{Issue: planIssue, Repo: "acme/gizmos", Number: 86, Branch: "legion/LEGION-208", Base: "main",
		HeadSHA: strings.Repeat("a", 40), HeadUpdatedAt: at, MergeSHA: strings.Repeat("b", 40), State: PullRequestMerged,
		MergedAt: at.Add(43 * time.Minute), Failing: []string{}}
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
				t.Run(name, func(t *testing.T) {
					st := migratedStore(t)
					issue := issueFixture(planIssue)
					inTx(t, st, func(tx pgx.Tx) {
						if planned {
							putPlan(t, tx, PlanVersion{Issue: planIssue, Generation: issue.Generation, Version: 1, ArtifactID: planAuthor,
								Source: PlanSourceOwner, GivenBy: planOwner, GivenAt: planGivenAt}, []PlanTask{
								{Issue: planIssue, Generation: issue.Generation, Task: "a", PlanVersion: 1, BlockText: "Build the widget.", State: TaskRunning},
								{Issue: planIssue, Generation: issue.Generation, Task: "b", PlanVersion: 1, BlockText: "Ship the widget.", Needs: []string{"a"},
									Merges: true, State: TaskWaiting},
							}, nil)
							seedAt(t, tx, issue, issue.Phase)
						} else {
							seedAt(t, tx, issue, phase.Admitted)
						}
						must(t, records.PutPullRequest(ctx, tx, left, PullRequestWritePut))
						if marked {
							must(t, records.MarkPullRequestEndedWhileLeft(ctx, tx, left.Repo, left.Number))
						}
					})
					inTx(t, st, func(tx pgx.Tx) { must(t, clear.clear(tx, issue)) })
					inTx(t, st, func(tx pgx.Tx) {
						got, err := records.Issue(ctx, tx, planIssue)
						must(t, err)
						rows := rowsText(t, tx, `select repo || '#' || number || ' ' || state || ' ' || ended_while_left from pull_requests where issue = $1`, planIssue)
						clocks := rowsText(t, tx, `select repo || '#' || number from cleared_pull_requests where issue = $1`, planIssue)
						if marked {
							if want := []string{"acme/gizmos#86 merged true"}; !reflect.DeepEqual(rows, want) {
								t.Fatalf("the pull requests of %s after %s = %v, want %v: the row its end was written on alone stays", planIssue, name, rows, want)
							}
							if got.Merge.Merged() {
								t.Fatalf("the snapshot of %s after %s = %+v, want none: a merge written while its issue worked elsewhere is no merge of the issue", planIssue, name, got.Merge)
							}
							if len(clocks) != 0 {
								t.Fatalf("the clocks of %s after %s = %v, want none: the clear deletes no row", planIssue, name, clocks)
							}
							return
						}
						if len(rows) != 0 {
							t.Fatalf("the pull requests of %s after %s = %v, want none", planIssue, name, rows)
						}
						if want := []string{"acme/gizmos#86"}; !reflect.DeepEqual(clocks, want) {
							t.Fatalf("the clocks of %s after %s = %v, want %v", planIssue, name, clocks, want)
						}
						want := Merge{}
						if !planned {
							want = Merge{Number: 86, Head: left.HeadSHA, SHA: left.MergeSHA, Base: "main", Repo: "acme/gizmos", MergedAt: left.MergedAt}
						}
						if got.Merge != want {
							t.Fatalf("the snapshot of %s after %s = %+v, want %+v", planIssue, name, got.Merge, want)
						}
					})
				})
			}
		}
	}
}
