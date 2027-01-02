package daemon

import (
	"encoding/json"
	"net/http"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/runtime/fake"
	"github.com/sjawhar/legion/daemon/internal/shimwire"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

const boundariesStopWait = 20 * time.Second

type boundariesHeldStart struct {
	mu    sync.Mutex
	issue string
	row   *record.OutboxRow
	let   bool
}

func (h *boundariesHeldStart) holds(row record.OutboxRow) bool {
	if row.Issue != h.issue || row.Kind != record.OutboxKindSupervise {
		return false
	}
	var payload record.SuperviseRequest
	if json.Unmarshal(row.Payload, &payload) != nil || payload.Op != "start" || payload.Role != claim.RoleArchitect {
		return false
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.row == nil {
		h.row = &row
	}
	return h.row.ID == row.ID && !h.let
}

func (h *boundariesHeldStart) held() (record.OutboxRow, bool) {
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.row == nil {
		return record.OutboxRow{}, false
	}
	return *h.row, true
}

func (h *boundariesHeldStart) release() {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.let = true
}

type boundariesEvidence struct {
	attempt     string
	task        string
	launch      uint64
	session     string
	sessionFile string
	saved       store.SavedTaskLaunch
	steps       []string
}

func (s *boundariesRun) parkTheRootUnderAWorkingChild(t *testing.T) {
	r := s.r
	planned := s.worker != nil
	from := s.unparkChild(t)
	if !planned {
		architect := s.childArchitect(t, from, true)
		if status, body := r.d.request(http.MethodPost, "/legion/v1/tasks/take", api.TaskTakeRequest{
			GrantID: architect.grant(), Issue: s.child, Task: "@plan"}, false); status != http.StatusOK {
			t.Fatalf("the child's architect takes the child's plan task = %d %s, want 200", status, body)
		}
		plan := r.documentOf(s.child, "tasks.md", ":::plan_task{#a role=\"implementer\" merges=\"false\"}\nMake the child's change.\n:::\n")
		if status, body := r.d.request(http.MethodPost, "/legion/v1/plans/register", api.PlanRegisterRequest{
			GrantID: architect.grant(), Issue: s.child, ArtifactID: plan, Version: 1}, false); status != http.StatusOK {
			t.Fatalf("the child's architect registers the child's plan = %d %s, want 200", status, body)
		}
	}
	worker, identity := s.childTaskTurn(t)
	if planned {
		s.childArchitect(t, from, false)
	}
	s.worker = worker
	before := s.childEvidence(t, worker, identity)

	var sibling createdIssue
	if status, answer := s.person(t, http.MethodPost, "/api/v1/issues", map[string]any{"project": s.project, "title": "A second child queued under the root", "parent": s.root}); status != http.StatusCreated || json.Unmarshal(answer, &sibling) != nil {
		t.Fatalf("the person's new child of %s = %d %s, want 201", s.root, status, answerNote(answer))
	}
	hold := &boundariesHeldStart{issue: sibling.Key}
	holdRow := hold.holds
	s.holdRow.Store(&holdRow)
	defer s.holdRow.Store(nil)
	if status, answer := s.person(t, http.MethodPatch, "/api/v1/issues/"+sibling.Key, map[string]any{"status": "todo", "labels": []string{"legion"}}); status != http.StatusOK {
		t.Fatalf("the person's todo of %s = %d %s, want 200", sibling.Key, status, answerNote(answer))
	}
	testwait.WithinPolling(t, boundariesStopWait, 100*time.Millisecond, "the first start of the second child's architect queued and held", func() bool {
		_, held := hold.held()
		return held
	})
	heldRow, _ := hold.held()
	queued := r.tokenOf(sibling.Key, claim.RoleArchitect)
	if launches := launchesSince(r.rt, queued, 0); len(launches) != 0 {
		t.Fatalf("the second child's architect %s launched %+v before the root's backlog, want its first start still queued in row %d", queued, launches, heldRow.ID)
	}

	moved := len(r.rt.Calls())
	if status, answer := s.person(t, http.MethodPatch, "/api/v1/issues/"+s.root, map[string]any{"status": "backlog"}); status != http.StatusOK {
		t.Fatalf("the person's move of %s to backlog = %d %s, want 200", s.root, status, answerNote(answer))
	}
	if !testwait.Holds(boundariesStopWait, 100*time.Millisecond, func() bool {
		stops, releases := processEnds(r.rt, worker.token)
		return stops+releases > 0
	}) {
		kept, _, err := r.st.ReadClaim(t.Context(), worker.token)
		t.Fatalf("the launcher left the child's working agent %s running %s after the person moved %s to backlog: its claim is %s on %q with process %+v (%v)",
			worker.token, boundariesStopWait, s.root, kept.State, kept.Session, kept.Locator, err)
	}
	var ended supervise.Claim
	testwait.WithinPolling(t, boundariesStopWait, 100*time.Millisecond, "the ended worker's claim to settle queued", func() bool {
		var err error
		ended, _, err = r.st.ReadClaim(t.Context(), worker.token)
		return err == nil && ended.State == supervise.StateQueued
	})
	stops, releases := processEnds(r.rt, worker.token)
	t.Logf("the child's worker %s ended after the root's backlog: %d stops, %d releases, ended work %+v", worker.token, stops, releases, ended.EndedWork)
	if stops+releases != 1 || ended.Locator != nil || ended.Session != worker.session || ended.SessionFile != before.sessionFile || !ended.EndedWork.Turn {
		t.Fatalf("the child's worker %s after the root's backlog: %d stops and %d releases, claim %s on %q (%q) with process %+v and ended work %+v; want one end, no process, its session %q (%q) kept and its turn cut",
			worker.token, stops, releases, ended.State, ended.Session, ended.SessionFile, ended.Locator, ended.EndedWork, worker.session, before.sessionFile)
	}
	if after := s.childEvidence(t, worker, identity); !after.same(before) {
		t.Fatalf("the child's attempt, launch, session and steps after the root's backlog read %+v, want what they read before it: %+v", after, before)
	}

	hold.release()
	s.resumeTheRoot(t)
	var last string
	if !testwait.Holds(boundariesStopWait, 100*time.Millisecond, func() bool {
		var left bool
		if err := r.st.Pool().QueryRow(t.Context(), `select exists (select 1 from outbox where id = $1), coalesce((select last_error from outbox where id = $1), '')`, heldRow.ID).Scan(&left, &last); err != nil {
			t.Fatalf("read the held first start row %d: %v", heldRow.ID, err)
		}
		return !left
	}) {
		t.Fatalf("the first start of %s queued in row %d before the root's backlog is still queued %s after its release and the root's todo (last error %q), want it finished", queued, heldRow.ID, boundariesStopWait, last)
	}
	if launches := launchesSince(r.rt, queued, 0); len(launches) != 0 {
		t.Fatalf("the first start of %s, queued before the root's backlog, launched %+v after it; want it refused with no launch", queued, launches)
	}
	if launches := launchesSince(r.rt, worker.token, moved); len(launches) != 0 {
		t.Fatalf("the child's ended worker %s launched again %+v after the root's backlog, want it left ended", worker.token, launches)
	}
}

func (s *boundariesRun) resumeTheRoot(t *testing.T) {
	t.Helper()
	r := s.r
	from := len(r.rt.Calls())
	if status, answer := s.person(t, http.MethodPatch, "/api/v1/issues/"+s.root, map[string]any{"status": "todo"}); status != http.StatusOK {
		t.Fatalf("the person's todo of %s = %d %s, want 200", s.root, status, answerNote(answer))
	}
	var launches []fake.Call
	testwait.WithinPolling(t, boundariesStopWait, 100*time.Millisecond, "the root's architect launched again after its todo", func() bool {
		launches = launchesSince(r.rt, s.architect.token, from)
		return len(launches) != 0
	})
	s.architect.attach(launches[len(launches)-1].Spec)
}

func (e boundariesEvidence) same(o boundariesEvidence) bool {
	return e.attempt == o.attempt && e.task == o.task && e.launch == o.launch && e.session == o.session && e.sessionFile == o.sessionFile &&
		e.saved.TaskLaunch == o.saved.TaskLaunch && e.saved.Claim == o.saved.Claim && e.saved.Session == o.saved.Session && slices.Equal(e.steps, o.steps)
}

func (s *boundariesRun) unparkChild(t *testing.T) int {
	t.Helper()
	r := s.r
	var issue struct {
		Status string `json:"status"`
	}
	s.read(t, "/api/v1/issues/"+s.child, &issue)
	from := len(r.rt.Calls())
	for token, c := range r.claims {
		if c.issue == s.child && c.role != claim.RoleArchitect {
			r.ended[token] = true
		}
	}
	if issue.Status != "todo" && issue.Status != "in_progress" {
		if status, answer := s.person(t, http.MethodPatch, "/api/v1/issues/"+s.child, map[string]any{"status": "todo", "labels": []string{"legion"}}); status != http.StatusOK {
			t.Fatalf("the person's todo of %s = %d %s, want 200", s.child, status, answerNote(answer))
		}
	}
	return from
}

func (s *boundariesRun) childArchitect(t *testing.T, from int, wait bool) *stepClaimant {
	t.Helper()
	r := s.r
	token := r.tokenOf(s.child, claim.RoleArchitect)
	c, known := r.claims[token]
	launches := launchesSince(r.rt, token, from)
	switch {
	case !known && (wait || len(launches) != 0):
		return r.workerOf(s.child, claim.RoleArchitect)
	case !known:
		return nil
	case len(launches) != 0:
		c.attach(launches[len(launches)-1].Spec)
	}
	return c
}

func (s *boundariesRun) childTaskTurn(t *testing.T) (*stepClaimant, reportTaskIdentity) {
	t.Helper()
	r := s.r
	role := claim.RoleImplementer
	if s.worker != nil {
		role = s.worker.role
	}
	var worker *stepClaimant
	var brief shimwire.Prompt
	testwait.WithinPolling(t, boundariesStopWait, 100*time.Millisecond, "the brief of a task of the child", func() bool {
		r.attach(role)
		for token, c := range r.claims {
			if c.issue != s.child || c.role != role || r.ended[token] {
				continue
			}
			select {
			case p := <-c.prompts:
				worker, brief = c, p
				return true
			default:
			}
		}
		return false
	})
	var identity reportTaskIdentity
	testwait.WithinPolling(t, boundariesStopWait, 100*time.Millisecond, "Dispatch's launch of the child's task on "+worker.session, func() bool {
		for _, attempt := range readTypedPlan(t, s.client, s.child).Attempts {
			for _, launch := range attempt.Launches {
				if launch.Session == worker.session && launch.EndedAt == nil {
					identity.Run, identity.Launch = attempt.ID, launch.Number
				}
			}
		}
		return identity.Run != ""
	})
	if before, begun := worker.begunAt(brief); begun {
		worker.awaitTurn(brief, before)
	} else {
		worker.startTurn(brief)
	}
	t.Logf("the child's worker %s took %q in attempt %s launch %d", worker.token, strings.SplitN(brief.Message, "\n", 2)[0], identity.Run, identity.Launch)
	return worker, identity
}

func (s *boundariesRun) childEvidence(t *testing.T, worker *stepClaimant, identity reportTaskIdentity) boundariesEvidence {
	t.Helper()
	view := readTypedPlan(t, s.client, s.child)
	attempt := attestationAttempt(t, view, identity.Run)
	evidence := boundariesEvidence{attempt: attempt.ID, task: attempt.Definition.ID}
	for _, launch := range attempt.Launches {
		if launch.Number == identity.Launch {
			evidence.launch, evidence.session = launch.Number, launch.Session
		}
	}
	if evidence.launch == 0 || evidence.session != worker.session {
		t.Fatalf("Dispatch's attempt %s of %s holds launches %+v, want launch %d on the worker's session %q", attempt.ID, s.child, attempt.Launches, identity.Launch, worker.session)
	}
	slot := typedPlanSlot(t, view, attempt.Definition.ID)
	saved, found, err := s.r.st.LatestTaskLaunch(t.Context(), s.child, slot.Key, identity.Run)
	if err != nil || !found || saved.Launch != identity.Launch || saved.Session != worker.session {
		t.Fatalf("the daemon's launch of attempt %s of %s = %+v (found %t, %v), want launch %d on session %q", identity.Run, s.child, saved, found, err, identity.Launch, worker.session)
	}
	evidence.saved = saved
	held, _, err := s.r.st.ReadClaim(t.Context(), worker.token)
	if err != nil || held.SessionFile == "" {
		t.Fatalf("the claim of %s keeps session file %q (%v), want one", worker.token, held.SessionFile, err)
	}
	evidence.sessionFile = held.SessionFile
	read, err := s.r.readStepsOf(s.child)
	if err != nil {
		t.Fatalf("read the step records of %s: %v", s.child, err)
	}
	for _, task := range read.Tasks {
		for _, step := range task.Steps {
			if step.Session == worker.session {
				evidence.steps = append(evidence.steps, step.ID+" "+step.Task+" "+step.Kind+" "+step.Role)
			}
		}
	}
	if len(evidence.steps) == 0 {
		t.Fatalf("Dispatch records no step of %s on the worker's session %q: %+v", s.child, worker.session, read.Tasks)
	}
	return evidence
}
