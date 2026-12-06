package record

import (
	"context"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/store"
)

// A copy of an issue read for one of its tasks (Issue.ViewTask) stands in the phase of that task,
// which is not the issue's, so the store refuses to write it: the workflow's putScope writes it, as
// the issue, in the phase each of its tasks derives. The refusal names the task and writes nothing,
// and the same issue read for no task is written.
//
// The fault it catches is a write of a copy read for a task that skips the derivation, which
// would leave the issue in one task's phase (its control: PutIssue without the refusal, which
// writes the copy's phase over the issue's).
func TestAWriteOfACopyReadForATaskIsRefused(t *testing.T) {
	st := migratedStore(t)
	ctx := context.Background()
	records := NewStore()
	issue := issueFixture("LEGION-208")
	inTx(t, st, func(tx pgx.Tx) { must(t, records.PutIssue(ctx, tx, issue)) })

	view := issue
	view.ViewTask, view.Phase = "a", phase.Reviewing
	err := store.Transact(ctx, st.Pool(), func(ctx context.Context, tx pgx.Tx) error { return records.PutIssue(ctx, tx, view) })
	if err == nil || !strings.Contains(err.Error(), issue.Key) || !strings.Contains(err.Error(), "task a") {
		t.Fatalf("the write of %s read for task a = %v, want it refused, naming the issue and task a", issue.Key, err)
	}
	inTx(t, st, func(tx pgx.Tx) {
		got, err := records.Issue(ctx, tx, issue.Key)
		must(t, err)
		if got == nil || got.Phase != phase.Implementing {
			t.Fatalf("%s after the refused write = %+v, want it in implementing as it was written", issue.Key, got)
		}
	})

	issue.Phase = phase.Testing
	inTx(t, st, func(tx pgx.Tx) { must(t, records.PutIssue(ctx, tx, issue)) })
	inTx(t, st, func(tx pgx.Tx) {
		got, err := records.Issue(ctx, tx, issue.Key)
		must(t, err)
		if got == nil || got.Phase != phase.Testing {
			t.Fatalf("%s written read for no task = %+v, want it in testing", issue.Key, got)
		}
	})
}

// Both public issue writers reject a task view and every generation that cannot fit a bigint
// before touching the transaction. A nil transaction makes a missing guard fail at its first use.
func TestBothIssueWritersRefuseTaskViewsAndGenerationOverflow(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	records := NewStore()
	writers := map[string]func(Issue) (string, error){
		"PutIssue": func(issue Issue) (string, error) {
			return "", records.PutIssue(ctx, nil, issue)
		},
		"PutIssueNotingGatewayClass": func(issue Issue) (string, error) {
			return records.PutIssueNotingGatewayClass(ctx, nil, issue)
		},
	}
	for writer, write := range writers {
		t.Run(writer, func(t *testing.T) {
			for name, tc := range map[string]struct {
				edit func(*Issue)
				want string
			}{
				"task view":       {func(issue *Issue) { issue.ViewTask = "a" }, "task a"},
				"generation":      {func(issue *Issue) { issue.Generation = 1 << 63 }, "generation"},
				"next change":     {func(issue *Issue) { issue.NextChange = 1 << 63 }, "next change"},
				"tree generation": {func(issue *Issue) { issue.TreeGeneration = 1 << 63 }, "tree generation"},
			} {
				t.Run(name, func(t *testing.T) {
					issue := issueFixture("LEGION-208")
					tc.edit(&issue)
					key, err := write(issue)
					if key != "" || err == nil || !strings.Contains(err.Error(), issue.Key) || !strings.Contains(err.Error(), tc.want) {
						t.Fatalf("%s with %s = (%q, %v), want no queued key and an error naming %s and %q", writer, name, key, err, issue.Key, tc.want)
					}
				})
			}
		})
	}
}
