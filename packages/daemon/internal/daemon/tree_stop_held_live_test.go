package daemon

import (
	"context"
	"encoding/json"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/runtime/fake"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

type treeStopGate struct {
	mu    sync.Mutex
	armed map[string]chan struct{}
	seen  map[string]int64
	rows  map[int64]bool
}

func (g *treeStopGate) launch(ctx context.Context, c supervise.Claim) error {
	key := string(c.Token)
	g.mu.Lock()
	held := g.armed[key]
	if held != nil {
		if _, ok := g.seen[key]; !ok {
			g.seen[key] = c.LastStartRow
		}
	}
	g.mu.Unlock()
	if held != nil {
		select {
		case <-held:
		case <-ctx.Done():
		}
	}
	return nil
}

func (g *treeStopGate) holdsRow(row record.OutboxRow) bool {
	g.mu.Lock()
	defer g.mu.Unlock()
	return g.rows[row.ID]
}

func (g *treeStopGate) keepRow(id int64) func() {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.rows[id] = true
	return func() {
		g.mu.Lock()
		defer g.mu.Unlock()
		delete(g.rows, id)
	}
}

func (g *treeStopGate) arm(token claim.Token) func() {
	g.mu.Lock()
	defer g.mu.Unlock()
	held := make(chan struct{})
	g.armed[string(token)] = held
	return sync.OnceFunc(func() {
		g.mu.Lock()
		if g.armed[string(token)] == held {
			delete(g.armed, string(token))
		}
		g.mu.Unlock()
		close(held)
	})
}

func (g *treeStopGate) reached(t *testing.T, token claim.Token) int64 {
	t.Helper()
	var row int64
	testwait.Eventually(t, "the held launch of "+string(token)+" at its final check", func() bool {
		g.mu.Lock()
		defer g.mu.Unlock()
		var ok bool
		row, ok = g.seen[string(token)]
		return ok
	})
	return row
}

type treeStopHeld struct {
	name    string
	issue   string
	token   claim.Token
	row     int64
	agent   *stepClaimant
	release func()
	pauses  []record.OutboxKind
}

type treeStopHolds struct {
	s       *treeStopTree
	gate    *treeStopGate
	actions map[string]*treeStopHeld
}

const (
	treeStopHeldWake      = "wait wake"
	treeStopHeldRetry     = "retry"
	treeStopHeldStart     = "queued start"
	treeStopHeldFirstWork = "first work"
)

func newTreeStopHolds(t *testing.T) *treeStopHolds {
	t.Helper()
	gate := &treeStopGate{armed: map[string]chan struct{}{}, seen: map[string]int64{}, rows: map[int64]bool{}}
	s := newTreeStopTree(t, treeStopShape{noGrandchild: true, conns: 12}, func(o *overrides) {
		o.checkLaunch = gate.launch
		held := o.holdOutbox
		o.holdOutbox = func(row record.OutboxRow) bool { return gate.holdsRow(row) || held != nil && held(row) }
	})
	return &treeStopHolds{s: s, gate: gate, actions: map[string]*treeStopHeld{}}
}

func (h *treeStopHolds) rowOf(issue string, kind record.OutboxKind, where string) int64 {
	r, t := h.s.r, h.s.t
	t.Helper()
	var row int64
	testwait.Eventually(t, "the "+string(kind)+" row of "+issue+" where "+where, func() bool {
		return r.st.Pool().QueryRow(t.Context(), `select id from outbox where issue = $1 and kind = $2 and `+where+` order by id desc limit 1`,
			issue, string(kind)).Scan(&row) == nil
	})
	return row
}

func (h *treeStopHolds) holdFirstWork(pauseCleanup bool) *treeStopHeld {
	s, r := h.s, h.s.r
	var paused createdIssue
	r.person(http.MethodPost, "/api/v1/issues", map[string]string{"project": r.cfg.Project, "title": "A grandchild paused before its first work", "parent": s.child}, http.StatusCreated, &paused)
	r.heldOutbox.hold(paused.Key, record.OutboxKindNotice)
	r.person(http.MethodPatch, "/api/v1/issues/"+paused.Key, map[string]any{"status": "todo", "labels": []string{"legion"}}, http.StatusOK, nil)
	token := r.tokenOf(paused.Key, claim.RoleArchitect)
	agent := r.launched(token, paused.Key, claim.RoleArchitect, false)
	row := h.rowOf(paused.Key, record.OutboxKindNotice, `payload->>'kind' = 'catch-up'`)
	a := &treeStopHeld{name: treeStopHeldFirstWork, issue: paused.Key, token: token, row: row, agent: agent, release: func() { r.heldOutbox.releaseRow(row) }}
	if pauseCleanup {
		a.pauses = []record.OutboxKind{record.OutboxKindSupervise, record.OutboxKindClaimRelease, record.OutboxKindIssueSuspend}
		for _, kind := range a.pauses {
			r.heldOutbox.hold(paused.Key, kind)
		}
	}
	h.actions[a.name] = a
	return a
}

func (h *treeStopHolds) holdWake(pauseCleanup bool) *treeStopHeld {
	s, r, t := h.s, h.s.r, h.s.t
	child := s.local[1]
	owner := treeStopSession(t, child.session, r.cfg.Project, false)
	status, raw := owner.call(t, r.dispatch.base, http.MethodPost, "/api/v2/issues/"+s.child+"/asks", map[string]any{"question": "Which release ships first?"})
	var opened struct {
		ID string `json:"id"`
	}
	if status != http.StatusCreated || json.Unmarshal(raw, &opened) != nil || opened.ID == "" {
		t.Fatalf("open an ask on %s = %d %s", s.child, status, raw)
	}
	var view dispatch.WorkflowSnapshot
	if err := r.personRead("/api/v2/issues/"+s.child+"/workflow", &view); err != nil || view.People == nil {
		t.Fatalf("read the people of %s: %v", s.child, err)
	}
	var revision int64
	for _, ask := range view.People.Asks {
		if ask.ID == opened.ID {
			revision = ask.Revision
		}
	}
	status, raw = owner.call(t, r.dispatch.base, http.MethodPut, "/api/v2/issues/"+s.child+"/workflow/waits/"+uuid.NewString(),
		map[string]any{"ask_id": opened.ID, "ask_revision": revision, "deadline": time.Now().UTC().Add(time.Hour).Truncate(time.Microsecond)})
	if status != http.StatusOK {
		t.Fatalf("declare the wait of %s = %d %s", s.child, status, raw)
	}
	r.heldOutbox.hold(s.child, record.OutboxKindSupervise)
	r.person(http.MethodPut, "/api/v2/asks/"+opened.ID+"/state", map[string]any{"state": "answered", "text": "The first one.", "expected_edited_at": nil}, http.StatusOK, nil)
	row := h.rowOf(s.child, record.OutboxKindSupervise, `coalesce(payload->>'waitId', '') <> ''`)
	free := h.gate.keepRow(row)
	a := &treeStopHeld{name: treeStopHeldWake, issue: s.child, token: child.token, row: row, agent: child, release: func() {
		free()
		r.heldOutbox.releaseRow(row)
	}}
	if pauseCleanup {
		a.pauses = []record.OutboxKind{record.OutboxKindSupervise}
	} else {
		r.heldOutbox.releaseKind(s.child, record.OutboxKindSupervise)
	}
	h.actions[a.name] = a
	return a
}

func (h *treeStopHolds) holdRetry() *treeStopHeld {
	r, t := h.s.r, h.s.t
	second, architect := r.childAtWork(h.s.root, "A second child whose process dies")
	release := h.gate.arm(architect.token)
	r.rt.ScriptProbeOf(architect.token, fake.ProbeResult{Kind: runtime.Gone})
	architect.closeConn()
	row := h.gate.reached(t, architect.token)
	a := &treeStopHeld{name: treeStopHeldRetry, issue: second, token: architect.token, row: row, release: release}
	h.actions[a.name] = a
	return a
}

func (h *treeStopHolds) holdStart() *treeStopHeld {
	s, r, t := h.s, h.s.r, h.s.t
	var first createdIssue
	r.person(http.MethodPost, "/api/v1/issues", map[string]string{"project": r.cfg.Project, "title": "A grandchild whose first start waits", "parent": s.child}, http.StatusCreated, &first)
	token := r.tokenOf(first.Key, claim.RoleArchitect)
	release := h.gate.arm(token)
	r.person(http.MethodPatch, "/api/v1/issues/"+first.Key, map[string]any{"status": "todo", "labels": []string{"legion"}}, http.StatusOK, nil)
	row := h.gate.reached(t, token)
	a := &treeStopHeld{name: treeStopHeldStart, issue: first.Key, token: token, row: row, release: release}
	h.actions[a.name] = a
	return a
}

func (h *treeStopHolds) stop() {
	s, r, t := h.s, h.s.r, h.s.t
	s.status(r, s.root, "backlog")
	testwait.Eventually(t, "the reserved cleanup of the tree of "+s.root, func() bool {
		var reserved bool
		err := r.st.Pool().QueryRow(t.Context(), `select coalesce(bool_or(cleanup_started and cleanup_confirmed_at is null), false) from tree_lifecycles where tree = $1`, s.root).Scan(&reserved)
		return err == nil && reserved
	})
	for _, a := range h.actions {
		testwait.Eventually(t, "the stop mark of "+string(a.token), func() bool {
			var mark int64
			err := r.st.Pool().QueryRow(t.Context(), `select coalesce(stopped_start_row, 0) from claims where token = $1`, string(a.token)).Scan(&mark)
			return err == nil && mark != 0
		})
	}
}

func (h *treeStopHolds) unpause() {
	for _, a := range h.actions {
		for _, kind := range a.pauses {
			h.s.r.heldOutbox.releaseKind(a.issue, kind)
		}
	}
}

func (h *treeStopHolds) rootStarted(from int) {
	s, t := h.s, h.s.t
	t.Helper()
	testwait.Eventually(t, "the root architect's start after its todo", func() bool { return len(s.started(s.architect, from)) > 0 })
}

func (h *treeStopHolds) linesSince(mark int, a *treeStopHeld) []string {
	var lines []string
	row := `"row":` + strconv.FormatInt(a.row, 10) + `,`
	for _, line := range strings.Split(h.s.r.logs.String()[mark:], "\n") {
		if strings.Contains(line, string(a.token)) || strings.Contains(line, row) {
			lines = append(lines, line)
		}
	}
	return lines
}

func (h *treeStopHolds) received(a *treeStopHeld) bool {
	key := "legion-outbox:" + strconv.FormatInt(a.row, 10)
	if a.name == treeStopHeldFirstWork {
		return slices.ContainsFunc(h.s.r.notices.acceptedOn("notifications.role."+string(a.token)), func(p listenerPublish) bool {
			return p.DedupeKey == key || strings.HasPrefix(p.DedupeKey, key+":")
		})
	}
	if a.agent == nil {
		return false
	}
	delivery := "outbox:" + strconv.FormatInt(a.row, 10)
	a.agent.mu.Lock()
	alone := slices.Contains(a.agent.alone, delivery)
	a.agent.mu.Unlock()
	if alone {
		return true
	}
	for {
		select {
		case p := <-a.agent.prompts:
			if p.DeliveryID == delivery {
				return true
			}
		default:
			return false
		}
	}
}

func (h *treeStopHolds) takesNothing(when string, a *treeStopHeld, mark int, refusals ...string) {
	r, t := h.s.r, h.s.t
	t.Helper()
	from := len(r.rt.Calls())
	if mark < 0 {
		mark = len(r.logs.String())
	}
	a.release()
	var refusal string
	testwait.Holds(20*time.Second, 100*time.Millisecond, func() bool {
		for _, line := range h.linesSince(mark, a) {
			if slices.ContainsFunc(refusals, func(want string) bool { return strings.Contains(line, want) }) {
				refusal = line
				return true
			}
		}
		return false
	})
	if refusal == "" {
		t.Errorf("%s the held %s of %s (row %d) reached no refusal: want a line with one of %q; its lines: %q",
			when, a.name, a.issue, a.row, refusals, h.linesSince(mark, a))
	} else {
		t.Logf("%s the held %s of %s was refused: %s", when, a.name, a.issue, refusal)
	}
	if testwait.Holds(2*time.Second, 100*time.Millisecond, func() bool { return len(launchesSince(r.rt, a.token, from)) != 0 || h.received(a) }) {
		t.Errorf("%s the held %s of %s took work: launches %+v, want no launch and no receipt", when, a.name, a.issue, launchesSince(r.rt, a.token, from))
	}
}

func (h *treeStopHolds) takesWork(when string, a *treeStopHeld) {
	t := h.s.t
	t.Helper()
	a.release()
	if !testwait.Holds(20*time.Second, 100*time.Millisecond, func() bool { return h.received(a) }) {
		t.Errorf("%s the held %s of %s (row %d) never reached its agent; its lines: %q", when, a.name, a.issue, a.row, h.linesSince(0, a))
	}
}

const (
	treeStopFence     = "outbox start at or before its claim's stop"
	treeStopReserved  = "tree cleanup is reserved"
	treeStopTreeLeft  = "was opened again since the claim joined it"
	treeStopOutOfWork = "outbox catch-up finished undelivered: its issue is out of the workflow"
)

func TestAHeldStartWakeRetryOrFirstWorkTakesNothingAfterATreeStop(t *testing.T) {
	t.Parallel()
	h := newTreeStopHolds(t)
	start, work, retry, wake := h.holdStart(), h.holdFirstWork(true), h.holdRetry(), h.holdWake(true)
	h.stop()
	h.takesNothing("after the stop", wake, -1, treeStopFence)
	h.takesNothing("after the stop", retry, -1, treeStopReserved)
	h.takesNothing("after the stop", start, -1, treeStopReserved)
	h.takesNothing("after the stop", work, -1, treeStopOutOfWork)
}

func TestAHeldStartWakeRetryOrFirstWorkTakesNothingAcrossADaemonRestart(t *testing.T) {
	t.Parallel()
	h := newTreeStopHolds(t)
	start, work, retry, wake := h.holdStart(), h.holdFirstWork(true), h.holdRetry(), h.holdWake(true)
	r := h.s.r
	h.stop()
	mark := len(r.logs.String())
	r.d.stop()
	r.reboot()
	h.takesNothing("after the restart", wake, mark, treeStopFence)
	h.takesNothing("after the restart", retry, mark, treeStopReserved)
	h.takesNothing("after the restart", start, mark, treeStopFence)
	h.takesNothing("after the restart", work, mark, treeStopOutOfWork)
	h.unpause()
	from := len(r.rt.Calls())
	h.s.status(r, h.s.root, "todo")
	h.rootStarted(from)
	for _, a := range []*treeStopHeld{wake, retry, start, work} {
		if launches := launchesSince(r.rt, a.token, 0); len(launches) != 0 {
			t.Errorf("after the restart and the root's resume the held %s of %s started %+v, want nothing started", a.name, a.issue, launches)
		}
	}
}

func TestAHeldStartWakeRetryOrFirstWorkTakesNothingAfterOnlyTheRootResumes(t *testing.T) {
	t.Parallel()
	h := newTreeStopHolds(t)
	start, work, retry, wake := h.holdStart(), h.holdFirstWork(false), h.holdRetry(), h.holdWake(false)
	r := h.s.r
	h.stop()
	from := len(r.rt.Calls())
	h.s.status(r, h.s.root, "todo")
	h.takesNothing("after the root's resume was asked", retry, -1, treeStopReserved)
	h.rootStarted(from)
	h.takesNothing("after only the root's resume", wake, -1, treeStopFence)
	h.takesNothing("after only the root's resume", start, -1, treeStopTreeLeft)
	h.takesNothing("after only the root's resume", work, -1, treeStopOutOfWork)
	for _, a := range []*treeStopHeld{wake, retry, start, work} {
		if launches := launchesSince(r.rt, a.token, from); len(launches) != 0 {
			t.Errorf("after only the root's resume the held %s of %s started %+v, want nothing started", a.name, a.issue, launches)
		}
	}
}

func TestAHeldWaitWakeWithoutAStopReachesItsAgent(t *testing.T) {
	t.Parallel()
	t.Run("control", func(t *testing.T) {
		h := newTreeStopHolds(t)
		h.takesWork("without a stop", h.holdWake(false))
	})
}

func TestAHeldFirstWorkAcrossADaemonRestartWithoutAStopReachesItsAgent(t *testing.T) {
	t.Parallel()
	t.Run("control", func(t *testing.T) {
		h := newTreeStopHolds(t)
		work := h.holdFirstWork(false)
		h.s.r.d.stop()
		h.s.r.reboot()
		h.takesWork("across a restart without a stop", work)
	})
}
