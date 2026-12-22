package daemon

import (
	"context"
	"errors"
	"log/slog"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/githubrest"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/wait"
)

// The branch read keeps, on its last attempt, an open pull request whose head GitHub could not
// compare with the recorded one (intake.HeadComparisonError): its fact lists it open with no
// commits, an unread move the workflow core counts as new work, as intake applies such a move,
// and reads nothing unread for it (the final review of #11469 at 08819779, S2). Left out, the
// close would be decided as the close of the last open pull request while GitHub lists one open.
// Controls: an earlier attempt reads GitHub again and applies nothing; another failure of the
// commits' read on the last attempt stays a failure the fact reads as unread.
func TestTheLastBranchReadKeepsAnOpenPullRequestWhoseHeadItCouldNotCompare(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	pool := isolatedOutboxPool(t)
	records := record.NewStore()
	if err := store.Transact(ctx, pool, func(ctx context.Context, tx pgx.Tx) error {
		_, err := seedIssueAt(ctx, tx, records, record.Issue{Key: "CAPTURE-1", Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets",
			Tree: "CAPTURE-1", Project: "CAPTURE", Title: "root", Phase: phase.Merging, Generation: 1, Status: "in_progress", Rank: "U"}, phase.Merging)
		return err
	}); err != nil {
		t.Fatalf("seed CAPTURE-1 at its merge: %v", err)
	}
	var listed githubrest.PullRequest
	listed.Number, listed.State, listed.Base.Ref, listed.Head.Ref, listed.Head.SHA = 87, "open", "main", "legion/CAPTURE-1", "moved-head"
	payload := record.PullRequestBranchRead{Generation: 1, Repo: "acme/widgets", Number: 86, Branches: []string{"legion/CAPTURE-1"}}
	for i, c := range []struct {
		name     string
		attempts int
		err      error
		// kept is whether the fact lists #87 open, and unread what its Unread must name ("" for
		// nothing unread); applied false where the attempt reads again and applies no fact.
		applied bool
		kept    bool
		unread  string
	}{
		{name: "the last attempt keeps the pull request as an unread move", attempts: mergeStateLadderReads - 1,
			err: &intake.HeadComparisonError{Err: errors.New("GitHub answered 502")}, applied: true, kept: true},
		{name: "control: an earlier attempt reads again", attempts: 0,
			err: &intake.HeadComparisonError{Err: errors.New("GitHub answered 502")}},
		{name: "control: another failure of the last attempt stays unread", attempts: mergeStateLadderReads - 1,
			err: errors.New("read the recorded head: connection refused"), applied: true, unread: "the commits of #87"},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			facts := &outboxFactHandler{}
			logs := &syncBuffer{}
			o := &outbox{pool: pool, records: records, handlers: []intake.Handler{facts}, log: slog.New(slog.NewJSONHandler(logs, nil)), now: time.Now,
				openPullRequestsOn: func(context.Context, string, string) ([]githubrest.PullRequest, error) {
					return []githubrest.PullRequest{listed}, nil
				},
				heardSpelling:  func(repo string) string { return repo },
				mergeStateWait: func() time.Duration { return time.Minute },
				recordedHeadCommits: func(context.Context, string, int, string) (*intake.HeadCommits, error) {
					return nil, c.err
				},
				streamAt: func(context.Context) (intake.StreamPoint, error) { return intake.StreamPoint{}, nil },
			}
			row := record.OutboxRow{ID: int64(100 + i), Issue: "CAPTURE-1", Kind: record.OutboxKindPullRequestBranchRead, Attempts: c.attempts}
			err := o.pullRequestBranchRead(ctx, row, payload)
			applied := facts.facts()
			if !c.applied {
				if _, waits := wait.UntilAt(err); !waits || len(applied) != 0 {
					t.Fatalf("attempt %d answered %v and applied %+v; want a wait to read GitHub again and no fact", c.attempts+1, err, applied)
				}
				return
			}
			if err != nil || len(applied) != 1 {
				t.Fatalf("attempt %d answered %v and applied %+v; want its one fact applied", c.attempts+1, err, applied)
			}
			fact, ok := applied[0].(intake.PullRequestBranchReadDone)
			if !ok {
				t.Fatalf("the read applied %T, want an intake.PullRequestBranchReadDone", applied[0])
			}
			kept := len(fact.Open) == 1 && fact.Open[0].Number == 87 && fact.Open[0].HeadSHA == "moved-head" && fact.Open[0].Commits == nil
			if kept != c.kept || len(fact.Open) > 1 || c.unread == "" && fact.Unread != "" || c.unread != "" && !strings.Contains(fact.Unread, c.unread) {
				t.Fatalf("the last attempt's fact lists open %+v (want #87 with no commits %v) and unread %q (want %q)", fact.Open, c.kept, fact.Unread, c.unread)
			}
		})
	}
}
