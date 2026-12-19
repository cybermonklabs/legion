package daemon

import (
	"context"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/githubtest"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
)

// factsSeen is a handler that records each fact it is handed, ahead of the engine's.
type factsSeen struct{ facts []intake.Fact }

func (s *factsSeen) Apply(_ context.Context, _ pgx.Tx, fact intake.Fact) (intake.Result, error) {
	s.facts = append(s.facts, fact)
	return intake.Result{}, nil
}

// mergeOfMainStandIn is pullRequestStandIn's acme/widgets#86 at head merged, a merge of main into
// the record's head older (its parents older and m1, main's commit), with GitHub's compare of older
// with merged (main's m1 and the merge) and of main with merged (older and the merge, which main
// lacks).
func mergeOfMainStandIn(t *testing.T, updated time.Time) *http.Server {
	t.Helper()
	return nil
}

// The daemon's own read of a head the record has not recorded classifies the move as its
// synchronize webhook's would (INFRA-3570 spec v117, R13; "of course merging main doesn't reset an
// approval", dispatch://INFRA-3570/comment/723045b6-8dd8-44b4-9e6c-76f949754d02): the synchronize
// followHead applies carries the read of the commits the head brought from the head the record
// holds, so a merge of main reads as no new work and the workflow core keeps the approval. Without
// that read the synchronize carries none, which the core counts as new work and resets on.
func TestTheDaemonsOwnReadOfAMovedHeadClassifiesAMergeOfMain(t *testing.T) {
	t.Parallel()
	pool := isolatedOutboxPool(t)
	seedCapture(t, pool, phase.Testing, "testing", record.PhaseRow{Issue: "CAPTURE-1", Role: claim.RoleTester, Claim: "test-claim"})
	if _, err := pool.Exec(context.Background(), "update pull_requests set head_sha = 'older', base = 'main' where issue = 'CAPTURE-1'"); err != nil {
		t.Fatalf("hold the record at older: %v", err)
	}
	_, listed := capturePhase(t, pool)
	updated := listed.HeadUpdatedAt.Add(time.Minute)
	pull := `{"number":86,"state":"open","html_url":"https://github.com/acme/widgets/pull/86","body":"Dispatch: CAPTURE-1",` +
		`"base":{"ref":"main","repo":{"full_name":"acme/widgets"}},"head":{"ref":"legion/CAPTURE-1","sha":"merged","repo":{"full_name":"acme/widgets"}},"updated_at":"` +
		updated.Format(time.RFC3339) + `","mergeable":true,"mergeable_state":"clean"}`
	github := githubtest.Serve(t, githubtest.Spec{Token: "outbox-token", Handle: func(w http.ResponseWriter, r *http.Request) {
		switch strings.ToLower(r.URL.Path) {
		case "/repos/acme/widgets/pulls/86":
			w.Write([]byte(pull))
		case "/repos/acme/widgets/compare/older...merged":
			w.Write([]byte(`{"total_commits":2,"commits":[{"sha":"m1","commit":{"message":"main's work"},"parents":[{"sha":"m0"}]},` +
				`{"sha":"merged","commit":{"message":"Merge main"},"parents":[{"sha":"older"},{"sha":"m1"}]}]}`))
		case "/repos/acme/widgets/compare/main...merged":
			w.Write([]byte(`{"total_commits":2,"commits":[{"sha":"older","commit":{"message":"work"},"parents":[{"sha":"m0"}]},` +
				`{"sha":"merged","commit":{"message":"Merge main"},"parents":[{"sha":"older"},{"sha":"m1"}]}]}`))
		default:
			http.NotFound(w, r)
		}
	}})
	w := readRuntime(pool, github.URL, quietLogger())
	seen := &factsSeen{}
	w.handlers = append([]intake.Handler{seen}, w.handlers...)
	client, read, err := w.readPullRequest(context.Background(), *listed)
	if err != nil {
		t.Fatalf("read the pull request: %v", err)
	}
	if _, err := w.followHead(context.Background(), client, *listed, read); err != nil {
		t.Fatalf("followHead: %v", err)
	}
	var synced *intake.PullRequestSynchronized
	for _, fact := range seen.facts {
		if s, ok := fact.(intake.PullRequestSynchronized); ok {
			synced = &s
		}
	}
	if synced == nil {
		t.Fatalf("followHead applied %d facts and no synchronize, want the synchronize to merged", len(seen.facts))
	}
	want := intake.HeadCommits{From: "older", To: "merged"}
	if synced.Commits == nil || synced.Commits.From != want.From || synced.Commits.To != want.To || synced.Commits.NewWork || len(synced.Commits.Sessions) != 0 {
		t.Fatalf("the synchronize followHead applied carries commits %+v, want %+v: a merge of main read as no new work", synced.Commits, want)
	}
}
