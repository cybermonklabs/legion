package daemon

import (
	"encoding/json"
	"fmt"
	"net/http"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/githubtest"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
)

func TestImplementationTypeCompletesOnlyOnItsOwnPullRequest(t *testing.T) {
	t.Parallel()
	proof := newLiveProofOn(t, workflowNATS(t))
	proof.cfg.Models = []string{stepOrderModel}
	r := newTasksPodRig(t, &proof, false)
	var pullListUnavailable atomic.Bool
	r.githubURL = githubtest.Server(t, githubtest.Spec{Handle: func(w http.ResponseWriter, req *http.Request) {
		if pullListUnavailable.Load() && req.Method == http.MethodGet && req.URL.Path == "/repos/"+liveRepo+"/pulls" && req.URL.Query().Has("head") {
			w.WriteHeader(http.StatusServiceUnavailable)
			return
		}
		r.serveGitHub(w, req)
	}})
	r.ownerStepsRig = seededOwnerStepsRig(t, proof, startScratchDispatchOn(t, scratchDispatchOptions{}), 1, config.Project{}, nil)
	r.boot()
	r.registerArchitects()
	architect := r.worker(claim.RoleArchitect)
	architect.walksSteps.Store(true)
	architect.turnsAtArrival.Store(true)
	r.keepSessionFile(r.key, architect.session)

	registerOrderedPlan(r, stepOrderCoder+planOf("implementer", "coder", "reviewer", "acceptance:owner"))
	r.openGate(phase.Implementing)
	implementer, first := expectOrderedStep(r, "a", 1, phase.Implementing)
	r.implement(implementer, first)
	coder, step := expectOrderedStep(r, "a", 2, phase.Step)
	number := r.openPullOf(step.branch)
	if number == 0 {
		t.Fatalf("the implementer opened no pull request on %s", step.branch)
	}
	r.waitProcessed(fmt.Sprintf("%s-pr-%d-opened", r.cfg.Project, number))
	before := r.lasts["a"]
	// Without the live pull request read, only the webhook can confirm the new head.
	pullListUnavailable.Store(true)
	r.inPod(step.dir, "commit", "--quiet", "--allow-empty", "-m", "Prepare the coder's work")
	intermediate := r.inPod(step.dir, "rev-parse", "HEAD")
	r.inPod(step.dir, "commit", "--quiet", "--allow-empty", "-m", "Complete the coder's work")
	head := r.inPod(step.dir, "rev-parse", "HEAD")
	r.inPod(step.dir, "push", "--quiet", "origin", head+":refs/heads/"+step.branch)
	finishOrderedImplementation(r, coder, head)
	assertOrderedPlace(r, "a", 2)

	synchronize := func(event, from, to string) {
		t.Helper()
		payload, err := json.Marshal(map[string]string{
			"action": "synchronize", "kind": "pr", "repo": liveRepo, "number": fmt.Sprint(number),
			"base_ref": "main", "head_ref": step.branch, "head_repo": liveRepo, "head_sha": to, "before": from,
			"updated_at": time.Now().UTC().Format(time.RFC3339Nano),
		})
		if err != nil {
			t.Fatal(err)
		}
		r.waitProcessed(r.publish(fmt.Sprintf("%s.pr.%d", intake.GitHubRepositoryPrefix(r.issueRepo()), number), "github", event, string(payload)))
	}
	synchronize("coder-intermediate-head", before, intermediate)
	assertOrderedPlace(r, "a", 2)
	pullListUnavailable.Store(false)
	synchronize("coder-head-available", intermediate, head)
	_, review := expectOrderedStep(r, "a", 3, phase.Reviewing)
	if review.branch != step.branch {
		t.Fatalf("review was started on %q, want the coder's branch %q", review.branch, step.branch)
	}
}
