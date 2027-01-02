package daemon

import (
	"encoding/json"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sjawhar/envoy/dispatchwire/report"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/notify"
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
		r.githubCore.scopedMints.Store(true)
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

// closeUnmerged tells the listener, as GitHub does, that the pull request closed without a merge.
func (g *protectedGitHub) closeUnmerged(number int) {
	t := g.s.t
	t.Helper()
	pull, err := g.pull(number)
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC().Format(time.RFC3339Nano)
	pull["merged"], pull["closed_at"], pull["updated_at"] = false, now, now
	payload, err := json.Marshal(map[string]any{
		"action": "closed", "number": number, "pull_request": pull,
		"repository": map[string]any{"id": attestationRepositoryID, "full_name": liveRepo,
			"name": "widgets", "default_branch": "main", "owner": map[string]string{"login": "acme"}},
		"installation": map[string]int{"id": 77}, "sender": map[string]string{"login": "fixture-architect", "type": "User"},
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := g.post(fmt.Sprintf("close-%s-%d", g.s.r.key, number), payload); err != nil {
		t.Fatal(err)
	}
}

// noticesOn answers the notices of kind that the listener published on topic, each as its payload.
func (s *mergeScenario) noticesOn(topic, kind string) []string {
	var found []string
	for _, line := range s.listener.publishesTo(topic) {
		var entry struct {
			Payload string `json:"payload"`
		}
		var notice struct {
			Kind string `json:"kind"`
		}
		if json.Unmarshal([]byte(line), &entry) == nil && json.Unmarshal([]byte(entry.Payload), &notice) == nil && notice.Kind == kind {
			found = append(found, entry.Payload)
		}
	}
	return found
}

// TestTheMergeScenarioLeavesTheSiblingItsMergeContainsToTheArchitect gives the issue a legacy pull
// request of its own that is still open, then delivers a task whose work contains it through the
// merge scenario's protected write. Dispatch credits both to the issue, takes the protected merge as
// the delivery and names the open sibling as the one thing that keeps the issue open. The daemon
// tells the architect while the sibling is still open and written to by nobody; the architect
// closes it, that close is the only write to the sibling, and Dispatch then closes the issue
// verified, once.
func TestTheMergeScenarioLeavesTheSiblingItsMergeContainsToTheArchitect(t *testing.T) {
	t.Parallel()
	s, writes := newObservedMergeScenario(t)
	legacy := "legacy-" + strings.ToLower(s.r.key)
	siblingHead := s.r.repo.Commit(t, legacy, map[string]string{"sibling.txt": "the legacy change\n"}, "Make the legacy change")
	sibling := s.openPull(legacy, siblingHead)
	siblingPath := fmt.Sprintf("/repos/%s/pulls/%d", liveRepo, sibling)
	siblingName := fmt.Sprintf("%s#%d", liveRepo, sibling)

	s.selectPlan(scenarioTask{id: "work", role: "implementer", merges: true, reviewed: true, body: "Finish the legacy change."})
	work := s.take("work", claim.RoleImplementer, "")
	head := s.stack("work", work, siblingHead, "work.txt")
	pull := s.openPull(s.branchOf(work), head)
	reported := s.finish(work, head, pull)
	s.review("work", reported, pull)
	merger := s.mergerOf(work, head, pull)
	retro := s.retroOf(work, head, pull)
	merge, _ := s.protectedMerge(merger, head, pull)
	retro.submit(t, s.client, report.Facts{Summary: "Reviewed how the delivery went.", Rating: new(4), RatingReason: new("The delivery went as planned."), Commit: head, Body: "{}"})
	retro.worker.endTurn()

	if !s.r.ancestor(siblingHead, merge) {
		t.Fatalf("the protected merge %s does not contain the sibling's head %s", merge, siblingHead)
	}
	if !attestationAttempt(t, s.view(), reported.Run).Delivered {
		t.Fatalf("Dispatch does not count the protected merge %s of #%d as work's delivery", merge, pull)
	}
	credited := s.credited()
	if !slices.Contains(credited, creditedPull{Repo: liveRepo, Number: sibling, State: "open"}) ||
		!slices.Contains(credited, creditedPull{Repo: liveRepo, Number: pull, State: "merged"}) {
		t.Fatalf("Dispatch credits %s with %+v, want the open sibling #%d and the merged delivery #%d", s.r.key, credited, sibling, pull)
	}
	held := s.refusedAfter("the containing merge", s.closeState().Revision)
	if held.Request == nil || held.Request.Code != "CLOSE_PULL_REQUEST_OPEN" || !strings.Contains(held.Request.Reason, siblingName) ||
		len(held.Blockers) != 1 || held.Blockers[0].Rule != "CLOSE_PULL_REQUEST_OPEN" {
		t.Fatalf("after the containing merge the close is held by %+v (request %+v), want only the open sibling %s", held.Blockers, held.Request, siblingName)
	}

	architect := s.r.worker(claim.RoleArchitect)
	topic := notify.RoleTopicPrefix + string(architect.token)
	var refused, finished []string
	if !testwait.Holds(stepRecordsWait, testwait.Poll, func() bool {
		refused, finished = s.noticesOn(topic, "close-refused"), s.noticesOn(topic, taskFinishedKind)
		return len(refused) == 1 && strings.Contains(refused[0], siblingName) && len(finished) > 0
	}) {
		t.Fatalf("the architect was not told that %s keeps the issue open: close-refused %q, task-finished %q", siblingName, refused, finished)
	}
	state, err := s.github.pull(sibling)
	if err != nil {
		t.Fatal(err)
	}
	if got := writes.to(siblingPath); len(got) != 0 || state["state"] != "open" {
		t.Fatalf("when the architect was told of the open sibling, it is %v and has the writes %+v; want it open and written by nobody",
			state["state"], got)
	}

	s.r.hub(architect.session, http.MethodPatch, siblingPath, map[string]string{"state": "closed"}, http.StatusOK, nil)
	s.github.closeUnmerged(sibling)
	closed := s.closed()
	if closed.Disposition != "verified" || closed.Request == nil || closed.Request.Outcome != "closed" {
		t.Fatalf("the issue closed as %+v, want a verified close", closed)
	}
	if state, err = s.github.pull(sibling); err != nil {
		t.Fatal(err)
	}
	closes := writes.to(siblingPath)
	if len(closes) != 1 || closes[0].method != http.MethodPatch || closes[0].caller != "agent-of-"+architect.session || state["state"] != "closed" {
		t.Fatalf("the sibling #%d is %v with the writes %+v, want one close, the architect's (%s)", sibling, state["state"], closes, architect.session)
	}
}
