package api

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"slices"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/githubtest"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
)

// branchOpenPull is one open pull request GitHub lists on a branch: its number and its base.
type branchOpenPull struct {
	number int
	base   string
}

// branchGitHub serves the same pull requests by number and in list order. The list is a control
// for an implementer completion that must read exactly the number the run names.
func branchGitHub(t *testing.T, branch string, listed ...branchOpenPull) *handoffGitHub {
	t.Helper()
	pulls := make([]string, len(listed))
	detail := make(map[string]string, len(listed))
	for i, pull := range listed {
		pulls[i] = fmt.Sprintf(`{"number":%d,"state":"open","html_url":"https://github.com/acme/widgets/pull/%d",`+
			`"head":{"ref":%q,"sha":%q,"repo":{"full_name":"acme/widgets"}},"base":{"ref":%q,"repo":{"full_name":"acme/widgets"}},`+
			`"updated_at":"2026-11-16T21:54:48Z"}`, pull.number, pull.number, branch, headSHA, pull.base)
		detail[fmt.Sprintf("/repos/acme/widgets/pulls/%d", pull.number)] = pulls[i]
	}
	g := &handoffGitHub{}
	g.url = githubtest.Server(t, githubtest.Spec{Handle: func(w http.ResponseWriter, r *http.Request) {
		g.mu.Lock()
		g.served = append(g.served, strings.TrimPrefix(r.URL.Path, "/repos/acme/widgets/"))
		g.mu.Unlock()
		switch body, found := detail[r.URL.Path]; {
		case found:
			_, _ = io.WriteString(w, body)
		case r.URL.Path == "/repos/acme/widgets/pulls":
			_, _ = io.WriteString(w, "["+strings.Join(pulls, ",")+"]")
		default:
			githubtest.Unexpected(t, w, r)
		}
	}})
	return g
}

// Switching the bases shown by GitHub cannot make the completion switch numbers. The open run
// names #3654 and that pull request changed head. The #3955 on the same branch is not observed.
func TestHandoffCompleteReadsOnlyThePullRequestNamedByTheRun(t *testing.T) {
	const key = "LEGION-276"
	branch := claim.IssueBranch(key)
	scratch := branch + "-ci-base"
	github := branchGitHub(t, branch, branchOpenPull{number: 3955, base: "main"}, branchOpenPull{number: 3654, base: scratch})
	h, facts := newHandoffHarness(t, github, nil, nil)
	seedIssueAt(t, h, key, phase.Implementing)
	seedBaseHandoffPull(t, h, key, branch, "main", pushedSHA, 3654)
	seedBaseHandoffPull(t, h, key, branch, scratch, headSHA, 3955)

	completion(t, completeImplementing(t, h, key)())
	if served := github.serves(); !slices.Equal(served, []string{"pulls/3654"}) {
		t.Errorf("GitHub served %v, want only pull request #3654", served)
	}
	applied := facts.recorded()
	if len(applied) != 2 {
		t.Fatalf("applied %+v, want the synchronize of the task's own pull request and the completion", applied)
	}
	synchronized, ok := applied[0].(intake.PullRequestSynchronized)
	if !ok || synchronized.Repo != "acme/widgets" || synchronized.Number != 3654 || synchronized.HeadSHA != headSHA {
		t.Errorf("the first fact = %#v, want a synchronize of acme/widgets#3654 to %s", applied[0], headSHA)
	}
}

// A second pull request from the same branch is not recorded by the completion. Its own opened
// event records it afterward without changing which pull request advanced implementation.
func TestHandoffCompleteDoesNotRecordAnotherPullRequestOnTheSameBranch(t *testing.T) {
	const key = "LEGION-276"
	branch := claim.IssueBranch(key)
	ciBase := branch + "-ci-base"
	github := branchGitHub(t, branch, branchOpenPull{number: 3955, base: ciBase}, branchOpenPull{number: 3654, base: "main"})
	h := newWorkflowHandoffHarness(t, github, io.Discard)
	seedIssueAt(t, h, key, phase.Implementing)
	seedBaseHandoffPull(t, h, key, branch, "main", headSHA, 3654)

	implementer := newLiveClaim(t, h, key, claim.RoleImplementer)
	written := implementer.report("implement", 1)
	completion(t, h.complete(HandoffCompleteRequest{GrantID: implementer.grant(t), Summary: "implemented", Commit: headSHA, Report: written}))

	readOther := func() *record.PullRequest {
		t.Helper()
		var other *record.PullRequest
		if err := store.Transact(t.Context(), h.store.Pool(), func(ctx context.Context, tx pgx.Tx) error {
			var err error
			other, err = record.NewStore().PullRequestRowByNumber(ctx, tx, "acme/widgets", 3955)
			return err
		}); err != nil {
			t.Fatalf("read pull request #3955: %v", err)
		}
		return other
	}
	if other := readOther(); other != nil {
		t.Fatalf("the completion recorded another pull request: %+v", other)
	}
	if served := github.serves(); !slices.Equal(served, []string{"pulls/3654"}) {
		t.Errorf("GitHub served %v, want only pull request #3654", served)
	}
	applyEntryFact(t, h, handoffEngine(), "opened-3955", intake.PullRequestOpened{
		Repo: "acme/widgets", Number: 3955, Branch: branch, Base: ciBase, HeadSHA: headSHA,
	})
	if other := readOther(); other == nil || other.State != record.PullRequestOpen || other.Base != ciBase || other.HeadSHA != headSHA {
		t.Errorf("after its opened event pull request #3955 is %+v, want open against %s at %s", other, ciBase, headSHA)
	}
	if at, _, own := handoffRecord(t, h, key); at != phase.Testing || own == nil || own.Number != 3654 {
		t.Errorf("after the completion %s is in %s with its own pull request %+v, want testing on #3654", key, at, own)
	}
}
