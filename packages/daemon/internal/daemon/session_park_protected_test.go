package daemon

import (
	"encoding/json"
	"fmt"
	"maps"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

const (
	protectedParkOrdinary    = "ses-protected-ordinary"
	protectedParkControllerA = "ses-protected-controller-a"
	protectedParkControllerB = "ses-protected-controller-b"
	protectedParkNotices     = "notifications.dispatch.issue."
)

type protectedParkRig struct {
	*admittedParkRig
}

type protectedParkIssue struct {
	Status  string   `json:"status"`
	LastSeq int64    `json:"last_seq"`
	Labels  []string `json:"labels"`
}

type protectedParkSnapshot struct {
	issues   map[string]protectedParkIssue
	rows     map[string]admittedParkRow
	seen     map[string]int
	launches map[string]map[string]int
	notices  map[string]uint64
	workers  []admittedParkWorker
}

type protectedParkHolders struct {
	Seq   int64  `json:"seq"`
	Type  string `json:"type"`
	Actor struct {
		Kind   string `json:"kind"`
		ID     string `json:"id"`
		Proven bool   `json:"proven"`
	} `json:"actor"`
	Payload struct {
		Holders []dispatch.RoleHolder `json:"holders"`
	} `json:"payload"`
}

// TestAProtectedProjectRefusesEachUnauthorizedStopAndKeepsEachLawfulOne runs a fresh project with both
// of Dispatch's gates on: proven_sessions, and the project listed in
// DISPATCH_PARENT_STATUS_RULE_PROJECTS. Dispatch refuses the ordinary session's park
// that the compatibility trial accepts, the architect's deferral of its child to icebox and triage, an
// architect's park of a child it does not manage and a worker's removal of the legion label, and no
// refusal stops anything. The lawful stops act: the managing parent's park ends its active child's
// local work and leaves the child one resume, the parent cannot undo a person's or the controller's
// stop, the controller's park keeps the authority Dispatch committed it with though the controller
// changes before the daemon reads it, and a stopped root resumes only on a person's todo, its child
// only on its own.
func TestAProtectedProjectRefusesEachUnauthorizedStopAndKeepsEachLawfulOne(t *testing.T) {
	t.Parallel()
	began := time.Now()
	p := newProtectedParkRig(t, "managed", "person", "controlled")
	managed, person, controlled := p.trees[0], p.trees[1], p.trees[2]
	p.step("both-gates-on", func(t *testing.T) { p.gates(t, managed) })
	p.step("ordinary-park-refused", func(t *testing.T) {
		p.worker(t, managed.child)
		read := p.issueRead(t, managed.root)
		if read.Status != "in_progress" {
			t.Fatalf("premise: Dispatch shows %s %s, want in_progress", managed.root, read.Status)
		}
		p.refused(t, managed, "the ordinary session "+protectedParkOrdinary+", which holds no controller, architect, daemon or person right",
			protectedParkOrdinary, managed.root, map[string]any{"status": "backlog", "expected_sequence": read.LastSeq}, "STATUS_WRITE_NOT_PERMITTED")
	})
	p.step("other-unauthorized-writes-refused", func(t *testing.T) {
		child := p.worker(t, managed.child)
		p.inFlight(t, managed.child)
		architect := p.architect(t, managed.root)
		for _, status := range []string{"icebox", "triage"} {
			p.refused(t, managed, managed.root+"'s managing architect "+architect, architect, managed.child,
				map[string]any{"status": status}, "STATUS_WRITE_NOT_PERMITTED")
		}
		other := p.architect(t, person.root)
		p.refused(t, managed, person.root+"'s architect "+other+", which does not manage "+managed.child, other, managed.child,
			map[string]any{"status": "backlog"}, "STATUS_WRITE_NOT_PERMITTED")
		worker := p.agents.role(child.issue, child.role).Session
		if worker == "" {
			t.Fatalf("premise: %s's %s worker process %d registered no session", child.issue, child.role, child.pid)
		}
		for _, key := range []string{managed.child, managed.root} {
			p.refused(t, managed, managed.child+"'s "+child.role+" worker "+worker, worker, key,
				map[string]any{"labels": []string{}}, "LEGION_LABEL_NOT_PERMITTED")
		}
	})
	p.step("managing-parent-parks-and-resumes-its-active-child", func(t *testing.T) { p.managingParkAndResume(t, managed) })
	p.step("parent-cannot-undo-a-persons-stop", func(t *testing.T) {
		p.parentCannotUndo(t, person, "the person smoke", "user:smoke", "", func(t *testing.T) (int, []byte) {
			return dispatchAnswerWith(t, p.board.base, http.MethodPatch, "/api/v1/issues/"+person.child,
				map[string]any{"status": "backlog"}, signedInAsThePerson)
		})
	})
	p.step("parent-cannot-undo-the-controllers-stop", func(t *testing.T) {
		p.controller(t, protectedParkControllerA)
		p.parentCannotUndo(t, controlled, "the controller "+protectedParkControllerA, record.StopActorController, "controller",
			func(t *testing.T) (int, []byte) {
				return p.provenWrite(t, protectedParkControllerA, http.MethodPatch, "/api/v1/issues/"+controlled.child,
					map[string]any{"status": "backlog"})
			})
	})
	p.step("withheld-controller-park-keeps-its-authority-at-commitment", func(t *testing.T) { p.withheldControllerPark(t, managed, controlled) })
	p.step("a-stopped-root-resumes-only-on-a-persons-todo", func(t *testing.T) { p.rootResume(t, managed) })
	t.Logf("wall time %s", time.Since(began))
}

// TestOnlyTheCurrentControllersParkKeepsAVerifyingChildStopped compares two parks of a child in
// verification, each in a fresh one-tree project: the current controller's park where both of
// Dispatch's gates are on, and an ordinary session's park, which Dispatch accepts only where both
// gates are off. The idle rig cannot reach verification through a real merge, so each trial writes the
// child's daemon record into verifying, with the issue's own state verifying and a pending close-wait
// check, as the checker-wait test does on its live rig. That record is the only seeded state: each park
// is a real write to Dispatch under the writer's own proven session. The controller's park keeps the
// verification, stopped and with its wait; the ordinary session's park ends it.
func TestOnlyTheCurrentControllersParkKeepsAVerifyingChildStopped(t *testing.T) {
	t.Parallel()
	began := time.Now()
	t.Run("the-current-controllers-park-in-a-protected-project", func(t *testing.T) {
		p := newProtectedParkRig(t, "verifying")
		tree := p.trees[0]
		p.gates(t, tree)
		p.controller(t, protectedParkControllerA)
		kept, entered := p.verifyingPark(t, tree, "the current controller "+protectedParkControllerA, protectedParkControllerA, "controller")
		if kept.Phase != phase.Verifying || kept.Status != "backlog" || !record.VerificationParked(kept) || kept.StoppedBy != tree.child ||
			kept.CloseWaitSince == nil || !kept.CloseWaitSince.Equal(entered) {
			t.Fatalf("after the current controller's park, %s stands in %s at %s, stopped by %q, with a close wait since %v; "+
				"want verifying at backlog, stopped by itself, with its wait since %s: the controller's park keeps the verification stopped",
				tree.child, kept.Phase, kept.Status, kept.StoppedBy, kept.CloseWaitSince, entered)
		}
	})
	t.Run("an-ordinary-sessions-accepted-park-in-a-compatibility-project", func(t *testing.T) {
		p := &protectedParkRig{newAdmittedParkRig(t, "verifying")}
		tree := p.trees[0]
		p.setting(t, false)
		ended, _ := p.verifyingPark(t, tree, "the ordinary session "+admittedParkProven, admittedParkProven, "")
		if ended.Phase != phase.Done || record.VerificationParked(ended) || ended.Status != "backlog" {
			t.Fatalf("after the ordinary session's accepted park, %s stands in %s at %s, stopped by %q, in the workflow %t; "+
				"want it out of verification, at done and backlog: only the controller's park keeps a verification stopped",
				tree.child, ended.Phase, ended.Status, ended.StoppedBy, record.InWorkflow(ended))
		}
	})
	t.Logf("wall time %s", time.Since(began))
}

func newProtectedParkRig(t *testing.T, names ...string) *protectedParkRig {
	t.Helper()
	return &protectedParkRig{newAdmittedParkRigWith(t, admittedParkOptions{
		afterProject: func(t *testing.T, board *scratchDispatch, project string) {
			dispatchCall(t, board.base, http.MethodPut, "/api/v1/projects/"+project+"/proven-sessions", nil, nil)
			board.stop()
			board.env = append(board.env, admittedParkRule+project)
			board.start()
		},
		tokenBroker: true,
	}, names...)}
}

func (p *protectedParkRig) gates(t *testing.T, tree admittedParkTree) {
	t.Helper()
	var projects []struct {
		Key            string `json:"key"`
		ProvenSessions bool   `json:"proven_sessions"`
	}
	dispatchCall(t, p.board.base, http.MethodGet, "/api/v1/projects", nil, &projects)
	rule := "unset"
	for _, entry := range p.board.command.Env {
		if value, ok := strings.CutPrefix(entry, admittedParkRule); ok {
			rule = value
		}
	}
	proven, listed := false, slices.Contains(strings.Split(rule, ","), p.cfg.Project)
	for _, project := range projects {
		if project.Key == p.cfg.Project {
			proven = project.ProvenSessions
		}
	}
	t.Logf("GET /api/v1/projects lists %s with proven_sessions %t; scratch Dispatch runs with %s%s", p.cfg.Project, proven, admittedParkRule, rule)
	if !proven || !listed {
		t.Fatalf("%s has proven_sessions %t and the parent status rule %q lists it %t, want both gates on", p.cfg.Project, proven, rule, listed)
	}
	architect := p.architect(t, tree.root)
	var published protectedParkHolders
	idleRigEventually(t, "an issue.role_holders_changed of "+tree.root+" naming its architect "+architect, func() bool {
		var events []protectedParkHolders
		dispatchCall(t, p.board.base, http.MethodGet, "/api/v1/issues/"+tree.root+"/events", nil, &events)
		for _, event := range slices.Backward(events) {
			if event.Type == "issue.role_holders_changed" && slices.ContainsFunc(event.Payload.Holders, func(h dispatch.RoleHolder) bool {
				return h.Role == string(claim.RoleArchitect) && h.Session == architect
			}) {
				published = event
				return true
			}
		}
		return false
	})
	daemon := dispatch.DaemonSession(p.cfg.Project)
	t.Logf("%s's issue.role_holders_changed at sequence %d names %s architect; its actor is %s %s, proven %t",
		tree.root, published.Seq, architect, published.Actor.Kind, published.Actor.ID, published.Actor.Proven)
	if published.Actor.Kind != "session" || published.Actor.ID != daemon || !published.Actor.Proven {
		t.Fatalf("the role holders of %s are published by %s %s, proven %t, want the daemon's proven session %s",
			tree.root, published.Actor.Kind, published.Actor.ID, published.Actor.Proven, daemon)
	}
}

func (p *protectedParkRig) managingParkAndResume(t *testing.T, tree admittedParkTree) {
	t.Helper()
	architect := p.architect(t, tree.root)
	child := p.worker(t, tree.child)
	p.inFlight(t, tree.child)
	roots := p.liveWorkers(tree.root)
	launched := p.launches(tree.child)
	status, answer := p.provenWrite(t, architect, http.MethodPatch, "/api/v1/issues/"+tree.child, map[string]any{"status": "backlog"})
	if status != http.StatusOK {
		t.Fatalf("the managing architect %s's park of its active child %s = %d %s, want 200", architect, tree.child, status, answerNote(answer))
	}
	park := p.committed(t, tree.child, "status")
	p.logEvent(t, tree.child, park)
	if park.actor() != "session:"+architect || !park.Actor.Proven || park.Payload.Status != "backlog" || park.Payload.StatusRole != "managing_parent" {
		t.Fatalf("premise: the park is %s proven %t to %s with status_role %q, want session:%s proven to backlog with status_role managing_parent",
			park.actor(), park.Actor.Proven, park.Payload.Status, park.Payload.StatusRole, architect)
	}
	p.taken(t, tree.child, park.Seq)
	p.exits(t, "the managing parent's park of "+tree.child, child)
	row, read := p.row(t, tree.child), readIssue(t, p.pool, tree.child)
	t.Logf("after the managing parent's park, the daemon records %s at %s, status %s, stop mark %+v", tree.child, read.Phase, read.Status, row)
	if record.InWorkflow(*read) || row.stoppedBy != "" && (row.stoppedBy != tree.child || row.stopActor != "session:"+architect || row.stopSeq != park.Seq) {
		t.Fatalf("after the managing parent's park, %s is in the workflow %t with stop mark %+v; want it out of the workflow, unmarked or marked by its own park at sequence %d with the managing parent's session %s as actor, so that the managing parent alone may resume it",
			tree.child, record.InWorkflow(*read), row, park.Seq, architect)
	}
	for _, worker := range roots {
		if runs, how := worker.runs(); !runs {
			t.Errorf("the park of %s ended its parent %s's %s worker process %d (%s); a park of a child does not stop its parent",
				tree.child, tree.root, worker.role, worker.pid, how)
		}
	}
	p.noLaunch(t, "after the managing parent's park", tree.child, launched)
	status, answer = p.provenWrite(t, architect, http.MethodPatch, "/api/v1/issues/"+tree.child, map[string]any{"status": "todo"})
	if status != http.StatusOK {
		t.Fatalf("the managing architect %s's resume of the child %s it parked = %d %s, want 200", architect, tree.child, status, answerNote(answer))
	}
	resume := p.committed(t, tree.child, "status")
	p.logEvent(t, tree.child, resume)
	if resume.actor() != "session:"+architect || resume.Payload.Status != "todo" {
		t.Fatalf("premise: the resume is %s to %s, want session:%s to todo", resume.actor(), resume.Payload.Status, architect)
	}
	p.taken(t, tree.child, resume.Seq)
	resumed := p.worker(t, tree.child)
	if resumed.pid == child.pid && resumed.started == child.started {
		t.Fatalf("after the resume, %s's working process is the parked process %d, want a new one", tree.child, child.pid)
	}
	t.Logf("the managing parent's resume started %s's %s worker process %d", tree.child, resumed.role, resumed.pid)
	p.oneLaunchEach(t, "after the managing parent's resume", tree.child, launched)
	status, answer = p.provenWrite(t, architect, http.MethodPatch, "/api/v1/issues/"+tree.child, map[string]any{"status": "todo"})
	t.Logf("a second todo of %s by its managing architect = %d %s", tree.child, status, answerNote(answer))
	p.oneLaunchEach(t, "after a second todo", tree.child, launched)
	if runs, how := resumed.runs(); !runs || p.row(t, tree.child).stoppedBy != "" {
		t.Fatalf("after a second todo, %s's resumed worker process %d is %s and its stop mark %+v, want it running and unmarked",
			tree.child, resumed.pid, how, p.row(t, tree.child))
	}
}

func (p *protectedParkRig) parentCannotUndo(t *testing.T, tree admittedParkTree, who, wantActor, wantRole string, write func(*testing.T) (int, []byte)) {
	t.Helper()
	architect := p.architect(t, tree.root)
	child := p.worker(t, tree.child)
	p.inFlight(t, tree.child)
	status, answer := write(t)
	if status != http.StatusOK {
		t.Fatalf("%s's park of %s = %d %s, want 200", who, tree.child, status, answerNote(answer))
	}
	stop := p.committed(t, tree.child, "status")
	p.logEvent(t, tree.child, stop)
	if stop.Payload.Status != "backlog" || (wantRole != "" && stop.Payload.StatusRole != wantRole) {
		t.Fatalf("premise: %s's park is %s to %s with status_role %q, want backlog with status_role %q", who, stop.actor(), stop.Payload.Status, stop.Payload.StatusRole, wantRole)
	}
	p.taken(t, tree.child, stop.Seq)
	p.exits(t, who+"'s park of "+tree.child, child)
	if row := p.row(t, tree.child); row.stoppedBy != tree.child || row.stopActor != wantActor || row.stopSeq != stop.Seq {
		t.Fatalf("after %s's park, %s's stop mark is %+v, want it stopped by itself at sequence %d with the actor %q", who, tree.child, row, stop.Seq, wantActor)
	}
	before := p.snapshot(t, tree, p.treeWorkers(tree))
	status, answer = p.provenWrite(t, architect, http.MethodPatch, "/api/v1/issues/"+tree.child, map[string]any{"status": "todo"})
	t.Logf("%s's managing architect %s: PATCH %s status todo = %d %s", tree.root, architect, tree.child, status, answerNote(answer))
	if status != http.StatusForbidden || refusalCode(answer) != "STATUS_WRITE_NOT_PERMITTED" {
		t.Errorf("the managing architect's todo of %s, which %s stopped, = %d %s, want 403 STATUS_WRITE_NOT_PERMITTED", tree.child, who, status, answerNote(answer))
	}
	p.kept(t, "after the managing architect's refused todo of "+tree.child, tree, before)
	p.quiet(t, "after the managing architect's refused todo of "+tree.child, tree, before)
}

func (p *protectedParkRig) withheldControllerPark(t *testing.T, tree, other admittedParkTree) {
	t.Helper()
	child := p.worker(t, tree.child)
	workers := append(p.liveWorkers(tree.root), child)
	read := p.issueRead(t, tree.root)
	if read.Status != "in_progress" {
		t.Fatalf("premise: Dispatch shows %s %s, want in_progress", tree.root, read.Status)
	}
	since := p.holdDispatch(t)
	status, answer := p.provenWrite(t, protectedParkControllerA, http.MethodPatch, "/api/v1/issues/"+tree.root,
		map[string]any{"status": "backlog", "expected_sequence": read.LastSeq})
	if status != http.StatusOK {
		t.Fatalf("the controller %s's park of %s = %d %s, want 200", protectedParkControllerA, tree.root, status, answerNote(answer))
	}
	park := p.committed(t, tree.root, "status")
	p.logEvent(t, tree.root, park)
	if park.actor() != "session:"+protectedParkControllerA || !park.Actor.Proven || park.Payload.Status != "backlog" || park.Payload.StatusRole != "controller" {
		t.Fatalf("premise: the park is %s proven %t to %s with status_role %q, want session:%s proven to backlog with status_role controller",
			park.actor(), park.Actor.Proven, park.Payload.Status, park.Payload.StatusRole, protectedParkControllerA)
	}
	p.withheld(t, tree, park.Seq, workers)
	p.controller(t, protectedParkControllerB)
	p.withheld(t, tree, park.Seq, workers)
	p.refused(t, other, "the former controller "+protectedParkControllerA, protectedParkControllerA, other.root,
		map[string]any{"status": "backlog"}, "STATUS_WRITE_NOT_PERMITTED")
	p.withheld(t, tree, park.Seq, workers)
	held := p.heldSince(t, since)
	p.transform(t, nil)
	p.deliver(t, held)
	t.Logf("held %d Dispatch issue events after stream message %d while the controller changed; delivered them in their stream order, and the daemon handled them",
		len(held), since)
	p.taken(t, tree.root, park.Seq)
	p.exits(t, "the controller's withheld park of "+tree.root, workers...)
	row, below := p.row(t, tree.root), p.row(t, tree.child)
	childSeen, rootSeen := p.stopsSeen(t, tree.child)[tree.root], p.stopsSeen(t, tree.root)[tree.root]
	t.Logf("after the release, %s's stop mark is %+v and %s's %+v; receipts by %s: %s %+v, %s %+v",
		tree.root, row, tree.child, below, tree.root, tree.root, rootSeen, tree.child, childSeen)
	if row.stoppedBy != tree.root || row.stopActor != record.StopActorController || row.stopSeq != park.Seq {
		t.Fatalf("%s's stop mark is %+v, want it stopped by itself at sequence %d with the actor %q: the authority Dispatch committed the park with, though %s is no longer the controller",
			tree.root, row, park.Seq, record.StopActorController, protectedParkControllerA)
	}
	if below.stoppedBy != tree.root || childSeen.BySeq != park.Seq || rootSeen.BySeq != park.Seq {
		t.Fatalf("%s is stopped by %q with receipt %d and %s's receipt is %d, want both by %s at sequence %d",
			tree.child, below.stoppedBy, childSeen.BySeq, tree.root, rootSeen.BySeq, tree.root, park.Seq)
	}
}

func (p *protectedParkRig) rootResume(t *testing.T, tree admittedParkTree) {
	t.Helper()
	if row := p.row(t, tree.root); row.stoppedBy != tree.root {
		t.Fatalf("premise: %s's stop mark is %+v, want it stopped by itself", tree.root, row)
	}
	rootLaunches, childLaunches := p.launches(tree.root), p.launches(tree.child)
	status, answer := p.provenWrite(t, protectedParkControllerB, http.MethodPatch, "/api/v1/issues/"+tree.root, map[string]any{"status": "todo"})
	t.Logf("the current controller %s: PATCH %s status todo = %d %s", protectedParkControllerB, tree.root, status, answerNote(answer))
	switch status {
	case http.StatusOK:
		todo := p.committed(t, tree.root, "status")
		p.logEvent(t, tree.root, todo)
		p.taken(t, tree.root, todo.Seq)
	case http.StatusForbidden:
	default:
		t.Fatalf("the controller's todo of the stopped root %s = %d %s, want 200 or 403", tree.root, status, answerNote(answer))
	}
	if testwait.Holds(admittedParkQuiet, idleRigPoll, func() bool {
		return p.row(t, tree.root).stoppedBy != tree.root || !maps.Equal(p.launches(tree.root), rootLaunches)
	}) {
		t.Fatalf("after the controller's todo, %s's stop mark is %+v and its role processes started %v times, was %v; a stopped root resumes only on a person's todo",
			tree.root, p.row(t, tree.root), p.launches(tree.root), rootLaunches)
	}
	if p.issueRead(t, tree.root).Status != "backlog" {
		p.personMove(t, tree.root, "backlog")
	}
	todo := p.personMove(t, tree.root, "todo")
	idleRigEventually(t, tree.root+" resumed by the person's todo at sequence "+fmt.Sprint(todo.Seq), func() bool {
		return p.row(t, tree.root).stoppedBy == "" && protectedParkLaunched(p.launches(tree.root), rootLaunches)
	})
	t.Logf("the person's todo resumed %s: stop mark %+v, role processes started %v times, was %v", tree.root, p.row(t, tree.root), p.launches(tree.root), rootLaunches)
	if testwait.Holds(admittedParkQuiet, idleRigPoll, func() bool {
		return p.row(t, tree.child).stoppedBy != tree.root || !maps.Equal(p.launches(tree.child), childLaunches)
	}) {
		t.Fatalf("after the person resumed %s, its child %s's stop mark is %+v and its role processes started %v times, was %v; want it stopped until its own resume",
			tree.root, tree.child, p.row(t, tree.child), p.launches(tree.child), childLaunches)
	}
	read := p.issueRead(t, tree.child)
	t.Logf("Dispatch shows %s %s; it stays stopped by %s after its parent's resume", tree.child, read.Status, tree.root)
	if read.Status == "todo" {
		p.personMove(t, tree.child, "backlog")
	}
	p.personMove(t, tree.child, "todo")
	idleRigEventually(t, tree.child+" resumed by its own todo", func() bool { return p.row(t, tree.child).stoppedBy == "" })
	worker := p.worker(t, tree.child)
	t.Logf("the person's todo of %s resumed it: its %s worker process %d", tree.child, worker.role, worker.pid)
}

func (p *protectedParkRig) verifyingPark(t *testing.T, tree admittedParkTree, who, session, wantRole string) (record.Issue, time.Time) {
	t.Helper()
	p.worker(t, tree.child)
	p.inFlight(t, tree.child)
	entered := p.verifying(t, tree.child)
	if testwait.Holds(admittedParkQuiet, idleRigPoll, func() bool { return readIssue(t, p.pool, tree.child).Phase != phase.Verifying }) {
		moved := readIssue(t, p.pool, tree.child)
		t.Fatalf("inconclusive: within %s of the seed and before any park, the daemon moved %s from verifying to %s at %s (Dispatch status %s); the trial needs the child in verifying when the park commits",
			admittedParkQuiet, tree.child, moved.Phase, moved.Status, moved.DispatchStatus)
	}
	before := readIssue(t, p.pool, tree.child)
	t.Logf("before the park, the daemon still records %s in %s at %s, Dispatch status %s, sequence %d, %s after the seed",
		tree.child, before.Phase, before.Status, before.DispatchStatus, before.LastDispatchSeq, admittedParkQuiet)
	read := p.issueRead(t, tree.child)
	workers, launched := p.liveWorkers(tree.child), p.launches(tree.child)
	status, answer := p.provenWrite(t, session, http.MethodPatch, "/api/v1/issues/"+tree.child,
		map[string]any{"status": "backlog", "expected_sequence": read.LastSeq})
	t.Logf("%s, on a broker token of its own session with proof of possession: PATCH %s from %s to backlog at expected sequence %d = %d %s",
		who, tree.child, read.Status, read.LastSeq, status, answerNote(answer))
	if status != http.StatusOK {
		t.Fatalf("%s's park of the verifying child %s = %d %s, want 200", who, tree.child, status, answerNote(answer))
	}
	park := p.committed(t, tree.child, "status")
	p.logEvent(t, tree.child, park)
	if park.actor() != "session:"+session || !park.Actor.Proven || park.Payload.Status != "backlog" || park.Payload.StatusRole != wantRole {
		t.Fatalf("premise: the park is %s proven %t to %s with status_role %q, want session:%s proven to backlog with status_role %q",
			park.actor(), park.Actor.Proven, park.Payload.Status, park.Payload.StatusRole, session, wantRole)
	}
	p.taken(t, tree.child, park.Seq)
	p.exits(t, who+"'s park of the verifying child "+tree.child, workers...)
	got := readIssue(t, p.pool, tree.child)
	t.Logf("after %s's park at sequence %d, the daemon records %s in %s at %s, stopped by %q, stop mark %+v, close wait since %v, in the workflow %t; %d worker processes ran before the park and none runs",
		who, park.Seq, tree.child, got.Phase, got.Status, got.StoppedBy, p.row(t, tree.child), got.CloseWaitSince, record.InWorkflow(*got), len(workers))
	p.noLaunch(t, "after "+who+"'s park of the verifying child", tree.child, launched)
	if after := readIssue(t, p.pool, tree.child); after.Phase != got.Phase || after.Status != got.Status || after.StoppedBy != got.StoppedBy {
		t.Fatalf("within %s of %s's park, %s moved from %s at %s stopped by %q to %s at %s stopped by %q",
			admittedParkQuiet, who, tree.child, got.Phase, got.Status, got.StoppedBy, after.Phase, after.Status, after.StoppedBy)
	}
	return *got, entered
}

func (p *protectedParkRig) verifying(t *testing.T, key string) time.Time {
	t.Helper()
	read := readIssue(t, p.pool, key)
	entered := time.Now().Add(-time.Minute).UTC().Truncate(time.Microsecond)
	wait, err := json.Marshal(record.StoredWait{Entered: entered, EnteredGeneration: read.Generation,
		Checks: []record.WaitCheck{{ID: "c-" + key, When: "merge", Answer: "no result", Since: entered}}})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := p.pool.Exec(t.Context(), `update issues set phase = $2, status = $3, close_wait_since = $4, close_wait = $5, issue_state = $6 where key = $1`,
		key, string(phase.Verifying), "testing", entered, wait, string(record.IssueVerifying)); err != nil {
		t.Fatalf("write %s's daemon record into verifying: %v", key, err)
	}
	got := readIssue(t, p.pool, key)
	t.Logf("seeded: %s's daemon record, which stood in %s at %s with issue state %q, now stands in %s at %s with issue state %q and a close wait since %s on check c-%s, generation %d; Dispatch shows %s",
		key, read.Phase, read.Status, read.OwnState, got.Phase, got.Status, got.OwnState, entered.Format(time.RFC3339Nano), key, got.Generation, p.issueRead(t, key).Status)
	if got.Phase != phase.Verifying || got.Status != "testing" || got.OwnState != record.IssueVerifying || got.CloseWaitSince == nil || !got.CloseWaitSince.Equal(entered) {
		t.Fatalf("premise: %s's daemon record stands in %s at %s with issue state %q and a close wait since %v, want verifying at testing, issue state verifying, since %s",
			key, got.Phase, got.Status, got.OwnState, got.CloseWaitSince, entered)
	}
	return entered
}

func (p *protectedParkRig) personMove(t *testing.T, key, status string) admittedParkEvent {
	t.Helper()
	code, answer := dispatchAnswerWith(t, p.board.base, http.MethodPatch, "/api/v1/issues/"+key, map[string]any{"status": status}, signedInAsThePerson)
	if code != http.StatusOK {
		t.Fatalf("the person's move of %s to %s = %d %s, want 200", key, status, code, answerNote(answer))
	}
	event := p.committed(t, key, "status")
	p.logEvent(t, key, event)
	if event.Actor.Kind != "user" || event.Payload.Status != status {
		t.Fatalf("premise: the person's move is %s to %s, want a user's move to %s", event.actor(), event.Payload.Status, status)
	}
	p.taken(t, key, event.Seq)
	return event
}

func (p *protectedParkRig) refused(t *testing.T, tree admittedParkTree, who, session, key string, body map[string]any, code string) {
	t.Helper()
	before := p.snapshot(t, tree, p.treeWorkers(tree))
	status, answer := p.provenWrite(t, session, http.MethodPatch, "/api/v1/issues/"+key, body)
	t.Logf("%s, on a broker token of its own session with proof of possession: PATCH %s %v = %d %s", who, key, body, status, answerNote(answer))
	if status != http.StatusForbidden || refusalCode(answer) != code {
		t.Errorf("%s's PATCH %s %v = %d %s, want 403 %s", who, key, body, status, answerNote(answer), code)
	}
	p.kept(t, "after "+who+"'s refused PATCH "+key, tree, before)
	p.quiet(t, "after "+who+"'s refused PATCH "+key, tree, before)
}

func (p *protectedParkRig) snapshot(t *testing.T, tree admittedParkTree, workers []admittedParkWorker) protectedParkSnapshot {
	t.Helper()
	s := protectedParkSnapshot{issues: map[string]protectedParkIssue{}, rows: map[string]admittedParkRow{}, seen: map[string]int{},
		launches: map[string]map[string]int{}, workers: workers}
	for _, key := range []string{tree.root, tree.child} {
		s.issues[key] = p.issueRead(t, key)
		s.rows[key] = p.row(t, key)
		s.seen[key] = len(p.stopsSeen(t, key))
		s.launches[key] = p.launches(key)
	}
	s.notices = p.notices(t, tree.root, tree.child)
	return s
}

func (p *protectedParkRig) differences(t *testing.T, tree admittedParkTree, before protectedParkSnapshot) []string {
	t.Helper()
	after := p.snapshot(t, tree, before.workers)
	var changed []string
	for _, key := range []string{tree.root, tree.child} {
		was, now := before.issues[key], after.issues[key]
		if now.Status != was.Status || now.LastSeq != was.LastSeq || !slices.Equal(now.Labels, was.Labels) {
			changed = append(changed, fmt.Sprintf("Dispatch shows %s %s at sequence %d with labels %v, was %s at %d with %v",
				key, now.Status, now.LastSeq, now.Labels, was.Status, was.LastSeq, was.Labels))
		}
		if after.rows[key] != before.rows[key] || after.seen[key] != before.seen[key] {
			changed = append(changed, fmt.Sprintf("the daemon's stop mark of %s is %+v with %d receipts, was %+v with %d",
				key, after.rows[key], after.seen[key], before.rows[key], before.seen[key]))
		}
		if !maps.Equal(after.launches[key], before.launches[key]) {
			changed = append(changed, fmt.Sprintf("%s's role processes started %v times, was %v", key, after.launches[key], before.launches[key]))
		}
	}
	if !maps.Equal(after.notices, before.notices) {
		changed = append(changed, fmt.Sprintf("the notification stream holds %v of the tree's issues, was %v", after.notices, before.notices))
	}
	for _, worker := range before.workers {
		if runs, how := worker.runs(); !runs {
			changed = append(changed, fmt.Sprintf("%s's %s worker process %d is %s", worker.issue, worker.role, worker.pid, how))
		}
	}
	return changed
}

func (p *protectedParkRig) kept(t *testing.T, when string, tree admittedParkTree, before protectedParkSnapshot) {
	t.Helper()
	for _, changed := range p.differences(t, tree, before) {
		t.Errorf("%s: %s", when, changed)
	}
}

func (p *protectedParkRig) quiet(t *testing.T, when string, tree admittedParkTree, before protectedParkSnapshot) {
	t.Helper()
	var changed []string
	if testwait.Holds(admittedParkQuiet, idleRigPoll, func() bool {
		changed = p.differences(t, tree, before)
		return len(changed) > 0
	}) {
		t.Errorf("%s, within %s: %s\n%s", when, admittedParkQuiet, strings.Join(changed, "; "), p.diagnose())
	}
}

func (p *protectedParkRig) treeWorkers(tree admittedParkTree) []admittedParkWorker {
	return append(p.liveWorkers(tree.root), p.liveWorkers(tree.child)...)
}

func (p *protectedParkRig) issueRead(t *testing.T, key string) protectedParkIssue {
	t.Helper()
	var read protectedParkIssue
	dispatchCall(t, p.board.base, http.MethodGet, "/api/v1/issues/"+key, nil, &read)
	return read
}

func (p *protectedParkRig) inFlight(t *testing.T, key string) {
	t.Helper()
	var read protectedParkIssue
	idleRigEventually(t, "Dispatch to show "+key+" in a status work runs in", func() bool {
		read = p.issueRead(t, key)
		return slices.Contains([]string{"in_progress", "testing", "needs_review", "retro"}, read.Status)
	})
	t.Logf("Dispatch shows %s %s at sequence %d", key, read.Status, read.LastSeq)
}

func (p *protectedParkRig) architect(t *testing.T, root string) string {
	t.Helper()
	var session string
	idleRigEventually(t, "Dispatch to list the registered architect of "+root+" among its role holders", func() bool {
		seen := p.agents.role(root, string(claim.RoleArchitect))
		if seen.Registered == 0 || seen.Session == "" {
			return false
		}
		session = seen.Session
		var set struct {
			Holders []dispatch.RoleHolder `json:"holders"`
		}
		dispatchCall(t, p.board.base, http.MethodGet, "/api/v2/issues/"+root+"/role-holder-session-set", nil, &set)
		return slices.ContainsFunc(set.Holders, func(h dispatch.RoleHolder) bool {
			return h.Role == string(claim.RoleArchitect) && h.Session == session
		})
	})
	return session
}

func (p *protectedParkRig) controller(t *testing.T, session string) {
	t.Helper()
	p.startController(session, false).registerWithDaemon()
	var published struct {
		StatusSession *string `json:"status_session"`
		Revision      *int64  `json:"revision"`
	}
	idleRigEventually(t, "Dispatch to show "+session+" as "+p.cfg.Project+"'s controller", func() bool {
		dispatchCall(t, p.board.base, http.MethodGet, "/api/v2/projects/"+p.cfg.Project+"/controller", nil, &published)
		return published.StatusSession != nil && *published.StatusSession == session
	})
	revision := "none"
	if published.Revision != nil {
		revision = fmt.Sprint(*published.Revision)
	}
	t.Logf("%s registered with the daemon as %s's controller, and Dispatch shows it at revision %s", session, p.cfg.Project, revision)
}

func (p *protectedParkRig) logEvent(t *testing.T, key string, event admittedParkEvent) {
	t.Helper()
	t.Logf("Dispatch committed event %d, %s at sequence %d of %s: actor %s proven %t, changed %v, status %s, status_role %q",
		event.ID, event.Type, event.Seq, key, event.actor(), event.Actor.Proven, event.Payload.Changed, event.Payload.Status, event.Payload.StatusRole)
}

func (p *protectedParkRig) exits(t *testing.T, what string, workers ...admittedParkWorker) {
	t.Helper()
	running := func() []string {
		var left []string
		for _, worker := range workers {
			if runs, how := worker.runs(); runs {
				left = append(left, fmt.Sprintf("%s's %s worker process %d (%s)", worker.issue, worker.role, worker.pid, how))
			}
		}
		return left
	}
	if !testwait.Holds(testwait.Bounded(t, admittedParkExit, testwait.Margin()), idleRigPoll, func() bool { return len(running()) == 0 }) {
		t.Fatalf("after %s, %s still run %s later\n%s", what, strings.Join(running(), ", "), admittedParkExit, p.diagnose())
	}
}

func (p *protectedParkRig) launches(key string) map[string]int {
	launched := map[string]int{}
	for _, role := range p.roles(key) {
		raw, _ := os.ReadFile(filepath.Join(p.pids, key+"."+role))
		launched[role] = len(strings.Fields(string(raw)))
	}
	return launched
}

func protectedParkLaunched(now, before map[string]int) bool {
	for role, count := range now {
		if count > before[role] {
			return true
		}
	}
	return false
}

func (p *protectedParkRig) noLaunch(t *testing.T, when, key string, launched map[string]int) {
	t.Helper()
	if testwait.Holds(admittedParkQuiet, idleRigPoll, func() bool { return !maps.Equal(p.launches(key), launched) }) {
		t.Fatalf("%s, %s's role processes started %v times, was %v", when, key, p.launches(key), launched)
	}
}

func (p *protectedParkRig) oneLaunchEach(t *testing.T, when, key string, launched map[string]int) {
	t.Helper()
	if testwait.Holds(admittedParkQuiet, idleRigPoll, func() bool {
		for role, count := range p.launches(key) {
			if count-launched[role] > 1 {
				return true
			}
		}
		return false
	}) {
		t.Fatalf("%s, %s started a role process more than once: %v times, was %v", when, key, p.launches(key), launched)
	}
	t.Logf("%s, %s's role processes started %v times, was %v", when, key, p.launches(key), launched)
}

func (p *protectedParkRig) withheld(t *testing.T, tree admittedParkTree, seq int64, workers []admittedParkWorker) {
	t.Helper()
	read := readIssue(t, p.pool, tree.root)
	var gone []string
	for _, worker := range workers {
		if runs, how := worker.runs(); !runs {
			gone = append(gone, fmt.Sprintf("%s's %s worker process %d is %s", worker.issue, worker.role, worker.pid, how))
		}
	}
	if read.LastDispatchSeq >= seq || read.StoppedBy != "" || len(gone) > 0 {
		t.Fatalf("inconclusive: before the release of its notices the daemon reads %s at sequence %d stopped by %q, and %v; another path took the park at sequence %d, so this trial cannot show the authority the withheld event is taken with",
			tree.root, read.LastDispatchSeq, read.StoppedBy, gone, seq)
	}
	t.Logf("withheld: the daemon reads %s at sequence %d, before the park at %d, and its %d worker processes run", tree.root, read.LastDispatchSeq, seq, len(workers))
}

func (p *protectedParkRig) notices(t *testing.T, keys ...string) map[string]uint64 {
	t.Helper()
	stream, err := p.js.Stream(t.Context(), "ENVOY_NOTIFICATIONS")
	if err != nil {
		t.Fatalf("open the notification stream: %v", err)
	}
	counts := map[string]uint64{}
	for _, key := range keys {
		for _, filter := range []string{
			protectedParkNotices + p.cfg.Project + "." + key + ".>",
			protectedParkNotices + key + ".>",
			admittedParkHeldPrefix + p.cfg.Project + "." + key + ".>",
			admittedParkHeldPrefix + key + ".>",
		} {
			info, err := stream.Info(t.Context(), jetstream.WithSubjectFilter(filter))
			if err != nil {
				t.Fatalf("read the notification stream's subjects under %s: %v", filter, err)
			}
			maps.Copy(counts, info.State.Subjects)
		}
	}
	return counts
}
