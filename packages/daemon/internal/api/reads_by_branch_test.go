package api

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/githubtest"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
)

type branchOpenPull struct {
	number int
	base   string
}

func branchGitHub(t *testing.T, branch string, listed ...branchOpenPull) *handoffGitHub {
	t.Helper()
	pulls := make([]string, len(listed))
	for i, pull := range listed {
		pulls[i] = fmt.Sprintf(`{"number":%d,"state":"open","html_url":"https://github.com/acme/widgets/pull/%d",`+
			`"head":{"ref":%q,"sha":%q,"repo":{"full_name":"acme/widgets"}},"base":{"ref":%q,"repo":{"full_name":"acme/widgets"}},`+
			`"updated_at":"2026-11-16T21:54:48Z"}`, pull.number, pull.number, branch, headSHA, pull.base)
	}
	url := githubtest.Server(t, githubtest.Spec{Handle: func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/repos/acme/widgets/pulls" {
			githubtest.Unexpected(t, w, r)
			return
		}
		if query := r.URL.Query(); query.Get("head") != "acme:"+branch || query.Get("state") != "open" {
			t.Errorf("listed pull requests by %q, want the open ones on acme:%s", r.URL.RawQuery, branch)
		}
		_, _ = fmt.Fprint(w, "["+strings.Join(pulls, ",")+"]")
	}})
	return &handoffGitHub{url: url}
}

func TestTheImplementersCompletionRecordsEachOpenPullRequestOnItsBranch(t *testing.T) {
	t.Parallel()
	const key = "LEGION-276"
	branch := claim.IssueBranch(key)
	ciBase := branch + "-ci-base"
	h := newWorkflowHandoffHarness(t, branchGitHub(t, branch, branchOpenPull{number: 3955, base: ciBase}, branchOpenPull{number: 3654, base: "main"}), io.Discard)
	seedIssueAt(t, h, key, phase.Implementing)
	records := record.NewStore()
	if err := store.Transact(context.Background(), h.store.Pool(), func(ctx context.Context, tx pgx.Tx) error {
		return records.PutPullRequest(ctx, tx, record.PullRequest{State: record.PullRequestOpen, Issue: key, Repo: "acme/widgets", Number: 3654,
			Branch: branch, Base: "main", HeadSHA: headSHA, Failing: []string{}})
	}); err != nil {
		t.Fatalf("record the pull request of %s: %v", key, err)
	}

	implementer := newLiveClaim(t, h, key, claim.RoleImplementer)
	written := implementer.report("implement", 1)
	completion(t, h.complete(HandoffCompleteRequest{GrantID: implementer.grant(t), Summary: "implemented", Commit: headSHA, Report: written}))

	var set []record.PullRequest
	if err := store.Transact(context.Background(), h.store.Pool(), func(ctx context.Context, tx pgx.Tx) error {
		sets, err := records.PullRequestSetsOf(ctx, tx, []string{key})
		set = sets[key]
		return err
	}); err != nil {
		t.Fatalf("read the pull request set of %s: %v", key, err)
	}
	held, named := false, make([]string, len(set))
	for i, pr := range set {
		named[i] = fmt.Sprintf("%s#%d %s on %s onto %s at %s", pr.Repo, pr.Number, pr.State, pr.Branch, pr.Base, pr.HeadSHA)
		if pr.Repo == "acme/widgets" && pr.Number == 3955 {
			held = pr.State == record.PullRequestOpen && pr.Branch == branch && pr.Base == ciBase && pr.HeadSHA == headSHA
		}
	}
	if !held {
		t.Errorf("after the completion the set of %s is %q, want acme/widgets#3955 open on %s onto %s at %s", key, named, branch, ciBase, headSHA)
	}
	if at, _, own := handoffRecord(t, h, key); at != phase.Testing || own == nil || own.Number != 3654 {
		t.Errorf("after the completion %s is in %s with its own pull request %+v, want testing on #3654", key, at, own)
	}
}
