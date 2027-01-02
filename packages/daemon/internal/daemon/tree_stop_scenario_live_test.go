package daemon

import (
	"fmt"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

func TestABacklogMoveEndsTheTreesLocalAgentsAndKeepsOutsideWork(t *testing.T) {
	t.Parallel()
	began := time.Now()
	s := newTreeStopTree(t, treeStopShape{foreign: true, outside: true, task: true})
	r := s.r
	t.Logf("tree up after %s", time.Since(began))
	s.status(r, s.root, "backlog")
	s.requireLocalReleases("the root's move to Backlog", s.local, nil)
	s.requireOutsideWork("after the root's move to Backlog")
	rootReceipt := s.report(s.outside[0])
	s.outside[0].reported = true
	t.Logf("stopped after %s", time.Since(began))

	foreignFrom := len(s.other.rt.Calls())
	r.d.stop()
	s.status(r, s.root, "todo")
	r.reboot()
	testwait.Eventually(t, "the re-admission of "+s.root, func() bool {
		got, ok := r.d.state().Issues[s.root]
		return ok && got.Phase != phase.Done
	})
	r.awaitLaunch(s.architect.token)
	fromResume := treeStopMarks{}
	for _, agent := range s.local {
		if agent.r == s.other.stepRecordsRig {
			fromResume[agent.token] = foreignFrom
		}
	}
	descendants := s.local[len(s.local)-3:]
	if testwait.Holds(5*time.Second, 100*time.Millisecond, func() bool {
		for _, agent := range descendants {
			if len(s.started(agent, fromResume[agent.token])) != 0 || len(agent.prompts) != 0 {
				return true
			}
		}
		return false
	}) {
		for _, agent := range descendants {
			t.Errorf("after only the root's resume %s's agent %s has launches %+v and %d prompts, want none", agent.issue, agent.token,
				s.started(agent, fromResume[agent.token]), len(agent.prompts))
		}
		t.FailNow()
	}
	for _, key := range []string{s.child, s.grandchild, s.foreign} {
		var view struct {
			Admission struct {
				Eligible bool `json:"eligible"`
			} `json:"admission"`
			Status string `json:"status"`
		}
		if err := r.personRead("/api/v2/issues/"+key+"/workflow", &view); err != nil {
			t.Fatalf("read %s's workflow: %v", key, err)
		}
		t.Logf("%s after the root's resume: Dispatch admission eligible %t, status %s", key, view.Admission.Eligible, view.Status)
	}
	s.requireOutsideWork("after the root's resume")
	s.requireReceipt(s.outside[0], rootReceipt, "after the root's resume")
	t.Logf("root resumed after %s", time.Since(began))

	childArchitect := s.local[2]
	s.status(r, s.child, "backlog")
	s.status(r, s.child, "todo")
	var resumed bool
	testwait.WithinPolling(t, stepRecordsWait, 200*time.Millisecond, "a launch of "+s.child+"'s architect on its own todo", func() bool {
		resumed = len(s.started(childArchitect, 0)) > 0
		return resumed
	})
	launch := s.started(childArchitect, 0)[0]
	if launch.Method != "Resume" || launch.Spec.ResumeSessionFile != sessionFile(childArchitect.session) {
		t.Fatalf("%s's architect was launched by %s with session file %q, want its session %q resumed", s.child, launch.Method,
			launch.Spec.ResumeSessionFile, sessionFile(childArchitect.session))
	}
	for _, agent := range descendants[1:] {
		if got := s.started(agent, fromResume[agent.token]); len(got) != 0 {
			t.Errorf("after the child's own todo %s's agent %s has launches %+v, want it stopped until its own todo", agent.issue, agent.token, got)
		}
	}
	s.requireOutsideWork("after the child's own todo")
	s.requireReceipt(s.outside[0], rootReceipt, "after the child's own todo")
	childReceipt := s.report(s.outside[1])
	s.requireReceipt(s.outside[1], childReceipt, "after the child's own todo")
	t.Logf("done after %s", time.Since(began))
}

func TestALabelRemovalByAPersonEndsTheTreesLocalAgentsAndKeepsOutsideWork(t *testing.T) {
	t.Parallel()
	treeStopLabelRemoval(t, "person")
}

func TestALabelRemovalByTheControllerEndsTheTreesLocalAgentsAndKeepsOutsideWork(t *testing.T) {
	t.Parallel()
	treeStopLabelRemoval(t, "controller")
}

func treeStopLabelRemoval(t *testing.T, remover string) {
	began := time.Now()
	s := newTreeStopTree(t, treeStopShape{foreign: true, outside: true, task: true})
	r := s.r
	remove := map[string]any{"labels": []string{}}
	if remover == "person" {
		r.person(http.MethodPatch, "/api/v1/issues/"+s.root, remove, http.StatusOK, nil)
	} else {
		session := "ses-controller-" + randomSuffix(t)[:6]
		s.publishController(r.cfg.Project, session)
		if status, body := treeStopSession(t, session, r.cfg.Project, false).call(t, r.dispatch.base, http.MethodPatch, "/api/v1/issues/"+s.root, remove); status != http.StatusOK {
			t.Fatalf("the controller's removal of %s's legion label = %d %s, want 200", s.root, status, body)
		}
	}
	if carriesLegion(s.labels(s.root)) {
		t.Fatalf("%s still carries the legion label after its removal by the %s", s.root, remover)
	}
	s.requireLocalReleases("the removal of the root's label by the "+remover, s.local, nil)
	s.requireOutsideWork("after the removal of the root's label by the " + remover)
	s.report(s.outside[0])
	t.Logf("done after %s", time.Since(began))
}

func TestALabelRemovalByAnyOtherCallerIsRefusedAndChangesNothing(t *testing.T) {
	t.Parallel()
	began := time.Now()
	s := newTreeStopTree(t, treeStopShape{task: true, noGrandchild: true})
	r := s.r
	other := "OX" + strings.ToUpper(randomSuffix(t)[:6])
	r.person(http.MethodPost, "/api/v2/projects", map[string]string{"key": other, "name": "Another project"}, http.StatusCreated, nil)
	otherController := "ses-controller-" + randomSuffix(t)[:6]
	s.publishController(other, otherController)
	testwait.Eventually(t, "the tree's launches to settle", func() bool {
		launched := len(s.r.rt.CallsOf("Spawn")) + len(s.r.rt.CallsOf("Resume"))
		time.Sleep(3 * time.Second)
		return len(s.r.rt.CallsOf("Spawn"))+len(s.r.rt.CallsOf("Resume")) == launched
	})
	before := s.snapshot()
	for _, caller := range []struct {
		name string
		as   treeStopCaller
	}{
		{"the root's architect", treeStopSession(t, s.architect.session, r.cfg.Project, false)},
		{"the root's bound worker", treeStopSession(t, s.worker.session, r.cfg.Project, false)},
		{"another project's controller", treeStopSession(t, otherController, other, false)},
	} {
		status, body := caller.as.call(t, r.dispatch.base, http.MethodPatch, "/api/v1/issues/"+s.root, map[string]any{"labels": []string{}})
		if status != http.StatusForbidden {
			t.Errorf("the removal of %s's legion label by %s = %d %s, want 403", s.root, caller.name, status, body)
		}
		if after := s.snapshot(); after != before {
			t.Errorf("the refused removal by %s changed the tree:\n%s\nwant\n%s", caller.name, after, before)
		}
	}
	t.Logf("done after %s", time.Since(began))
}

func (s *treeStopTree) snapshot() string {
	t := s.t
	t.Helper()
	var b strings.Builder
	fmt.Fprintf(&b, "labels %v\n", s.labels(s.root))
	for _, issue := range []string{s.root, s.child} {
		view := readTypedPlan(t, s.client, issue)
		for _, slot := range view.Tasks {
			fmt.Fprintf(&b, "%s task %s attempt %s cancelled %t\n", issue, slot.ID, slot.Attempt, slot.Cancelled)
		}
	}
	for _, call := range s.r.rt.Calls() {
		switch call.Method {
		case "Spawn", "Resume":
			fmt.Fprintf(&b, "%s %s on %s\n", call.Method, call.Spec.Claim, call.Spec.Issue)
		case "Stop":
			fmt.Fprintf(&b, "Stop %s\n", call.Locator.Claim)
		case "Release":
			fmt.Fprintf(&b, "Release %s\n", call.Released.Claim)
		}
	}
	agents := append([]*stepClaimant(nil), s.local...)
	for _, o := range s.outside {
		agents = append(agents, o.worker)
	}
	for _, agent := range agents {
		held := s.r.d.claim(agent.token)
		fmt.Fprintf(&b, "%s %s generation %d session %s\n", agent.token, held.State, held.Generation, held.Session)
	}
	return b.String()
}
