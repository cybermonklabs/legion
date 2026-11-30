package daemon

import (
	"context"
	"io"
	"log/slog"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/appauth"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/ghrepo"
	"github.com/sjawhar/legion/daemon/internal/githubtest"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

// mergeGroup is GitHub's merge_group event of acme/widgets' pull request number at the group's
// commit group, as intake decodes it.
func mergeGroup(action string, number int, group string) intake.MergeGroup {
	return intake.MergeGroup{Repo: "acme/widgets", Number: number, Action: action, HeadSHA: group}
}

// A merge group's checks_requested, applied through the verdict facts' handler, writes
// legion-verdict on the group's commit from its pull request's verdict at the pull request's head:
// success where that verdict stands, failure where it does not, and its destroyed writes nothing.
func TestLegionVerdictMergeGroup(t *testing.T) {
	t.Parallel()
	t.Run("the CI reviewer's approval stands at the head", func(t *testing.T) {
		rig := newVerdictRig(t, nil, []config.VerdictRepository{widgetsEntry}, seedOutside(true))
		rig.apply(t, mergeGroup("checks_requested", 90, "group-90"))
		rig.written(t)
		groupConcluded(t, rig.github, rig.pool, "group-90", "success")
	})
	t.Run("a person's refusal stands at the head", func(t *testing.T) {
		rig := newVerdictRig(t, nil, []config.VerdictRepository{widgetsEntry}, seedOutside(true))
		rig.review(t, outsideReview(2, "a-writer", "changes_requested"))
		rig.written(t)
		rig.apply(t, mergeGroup("checks_requested", 90, "group-90"))
		rig.written(t)
		groupConcluded(t, rig.github, rig.pool, "group-90", "failure")
	})
	t.Run("a Legion head, which holds no success yet", func(t *testing.T) {
		rig := newVerdictRig(t, nil, []config.VerdictRepository{widgetsEntry}, captureInReview)
		rig.apply(t, mergeGroup("checks_requested", 86, "group-86"))
		rig.written(t)
		groupConcluded(t, rig.github, rig.pool, "group-86", "failure")
		if runs := rig.github.legionRuns("code"); len(runs) != 0 {
			t.Fatalf("legion-verdict runs on the pull request's head code = %+v, want none: the group's write writes on the group alone", runs)
		}
	})
	t.Run("a destroyed group writes nothing", func(t *testing.T) {
		rig := newVerdictRig(t, nil, []config.VerdictRepository{widgetsEntry}, seedOutside(true))
		rig.apply(t, mergeGroup("destroyed", 90, "group-90"))
		rig.written(t)
		if writes := rig.github.recorded(); len(writes) != 0 {
			t.Fatalf("writes = %+v, want none for a destroyed group", writes)
		}
	})
}

// verdictBootTokens is the token source a boot takes (loginTokens), with the verdict token the fake
// GitHub of the writer's rigs takes for a write of legion-verdict (verdictLeases).
type verdictBootTokens struct{ loginTokens }

func (verdictBootTokens) VerdictToken(ctx context.Context, owner string) (appauth.Lease, error) {
	return verdictLeases{}.VerdictToken(ctx, owner)
}

// ReadToken is the implement App's read token as roleTokens mints it, which the writer's fake
// GitHub takes for its reads.
func (verdictBootTokens) ReadToken(ctx context.Context, role appauth.AppRole, owner string) (appauth.Lease, error) {
	return roleTokens{}.ReadToken(ctx, role, owner)
}

// The workflow runtime the boot builds (openWorkflow) applies a merge group through its handlers,
// and the writer it builds writes on the repository its configuration names with the implement
// App's id: a checks_requested of a verdict repository's pull request, applied through them, writes
// legion-verdict on the group's commit. Pull request 90 is recorded as an outside pull request with
// no review, so its verdict does not stand and the group gets failure.
func TestTheBootsHandlersWriteAMergeGroupsVerdict(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	pool := isolatedOutboxPool(t)
	st, err := store.Open(ctx, pool.Config().ConnString())
	if err != nil {
		t.Fatalf("open the store: %v", err)
	}
	t.Cleanup(st.Close)
	registerProjectController(t, pool, "CAPTURE")
	github := newVerdictGitHub()
	serve := github.serve(t)
	api := githubtest.Server(t, githubtest.Spec{Handle: func(w http.ResponseWriter, r *http.Request) {
		// A read of a repository's own name and default branch is answered, as the boot reads it.
		if rest, ok := strings.CutPrefix(r.URL.Path, "/repos/"); ok && r.Method == http.MethodGet && len(strings.Split(rest, "/")) == 2 {
			parts := strings.Split(rest, "/")
			_, _ = io.WriteString(w, `{"full_name":"`+parts[0]+"/"+parts[1]+`","default_branch":"main"}`)
			return
		}
		serve(w, r)
	}})
	cfg := config.Config{Project: "CAPTURE", DispatchURL: dispatchBoard(t, (&copyBoard{}).serve(t)), AdmissionCap: 1,
		Projects: map[string]config.Project{"CAPTURE": {}}, VerdictRepositories: []config.VerdictRepository{widgetsEntry},
		GitHubApps: config.GitHubApps{Implement: config.GitHubApp{AppID: verdictAppID}}}
	tokens := verdictBootTokens{loginTokens{appauth.Implement: "legion-implementer[bot]", appauth.Review: "legion-reviewer[bot]"}}
	w, err := openWorkflow(ctx, cfg, st, "project-id", dispatch.BearerTransport(workflowDispatchToken, nil), nil, newRepositories(cfg.Project, cfg.RepositoryRenames),
		appauth.NewInstalled(), slog.New(slog.DiscardHandler), tokens, api, nil, "", time.Now, nil, nil)
	if err != nil {
		t.Fatalf("open the workflow: %v", err)
	}
	run, cancel := context.WithCancel(ctx)
	t.Cleanup(cancel)
	go w.writeVerdicts(run)

	applyFact(t, pool, "github", "outside-90", outsideOpened, w.handlers...)
	applyFact(t, pool, "github", "merge-group-90", mergeGroup("checks_requested", 90, "group-90"), w.handlers...)
	testwait.Eventually(t, "the writer of legion-verdict to hold no write", func() bool { return w.verdicts.idle() })
	groupConcluded(t, github, pool, "group-90", "failure")
}

// A write queued on a merge group's commit (queueMergeGroupWrite) decides the pull request at the
// head it stands at now, of whichever kind it is, and writes legion-verdict on the group's commit:
// success where the verdict stands at that head, and failure where none does. A repository no
// verdict entry names queues nothing.
func TestLegionVerdictAQueuedMergeGroupWriteDecidesThePullRequestAtItsHead(t *testing.T) {
	t.Parallel()
	t.Run("an outside head a person approved", func(t *testing.T) {
		rig := newVerdictRig(t, nil, []config.VerdictRepository{widgetsEntry}, nothingSeeded)
		rig.apply(t, outsideOpened)
		rig.review(t, outsideReview(1, "a-writer", "approved"))
		rig.written(t)
		rig.w.queueMergeGroupWrite(widgets, 90, "group-90", false)
		rig.written(t)
		groupConcluded(t, rig.github, rig.pool, "group-90", "success")
	})
	// A pull request no record holds, opened before the daemon heard its repository, is read from
	// GitHub at the head it shows, recorded there as an outside pull request, and gets failure, since
	// no review is recorded at that head. One on another project's issue branch gets failure too:
	// this daemon holds no step of that issue, so no verdict stands at its head, and the daemon says
	// why once.
	t.Run("a pull request no record holds", func(t *testing.T) {
		rig := newVerdictRig(t, nil, []config.VerdictRepository{widgetsEntry}, nothingSeeded)
		rig.github.mu.Lock()
		rig.github.pulls[92] = `{"number":92,"state":"open","base":{"ref":"main","repo":{"full_name":"acme/widgets"}},"head":{"ref":"feature/faster-tests","sha":"out-9","repo":{"full_name":"acme/widgets"}}}`
		rig.github.pulls[93] = `{"number":93,"state":"open","base":{"ref":"main","repo":{"full_name":"acme/widgets"}},"head":{"ref":"legion/OTHER-1","sha":"other-1","repo":{"full_name":"acme/widgets"}}}`
		rig.github.mu.Unlock()
		rig.w.queueMergeGroupWrite(widgets, 92, "group-92", false)
		rig.w.queueMergeGroupWrite(widgets, 93, "group-93", false)
		rig.written(t)
		groupConcluded(t, rig.github, rig.pool, "group-92", "failure")
		inStore(t, rig.pool, func(ctx context.Context, tx pgx.Tx) error {
			pr, found, err := store.OutsidePullRequestTx(ctx, tx, widgets, 92)
			if err == nil && (!found || pr.Head != "out-9") {
				t.Errorf("the outside pull request 92 reads %+v (found %v), want it recorded at out-9", pr, found)
			}
			return err
		})
		groupConcluded(t, rig.github, rig.pool, "group-93", "failure")
		if n := strings.Count(rig.logs.String(), otherProjectsLine); n != 1 {
			t.Fatalf("the daemon logged %q %d times, want once for pull request 93", otherProjectsLine, n)
		}
	})
	t.Run("a repository no entry names", func(t *testing.T) {
		writer := newVerdictWriter([]config.VerdictRepository{widgetsEntry}, verdictAppID, nil, slog.New(slog.DiscardHandler))
		w := &workflowRuntime{verdicts: writer, repositories: servedAcme(), log: slog.New(slog.DiscardHandler)}
		w.queueMergeGroupWrite(ghrepo.MustParse("acme/gadgets"), 86, "group-86", false)
		if !writer.idle() {
			t.Fatal("a merge group's write on acme/gadgets, which no entry names, is queued; want none")
		}
		w.queueMergeGroupWrite(widgets, 86, "group-86", false)
		if writer.idle() {
			t.Fatal("a merge group's write on acme/widgets, which an entry names, is not queued")
		}
	})
}

// An outside pull request's current head, which a merge group of it decides, is its newest
// sighting by GitHub's clock of the pull request, not by the order the daemon recorded them in.
// Here a person approved pull request 90 at out-1, a push moved it to out-2, and then the opened
// event of out-1 is delivered again, late: the group still decides out-2, where no review stands,
// and gets failure rather than the success of the stale head.
func TestLegionVerdictAMergeGroupDecidesTheOutsideHeadByGitHubsClock(t *testing.T) {
	t.Parallel()
	rig := newVerdictRig(t, nil, []config.VerdictRepository{widgetsEntry}, nothingSeeded)
	opened := outsideOpened
	opened.UpdatedAt = time.Date(2026, 11, 22, 18, 0, 0, 0, time.UTC)
	rig.apply(t, opened)
	rig.review(t, outsideReview(1, "a-writer", "approved"))
	rig.written(t)
	moved := opened
	moved.HeadSHA, moved.UpdatedAt = "out-2", opened.UpdatedAt.Add(time.Minute)
	rig.apply(t, moved)
	rig.apply(t, opened)
	rig.w.queueMergeGroupWrite(widgets, 90, "group-90", false)
	rig.written(t)
	groupConcluded(t, rig.github, rig.pool, "group-90", "failure")
}
