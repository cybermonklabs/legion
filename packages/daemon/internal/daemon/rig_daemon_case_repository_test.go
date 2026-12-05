package daemon

import (
	"context"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
)

// TestRigDaemonCaseRepository: the label daemon of a rebuilt case runs over a GitHub stand-in of
// the case's own repository (rig_daemon_live_test.go, newRigDaemonLive: repository
// world.Repository), and the walk to the case's moment then reads the pull request the rig seeded.
// That record must name the same repository. Seeded as stepRecordsPullRequest's liveRepo
// (acme/widgets), the daemon's reads of the pull request go to GET /repos/acme/widgets/pulls/<n>,
// which the stand-in answers 404, and the walk's review step can fail at
// rig_daemon_live_test.go:105 ("stands in \"reviewing\", want [accepting]"): launches 1 and 25 of
// INFRA-5581's W1 control cells and run 16 of ctl-main-texts (Jobs legion-forward-only-8q88v,
// -t8rsd, -grn8z and -gghwj) failed so, each with GET /repos/acme/widgets/pulls/<n> answered 404.
func TestRigDaemonCaseRepository(t *testing.T) {
	t.Parallel()
	const repository = "example-org/case-repo"
	natsURL := workflowNATS(t)
	proof := newLiveProofOn(t, natsURL)
	standIn := newDoneByChecksGitHubWith(t, doneByChecksGitHubOptions{
		base: doneByChecksBaseCommit, pullTitle: doneByChecksTitle, repositoryID: doneByChecksRepoNodeID,
		pullLabels: []any{map[string]any{"name": "non-task"}}, repository: repository,
	})
	dispatch := startScratchDispatchOn(t, scratchDispatchOptions{natsURL: natsURL, github: standIn.url})
	r := rigDaemonOver(t, proof, dispatch, standIn, rigDaemonWorld{
		issue: doneByChecksIssue, title: doneByChecksTitle, number: doneByChecksPull, head: stepRecordsHead, base: "main", steps: rigDaemonSteps,
	})
	if err := os.WriteFile(r.cfg.DispatchTokenFile, []byte(dispatch.token+"\n"), 0o600); err != nil {
		t.Fatalf("write the Dispatch token file: %v", err)
	}
	r.person(http.MethodPost, "/api/v1/projects", map[string]string{"key": r.cfg.Project, "name": "Rig daemon"}, http.StatusCreated, nil)
	r.person(http.MethodPut, "/api/v1/projects/"+r.cfg.Project+"/default-repository", map[string]any{"repo": repository}, http.StatusOK, nil)
	handed, spec := r.seedRigDispatch(rigWorldFile{})
	r.built = &built{}
	o := fakeRuntime(r.rt, r.built)
	r.start(o, handed, spec)

	var seeded string
	if err := store.Transact(context.Background(), r.st.Pool(), func(ctx context.Context, tx pgx.Tx) error {
		pull, err := r.records.PullRequest(ctx, tx, r.key)
		if err != nil || pull == nil {
			return err
		}
		seeded = pull.Repo
		return nil
	}); err != nil {
		t.Fatalf("read the pull request of %s: %v", r.key, err)
	}
	if seeded != repository {
		t.Fatalf("the rig seeded the pull request of %s in %q, want the case's repository %q", r.key, seeded, repository)
	}

	r.passSteps(0, len(rigDaemonSteps))
	if got := r.issueRow(r.key).Phase; got != phase.Retro {
		t.Fatalf("after the walk %s stands in %q, want retro", r.key, got)
	}
}

