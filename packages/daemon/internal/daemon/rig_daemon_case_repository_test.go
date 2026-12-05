package daemon

import (
	"context"
	"net/http"
	"os"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/phase"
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
