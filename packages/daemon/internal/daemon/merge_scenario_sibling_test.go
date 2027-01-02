package daemon

import (
	"fmt"
	"net/http"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/notify"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

// gitHubWrite is one request that changes something at the GitHub stand-in, with the caller that
// its bearer names.
type gitHubWrite struct {
	method, path, caller string
}

type gitHubWrites struct {
	mu     sync.Mutex
	writes []gitHubWrite
}

func (w *gitHubWrites) observe(req *http.Request) {
	if req.Method == http.MethodGet || req.Method == http.MethodHead {
		return
	}
	caller := strings.TrimPrefix(req.Header.Get("Authorization"), "Bearer ")
	if strings.HasPrefix(caller, workflowAppToken) {
		caller = "daemon"
	}
	w.mu.Lock()
	defer w.mu.Unlock()
	w.writes = append(w.writes, gitHubWrite{method: req.Method, path: req.URL.Path, caller: caller})
}

func (w *gitHubWrites) to(path string) []gitHubWrite {
	w.mu.Lock()
	defer w.mu.Unlock()
	return slices.DeleteFunc(slices.Clone(w.writes), func(each gitHubWrite) bool { return each.path != path })
}

// newObservedMergeScenario is newMergeScenario with a log of each write that reaches the rig's GitHub
// stand-in, the daemon's among them.
func newObservedMergeScenario(t *testing.T) (*mergeScenario, *gitHubWrites) {
	t.Helper()
	observed := &gitHubWrites{}
	var listener *idleRigListener
	r, client := newAttestationRigOn(t, workflowNATS(t), func(r *tasksRig) {
		listener = startIdleRigListener(t, r.cfg.NatsURLs[0], "merge-scenario", "ENVOY_WEBHOOKS=github",
			"ENVOY_GITHUB_WEBHOOK_SECRET="+mergeScenarioWebhookSecret, "ENVOY_REVIEWER_APP_ID=1")
		r.cfg.EnvoyURL = listener.url
	}, observed.observe)
	s := &mergeScenario{t: t, r: r, client: client, listener: listener, base: r.repo.Head(t, "main"),
		block: "dispatch://" + r.key + "/artifact/plan-md#b-", heads: map[string]string{}}
	s.provider = attestationProvider(r)
	if _, err := s.provider.Exec(t.Context(), `insert into merge_window_repositories (repo, default_branch, base_sha, required_checks, read_at)
		values ($1, 'main', $2, '{}', now())`, liveRepo, s.base); err != nil {
		t.Fatalf("record the protected default branch: %v", err)
	}
	s.github = newProtectedGitHub(s)
	return s, observed
}

type creditedPull struct {
	Repo   string `json:"repo"`
	Number int    `json:"number"`
	State  string `json:"state"`
}

func (s *mergeScenario) credited() []creditedPull {
	s.t.Helper()
	var page struct {
		Items []creditedPull `json:"items"`
	}
	s.r.person(http.MethodGet, "/api/v2/issues/"+s.r.key+"/pull-requests", nil, http.StatusOK, &page)
	return page.Items
}

// taskFinishedOnTopic answers the publishes of the daemon's task-finished notices for task that the
// listener took on topic. It reads the notices the daemon wrote for the issue, and the listener's own
// record of each publish on topic.
func (s *mergeScenario) taskFinishedOnTopic(topic, task string) (written []record.Notice, published []string) {
	s.t.Helper()
	for _, notice := range writtenNotices(s.t, s.r.st.Pool(), s.r.key, taskFinishedKind) {
		if notice.TaskFinished != nil && notice.TaskFinished.Task == task {
			written = append(written, notice)
		}
	}
	return written, s.listener.publishesTo(topic)
}

// TestTheMergeScenarioLeavesTheSiblingItsMergeContainsToTheArchitect gives the issue a legacy pull
// request of its own that is still open, then delivers a task whose work contains it through the
// merge scenario's protected write. Dispatch names the task's delivery and the open sibling, whose head
// the protected merge contains. The daemon tells the architect that the task is done while the sibling
// is still open and written to by nobody; the architect closes it, and that close is the only write
// to the sibling.
func TestTheMergeScenarioLeavesTheSiblingItsMergeContainsToTheArchitect(t *testing.T) {
	t.Parallel()
	s, writes := newObservedMergeScenario(t)
	siblingHead := s.r.repo.Commit(t, "legacy-"+strings.ToLower(s.r.key), map[string]string{"sibling.txt": "the legacy change\n"}, "Make the legacy change")
	sibling := s.openPull("legacy-"+strings.ToLower(s.r.key), siblingHead)
	siblingPath := fmt.Sprintf("/repos/%s/pulls/%d", liveRepo, sibling)

	s.selectPlan(scenarioTask{id: "work", role: "implementer", merges: true, reviewed: true, body: "Finish the legacy change."})
	work := s.take("work", claim.RoleImplementer, "")
	head := s.stack("work", work, siblingHead, "work.txt")
	pull := s.openPull(s.branchOf(work), head)
	reported := s.finish(work, head, pull)
	s.review("work", reported, pull)
	merge, _ := s.protectedMerge(s.mergerOf(work, head, pull), head, pull)

	view := s.view()
	if !attestationAttempt(t, view, reported.Run).Delivered {
		t.Fatalf("Dispatch does not count the protected merge %s of #%d as work's delivery: %+v", merge, pull, attestationAttempt(t, view, reported.Run))
	}
	delivering := slices.IndexFunc(view.PullRequests, func(p dispatch.WorkflowPull) bool {
		return p.Number == pull && p.State == "merged" && p.Protected && p.Merge == merge && p.Head == head
	})
	open := slices.IndexFunc(view.PullRequests, func(p dispatch.WorkflowPull) bool {
		return p.Number == sibling && p.Head == siblingHead && p.State == "open"
	})
	if delivering < 0 || open < 0 {
		t.Fatalf("Dispatch's workflow does not name work's delivery #%d at %s and the open sibling #%d at %s: %+v",
			pull, merge, sibling, siblingHead, view.PullRequests)
	}
	if !slices.Contains(s.credited(), creditedPull{Repo: liveRepo, Number: sibling, State: "open"}) {
		t.Fatalf("Dispatch does not credit the open sibling #%d to %s: %+v", sibling, s.r.key, s.credited())
	}
	if !s.r.ancestor(siblingHead, merge) {
		t.Fatalf("the protected merge %s does not contain the sibling's head %s", merge, siblingHead)
	}

	architect := s.r.worker(claim.RoleArchitect)
	topic := notify.RoleTopicPrefix + string(architect.token)
	var written []record.Notice
	var published []string
	if !testwait.Holds(stepRecordsWait, testwait.Poll, func() bool {
		written, published = s.taskFinishedOnTopic(topic, "work")
		return len(written) == 1 && written[0].TaskFinished.Ended == "done" && len(published) > 0
	}) {
		t.Fatalf("the architect was not told that work is done: the daemon wrote %+v, the listener took %d publishes on %s", written, len(published), topic)
	}
	state, err := s.github.pull(sibling)
	if err != nil {
		t.Fatal(err)
	}
	if got := writes.to(siblingPath); len(got) != 0 || state["state"] != "open" {
		t.Fatalf("when the architect was told that work is done, the sibling #%d is %v and has the writes %+v; want it open and written by nobody",
			sibling, state["state"], got)
	}

	s.r.hub(architect.session, http.MethodPatch, siblingPath, map[string]string{"state": "closed"}, http.StatusOK, nil)
	state, err = s.github.pull(sibling)
	if err != nil {
		t.Fatal(err)
	}
	closes := writes.to(siblingPath)
	if len(closes) != 1 || closes[0].method != http.MethodPatch || closes[0].caller != "agent-of-"+architect.session || state["state"] != "closed" {
		t.Fatalf("the sibling #%d is %v with the writes %+v, want one close, the architect's (%s)", sibling, state["state"], closes, architect.session)
	}
}