// TestRigDaemonCaseStackedBase: a rebuilt merge-stacked case (W8) is a merger in merging whose pull
// request is based on the branch of another issue's open pull request. The label daemon reads a
// merge into that base as no merge of the issue only when its store records the branch as the
// head of another issue's pull request (workflow's Engine.OtherIssueBase), which is why
// TestAMergeIntoAStackedBaseClosesNothing seeds that issue and its pull request first. The rig
// seeded the case's own pull request alone, so a run could pass the scorer and still meet a daemon
// that reads the merge as the issue's own and moves the issue on to its close. world.json's case
// records the base: the other issue, its pull request's number and head, and the record each was
// read from (dispatch://INFRA-5581/comment/15dc22fd-b290-4573-9da4-3242fcafd8ee). The test reads
// the world with readRigWorld, as TestRigDaemonLive does, and builds the rig from it as
// newRigDaemonLive does, over the fake runtime rather than a pane. Before any step, the store must
// record that pull request in the case's repository, its head branch the case's base branch and
// its head the commit the case records. The merge then leaves the issue in merging with no merge
// snapshot of its own, its pull request recorded merged into another issue's branch, and one
// notice to an architect.
func TestRigDaemonCaseStackedBase(t *testing.T) {
	t.Parallel()
	// The recorded base. Its head is a commit after the case's base commit: the case's pull request
	// took its base commit before the base issue's branch moved on.
	const (
		repository = "example-org/case-repo"
		baseIssue  = "ACME-0"
		baseBranch = "legion/ACME-0"
		baseNumber = 40
		baseHead   = "ba5e4ead00000000000000000000000000000000"
	)
	worldJSON := fmt.Sprintf(`{"daemon": "label", "scenario": "forward-only", "world": "merge-stacked",
	"role": "merger", "moment": "merging", "issue": %q, "title": %q, "parent": %q,
	"steps": ["implementer", "reviewer", "acceptance:owner"], "repository": %q, "pull": 42, "passes": [], "item": 1,
	"case": {"id": "W8-01-example", "source": "example", "commit": %q, "headCommit": %q,
		"baseCommit": %q, "baseBranch": %q, "headBranch": "legion/ACME-1", "capturedStatus": "retro",
		"baseIssue": %q, "baseNumber": %d, "baseHead": %q, "baseSource": %q}}`,
		doneByChecksIssue, doneByChecksTitle, baseIssue, repository, stepRecordsHead, stepRecordsHead,
		doneByChecksBaseCommit, baseBranch, baseIssue, baseNumber, baseHead, "gh pr list --head "+baseBranch)
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "world.json"), []byte(worldJSON), 0o600); err != nil {
		t.Fatalf("write world.json: %v", err)
	}
	world, err := readRigWorld(dir)
	if err != nil {
		t.Fatalf("read the rebuilt merge-stacked world: %v", err)
	}

	natsURL := workflowNATS(t)
	proof := newLiveProofOn(t, natsURL)
	standIn := newDoneByChecksGitHubWith(t, doneByChecksGitHubOptions{
		base: world.Case.BaseCommit, pullTitle: world.Title, repositoryID: doneByChecksRepoNodeID,
		pullLabels: []any{map[string]any{"name": "non-task"}}, repository: world.Repository,
	})
	standIn.refs[world.Case.BaseBranch] = world.Case.BaseCommit
	dispatch := startScratchDispatchOn(t, scratchDispatchOptions{natsURL: natsURL, github: standIn.url})
	r := rigDaemonOver(t, proof, dispatch, standIn, rigDaemonWorld{
		issue: world.Issue, title: world.Title, number: world.Pull, head: world.Case.HeadCommit, base: world.Case.BaseBranch, steps: world.Steps,
	})
	if err := os.WriteFile(r.cfg.DispatchTokenFile, []byte(dispatch.token+"\n"), 0o600); err != nil {
		t.Fatalf("write the Dispatch token file: %v", err)
	}
	r.person(http.MethodPost, "/api/v1/projects", map[string]string{"key": r.cfg.Project, "name": "Rig daemon"}, http.StatusCreated, nil)
	r.person(http.MethodPut, "/api/v1/projects/"+r.cfg.Project+"/default-repository", map[string]any{"repo": world.Repository}, http.StatusOK, nil)
	handed, spec := r.seedRigDispatch(world)
	r.built = &built{}
	o := fakeRuntime(r.rt, r.built)
	r.configureMoment(&o, world)
	r.start(o, handed, spec)

	var base *record.PullRequest
	if err := store.Transact(context.Background(), r.st.Pool(), func(ctx context.Context, tx pgx.Tx) error {
		var err error
		base, err = r.records.PullRequestRowByBranch(ctx, tx, world.Repository, world.Case.BaseBranch)
		return err
	}); err != nil {
		t.Fatalf("read the pull request on %s of %s: %v", world.Case.BaseBranch, world.Repository, err)
	}
	if base == nil {
		t.Fatalf("the daemon's store records no pull request on %s of %s, want %s's #%d at %s as world.json's case records it: "+
			"without it the merge of %s's #%d into %s reads as %s's own merge",
			world.Case.BaseBranch, world.Repository, baseIssue, baseNumber, baseHead, r.key, r.number, world.Case.BaseBranch, r.key)
	}
	if base.Issue != baseIssue || base.Number != baseNumber || base.HeadSHA != baseHead {
		t.Fatalf("the daemon's store records %s's #%d at %s on %s of %s, want %s's #%d at %s as world.json's case records it",
			base.Issue, base.Number, base.HeadSHA, world.Case.BaseBranch, world.Repository, baseIssue, baseNumber, baseHead)
	}

	r.transfer(world, nil)
	recordOutboxWrites(t, r.st.Pool())
	commit := r.merge()
	r.wantPhaseAfter("the stacked merge", phase.Merging)
	if got := outboxWrites(t, r.st.Pool(), r.key, record.OutboxKindDispatchStatus); got != 0 {
		t.Fatalf("the stacked merge wrote %d Dispatch status rows for %s, want none", got, r.key)
	}
	r.wantStackedMerge(commit)
	r.wantStackedMergeNotice()
}
