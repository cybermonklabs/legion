package daemon

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nats-io/nats.go"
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
	writer   string
	issues   map[string]protectedParkIssue
	rows     map[string]admittedParkRow
	seen     map[string]int
	launches map[string]map[string]int
	stream   uint64
	workers  []admittedParkWorker
}

type protectedParkNotice struct {
	subject string
	stream  uint64
	key     string
	seq     int64
	stop    bool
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

// TestAProtectedProjectRefusesAnOrdinarySessionsPark runs a fresh project with both of Dispatch's
// gates on: proven_sessions, and the project listed in DISPATCH_PARENT_STATUS_RULE_PROJECTS. Dispatch
// refuses with STATUS_WRITE_NOT_PERMITTED the park of a root by an ordinary session, which holds no
// controller, architect, daemon or person right, the park that the compatibility project accepts. The
// refusal stops or changes nothing: Dispatch keeps the tree's status, labels, sequence and notices,
// and the daemon keeps its stop marks, receipts and live workers.
func TestAProtectedProjectRefusesAnOrdinarySessionsPark(t *testing.T) {
	t.Parallel()
	p := newProtectedParkRig(t, "ordinary")
	tree := p.trees[0]
	p.gates(t, tree)
	p.worker(t, tree.child)
	read := p.issueRead(t, tree.root)
	if read.Status != "in_progress" {
		t.Fatalf("premise: Dispatch shows %s %s, want in_progress", tree.root, read.Status)
	}
	p.refused(t, tree, "the ordinary session "+protectedParkOrdinary+", which holds no controller, architect, daemon or person right",
		protectedParkOrdinary, tree.root, map[string]any{"status": "backlog", "expected_sequence": read.LastSeq}, "STATUS_WRITE_NOT_PERMITTED")
}

// TestAProtectedProjectRefusesTheManagingArchitectsDeferralOfItsChild runs a fresh project with both
// of Dispatch's gates on, proven_sessions and the parent status rule. Dispatch refuses with
// STATUS_WRITE_NOT_PERMITTED the managing architect's move of its active child to icebox and to
// triage, and neither refusal stops or changes anything.
func TestAProtectedProjectRefusesTheManagingArchitectsDeferralOfItsChild(t *testing.T) {
	t.Parallel()
	p := newProtectedParkRig(t, "deferred")
	tree := p.trees[0]
	p.gates(t, tree)
	p.worker(t, tree.child)
	p.inFlight(t, tree.child)
	architect := p.architect(t, tree.root)
	for _, status := range []string{"icebox", "triage"} {
		p.refused(t, tree, tree.root+"'s managing architect "+architect, architect, tree.child,
			map[string]any{"status": status}, "STATUS_WRITE_NOT_PERMITTED")
	}
}

// TestAProtectedProjectRefusesAnArchitectsParkOfAChildItDoesNotManage runs a fresh two-tree project
// with both of Dispatch's gates on, proven_sessions and the parent status rule. Dispatch refuses with
// STATUS_WRITE_NOT_PERMITTED one tree's architect's park of the other tree's active child, and the
// refusal stops or changes nothing.
func TestAProtectedProjectRefusesAnArchitectsParkOfAChildItDoesNotManage(t *testing.T) {
	t.Parallel()
	p := newProtectedParkRig(t, "managed", "other")
	tree, other := p.trees[0], p.trees[1]
	p.gates(t, tree)
	p.worker(t, tree.child)
	p.inFlight(t, tree.child)
	architect := p.architect(t, other.root)
	p.refused(t, tree, other.root+"'s architect "+architect+", which does not manage "+tree.child, architect, tree.child,
		map[string]any{"status": "backlog"}, "STATUS_WRITE_NOT_PERMITTED")
}

// TestAProtectedProjectRefusesAWorkersRemovalOfTheLegionLabel runs a fresh project with both of
// Dispatch's gates on, proven_sessions and the parent status rule. Dispatch refuses with
// LEGION_LABEL_NOT_PERMITTED a worker's removal of the legion label from its own issue and from its
// root, and neither refusal stops or changes anything.
func TestAProtectedProjectRefusesAWorkersRemovalOfTheLegionLabel(t *testing.T) {
	t.Parallel()
	p := newProtectedParkRig(t, "labelled")
	tree := p.trees[0]
	p.gates(t, tree)
	child := p.worker(t, tree.child)
	p.inFlight(t, tree.child)
	worker := p.agents.role(child.issue, child.role).Session
	if worker == "" {
		t.Fatalf("premise: %s's %s worker process %d registered no session", child.issue, child.role, child.pid)
	}
	for _, key := range []string{tree.child, tree.root} {
		p.refused(t, tree, tree.child+"'s "+child.role+" worker "+worker, worker, key,
			map[string]any{"labels": []string{}}, "LEGION_LABEL_NOT_PERMITTED")
	}
}

// TestAProtectedProjectsManagingParentParksItsActiveChild runs a fresh project with both of Dispatch's
// gates on, proven_sessions and the parent status rule. The managing architect's park of its active
// child ends the child's local work and takes it out of the workflow, unmarked or marked by that park
// alone, so that the managing parent may resume it. While the child stays parked the daemon starts
// none of its role processes again, and the parent's own workers run on.
func TestAProtectedProjectsManagingParentParksItsActiveChild(t *testing.T) {
	t.Parallel()
	p := newProtectedParkRig(t, "managed")
	tree := p.trees[0]
	p.gates(t, tree)
	parked := p.managingPark(t, tree)
	for _, gone := range p.unreplaced(t, parked.roots) {
		t.Errorf("the park of %s ended its parent's %s; a park of a child does not stop its parent", tree.child, gone)
	}
	p.noLaunch(t, "after the managing parent's park", tree.child, parked.launched)
}

// TestAProtectedProjectsManagingParentResumesTheChildItParked runs a fresh project with both of
// Dispatch's gates on, proven_sessions and the parent status rule. After the managing architect parks
// its active child, the architect's todo resumes the child once: a new worker process starts and runs
// unmarked, and a second todo starts none of the child's role processes a second time.
func TestAProtectedProjectsManagingParentResumesTheChildItParked(t *testing.T) {
	t.Parallel()
	p := newProtectedParkRig(t, "resumed")
	tree := p.trees[0]
	p.gates(t, tree)
	p.managingResume(t, tree, p.managingPark(t, tree))
}

// TestAProtectedProjectsParentCannotUndoAPersonsStop runs a fresh project with both of Dispatch's gates
// on, proven_sessions and the parent status rule. After a person parks the active child, which stops
// it by itself, Dispatch refuses with STATUS_WRITE_NOT_PERMITTED the managing architect's todo of the
// child, and the refusal resumes, stops or changes nothing.
func TestAProtectedProjectsParentCannotUndoAPersonsStop(t *testing.T) {
	t.Parallel()
	p := newProtectedParkRig(t, "person")
	tree := p.trees[0]
	p.gates(t, tree)
	p.parentCannotUndo(t, tree, "the person smoke", "user:smoke", "", func(t *testing.T) (int, []byte) {
		return dispatchAnswerWith(t, p.board.base, http.MethodPatch, "/api/v1/issues/"+tree.child,
			map[string]any{"status": "backlog"}, signedInAsThePerson)
	})
}

// TestAProtectedProjectsParentCannotUndoTheControllersStop runs a fresh project with both of Dispatch's
// gates on, proven_sessions and the parent status rule. After the controller parks the active child,
// which stops it by itself with the controller's authority, Dispatch refuses with
// STATUS_WRITE_NOT_PERMITTED the managing architect's todo of the child, and the refusal resumes,
// stops or changes nothing.
func TestAProtectedProjectsParentCannotUndoTheControllersStop(t *testing.T) {
	t.Parallel()
	p := newProtectedParkRig(t, "controlled")
	tree := p.trees[0]
	p.gates(t, tree)
	p.controller(t, protectedParkControllerA)
	p.parentCannotUndo(t, tree, "the controller "+protectedParkControllerA, record.StopActorController, "controller",
		func(t *testing.T) (int, []byte) {
			return p.provenWrite(t, protectedParkControllerA, http.MethodPatch, "/api/v1/issues/"+tree.child,
				map[string]any{"status": "backlog"})
		})
}

// TestAProtectedProjectKeepsAWithheldControllerParksAuthorityAtCommitment runs a fresh two-tree project
// with both of Dispatch's gates on, proven_sessions and the parent status rule. The controller parks
// one tree's root while the trial holds Dispatch's issue notifications, and the controller changes
// before the daemon takes the park. Dispatch then refuses with STATUS_WRITE_NOT_PERMITTED the former
// controller's park of the other root, and the refusal stops or changes nothing. Once delivered, the
// withheld park stops the whole tree with the controller's authority, which Dispatch committed it
// with, though the daemon's records name the new controller when it takes the park.
func TestAProtectedProjectKeepsAWithheldControllerParksAuthorityAtCommitment(t *testing.T) {
	t.Parallel()
	p := newProtectedParkRig(t, "withheld", "other")
	tree, other := p.trees[0], p.trees[1]
	p.gates(t, tree)
	p.controller(t, protectedParkControllerA)
	p.withheldControllerPark(t, tree, other)
}

// TestAProtectedProjectsStoppedRootDoesNotResumeOnTheControllersTodo runs a fresh project with both of
// Dispatch's gates on, proven_sessions and the parent status rule. After the controller parks a root,
// which stops its whole tree, the controller's todo of the root leaves it stopped and starts none of
// its role processes, and a person's todo then resumes it.
func TestAProtectedProjectsStoppedRootDoesNotResumeOnTheControllersTodo(t *testing.T) {
	t.Parallel()
	p := newProtectedParkRig(t, "stopped")
	tree := p.trees[0]
	p.gates(t, tree)
	p.controllerStopsRoot(t, tree)
	p.controllerTodoLeavesRootStopped(t, tree)
	p.personResumesRoot(t, tree)
}

// TestAProtectedProjectsResumedRootLeavesItsChildStoppedUntilItsOwnTodo runs a fresh project with both
// of Dispatch's gates on, proven_sessions and the parent status rule. After the controller parks a
// root, which stops its whole tree, a person's todo resumes the root alone: the child stays stopped by
// its root and starts no role process until a person's todo of the child itself puts it back in the
// workflow.
func TestAProtectedProjectsResumedRootLeavesItsChildStoppedUntilItsOwnTodo(t *testing.T) {
	t.Parallel()
	p := newProtectedParkRig(t, "descendant")
	tree := p.trees[0]
	p.gates(t, tree)
	p.controllerStopsRoot(t, tree)
	launched := p.launches(tree.child)
	p.personResumesRoot(t, tree)
	p.childResumesAlone(t, tree, launched)
}

// TestAProtectedProjectKeepsAVerifyingChildStoppedOnTheCurrentControllersPark parks a child in
// verification in a fresh one-tree project with both of Dispatch's gates on, proven_sessions and the
// parent status rule. The idle rig cannot reach verification through a real merge, so the trial writes
// the child's daemon record into verifying, with the issue's own state verifying and a pending
// close-wait check, as the checker-wait test does on its live rig. That record is the only seeded
// state: the park is a real write to Dispatch under the current controller's own proven session. The
// trial holds Dispatch's issue notifications, has the person edit the child's title, makes the park,
// and delivers only the two copies of the edit's event. No delivered event applies the park: the edit
// is no lifecycle event, and the daemon's read of the child for it shows the park in Dispatch's
// current facts, which the daemon takes there. The trial prints the daemon's lines for the child that
// show which route took the park, and fails as inconclusive where a read of the child's log took the
// park at its own event first. The controller's park keeps the child in verification at backlog,
// stopped by itself and with its wait.
func TestAProtectedProjectKeepsAVerifyingChildStoppedOnTheCurrentControllersPark(t *testing.T) {
	t.Parallel()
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
}

// TestACompatibilityProjectEndsAVerificationOnAnOrdinarySessionsPark parks a child in verification in
// a fresh one-tree project with both of Dispatch's gates off, where Dispatch accepts an ordinary
// session's park. The trial seeds the child's daemon record into verifying and routes the park to the
// daemon's read of Dispatch's current facts, as the protected project's controller trial does, and
// fails as inconclusive where a read of the child's log took the park at its own event first. The
// ordinary session's park ends the verification: the child leaves it at done and backlog.
func TestACompatibilityProjectEndsAVerificationOnAnOrdinarySessionsPark(t *testing.T) {
	t.Parallel()
	p := &protectedParkRig{newAdmittedParkRig(t, "verifying")}
	tree := p.trees[0]
	p.setting(t, false)
	ended, _ := p.verifyingPark(t, tree, "the ordinary session "+admittedParkProven, admittedParkProven, "")
	if ended.Phase != phase.Done || record.VerificationParked(ended) || ended.Status != "backlog" {
		t.Fatalf("after the ordinary session's accepted park, %s stands in %s at %s, stopped by %q, in the workflow %t; "+
			"want it out of verification, at done and backlog: only the controller's park keeps a verification stopped",
			tree.child, ended.Phase, ended.Status, ended.StoppedBy, record.InWorkflow(ended))
	}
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

type protectedParkManaged struct {
	architect string
	child     admittedParkWorker
	roots     []admittedParkWorker
	launched  map[string]int
}

func (p *protectedParkRig) managingPark(t *testing.T, tree admittedParkTree) protectedParkManaged {
	t.Helper()
	architect := p.architect(t, tree.root)
	child := p.worker(t, tree.child)
	p.inFlight(t, tree.child)
	parked := protectedParkManaged{architect: architect, child: child, roots: p.liveWorkers(tree.root), launched: p.launches(tree.child)}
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
	return parked
}

func (p *protectedParkRig) managingResume(t *testing.T, tree admittedParkTree, parked protectedParkManaged) {
	t.Helper()
	architect := parked.architect
	status, answer := p.provenWrite(t, architect, http.MethodPatch, "/api/v1/issues/"+tree.child, map[string]any{"status": "todo"})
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
	if resumed.pid == parked.child.pid && resumed.started == parked.child.started {
		t.Fatalf("after the resume, %s's working process is the parked process %d, want a new one", tree.child, parked.child.pid)
	}
	t.Logf("the managing parent's resume started %s's %s worker process %d", tree.child, resumed.role, resumed.pid)
	p.inFlight(t, tree.child)
	status, answer = p.provenWrite(t, architect, http.MethodPatch, "/api/v1/issues/"+tree.child, map[string]any{"status": "todo"})
	t.Logf("a second todo of %s by its managing architect = %d %s", tree.child, status, answerNote(answer))
	p.oneLaunchEach(t, "after the managing parent's resume and a second todo", tree.child, parked.launched)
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
	before := p.snapshot(t, tree, architect)
	status, answer = p.provenWrite(t, architect, http.MethodPatch, "/api/v1/issues/"+tree.child, map[string]any{"status": "todo"})
	t.Logf("%s's managing architect %s: PATCH %s status todo = %d %s", tree.root, architect, tree.child, status, answerNote(answer))
	if status != http.StatusForbidden || refusalCode(answer) != "STATUS_WRITE_NOT_PERMITTED" {
		t.Errorf("the managing architect's todo of %s, which %s stopped, = %d %s, want 403 STATUS_WRITE_NOT_PERMITTED", tree.child, who, status, answerNote(answer))
	}
	p.unchanged(t, "after the managing architect's refused todo of "+tree.child, tree, before)
}

func (p *protectedParkRig) withheldControllerPark(t *testing.T, tree, other admittedParkTree) {
	t.Helper()
	p.worker(t, tree.child)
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
	p.withheld(t, tree, park.Seq)
	p.controllerIs(t, protectedParkControllerA)
	watch := p.watchTake(t, tree.root)
	p.controller(t, protectedParkControllerB)
	p.controllerIs(t, protectedParkControllerB)
	p.refused(t, other, "the former controller "+protectedParkControllerA, protectedParkControllerA, other.root,
		map[string]any{"status": "backlog"}, "STATUS_WRITE_NOT_PERMITTED")
	early := readIssue(t, p.pool, tree.root).LastDispatchSeq >= park.Seq
	held := p.heldSince(t, since)
	p.transform(t, nil)
	p.republish(t, held)
	t.Logf("held %d Dispatch issue events after stream message %d while the controller changed, then delivered them in their stream order without waiting for their settlement; the daemon had taken the park from its own read of Dispatch before the delivery: %t",
		len(held), since, early)
	p.taken(t, tree.root, park.Seq)
	current, polls := watch()
	t.Logf("the first of %d reads of the daemon's records that shows %s stopped shows %q as the daemon's controller", polls, tree.root, current)
	if current != protectedParkControllerB {
		t.Fatalf("inconclusive: the daemon's records show %s stopped while its controller is %q, not %s; the daemon took the park before the controller changed, so this trial cannot show the authority the delayed event is taken with",
			tree.root, current, protectedParkControllerB)
	}
	p.treeEnds(t, "the controller's withheld park of "+tree.root, tree)
	row, below := p.row(t, tree.root), p.row(t, tree.child)
	childSeen, rootSeen := p.stopsSeen(t, tree.child)[tree.root], p.stopsSeen(t, tree.root)[tree.root]
	t.Logf("after the controller changed, %s's stop mark is %+v and %s's %+v; receipts by %s: %s %+v, %s %+v",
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

func (p *protectedParkRig) controllerStopsRoot(t *testing.T, tree admittedParkTree) {
	t.Helper()
	p.controller(t, protectedParkControllerA)
	p.worker(t, tree.child)
	p.settleDiagnosis(t, "the controller's park of "+tree.root)
	read := p.issueRead(t, tree.root)
	if read.Status != "in_progress" {
		t.Fatalf("premise: Dispatch shows %s %s, want in_progress", tree.root, read.Status)
	}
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
	p.taken(t, tree.root, park.Seq)
	p.treeEnds(t, "the controller's park of "+tree.root, tree)
	row, below := p.row(t, tree.root), p.row(t, tree.child)
	t.Logf("after the controller's park at sequence %d, %s's stop mark is %+v and %s's %+v", park.Seq, tree.root, row, tree.child, below)
	if row.stoppedBy != tree.root || row.stopActor != record.StopActorController || row.stopSeq != park.Seq || below.stoppedBy != tree.root {
		t.Fatalf("premise: after the controller's park at sequence %d, %s's stop mark is %+v and %s's %+v, want both stopped by %s, the root with the actor %q",
			park.Seq, tree.root, row, tree.child, below, tree.root, record.StopActorController)
	}
}

func (p *protectedParkRig) controllerTodoLeavesRootStopped(t *testing.T, tree admittedParkTree) {
	t.Helper()
	launched := p.launches(tree.root)
	status, answer := p.provenWrite(t, protectedParkControllerA, http.MethodPatch, "/api/v1/issues/"+tree.root, map[string]any{"status": "todo"})
	t.Logf("the current controller %s: PATCH %s status todo = %d %s", protectedParkControllerA, tree.root, status, answerNote(answer))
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
		return p.row(t, tree.root).stoppedBy != tree.root || !maps.Equal(p.launches(tree.root), launched)
	}) {
		t.Fatalf("after the controller's todo, %s's stop mark is %+v and its role processes started %v times, was %v; a stopped root resumes only on a person's todo",
			tree.root, p.row(t, tree.root), p.launches(tree.root), launched)
	}
	t.Logf("for %s after the controller's todo, %s stays stopped by itself and starts no role process", admittedParkQuiet, tree.root)
}

func (p *protectedParkRig) personResumesRoot(t *testing.T, tree admittedParkTree) {
	t.Helper()
	launched := p.launches(tree.root)
	if p.issueRead(t, tree.root).Status != "backlog" {
		p.personMove(t, tree.root, "backlog")
	}
	todo := p.personMove(t, tree.root, "todo")
	idleRigEventually(t, tree.root+" resumed by the person's todo at sequence "+fmt.Sprint(todo.Seq), func() bool {
		return p.row(t, tree.root).stoppedBy == "" && protectedParkLaunched(p.launches(tree.root), launched)
	})
	t.Logf("the person's todo resumed %s: stop mark %+v, role processes started %v times, was %v", tree.root, p.row(t, tree.root), p.launches(tree.root), launched)
}

func (p *protectedParkRig) childResumesAlone(t *testing.T, tree admittedParkTree, launched map[string]int) {
	t.Helper()
	if testwait.Holds(admittedParkQuiet, idleRigPoll, func() bool {
		return p.row(t, tree.child).stoppedBy != tree.root || !maps.Equal(p.launches(tree.child), launched)
	}) {
		t.Fatalf("after the person resumed %s, its child %s's stop mark is %+v and its role processes started %v times, was %v; want it stopped until its own resume",
			tree.root, tree.child, p.row(t, tree.child), p.launches(tree.child), launched)
	}
	read := p.issueRead(t, tree.child)
	t.Logf("Dispatch shows %s %s; for %s after its parent's resume it stays stopped by %s and starts no role process", tree.child, read.Status, admittedParkQuiet, tree.root)
	if read.Status == "todo" {
		p.personMove(t, tree.child, "backlog")
	}
	todo := p.personMove(t, tree.child, "todo")
	idleRigEventually(t, tree.child+" resumed by its own todo at sequence "+fmt.Sprint(todo.Seq), func() bool { return p.row(t, tree.child).stoppedBy == "" })
	got := readIssue(t, p.pool, tree.child)
	t.Logf("the person's todo of %s cleared its stop: the daemon records it at %s %s, in the workflow %t, with %d worker processes running",
		tree.child, got.Phase, got.Status, record.InWorkflow(*got), len(p.liveWorkers(tree.child)))
	if !record.InWorkflow(*got) {
		t.Fatalf("after its own todo, %s stands at %s %s, out of the workflow; want it back in the workflow", tree.child, got.Phase, got.Status)
	}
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
	workers, launched := p.liveWorkers(tree.child), p.launches(tree.child)
	since, mark := p.holdDispatch(t), len(p.logs.String())
	edit := p.personEdit(t, tree.child)
	read := p.issueRead(t, tree.child)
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
	p.deliverEditOnly(t, tree.child, edit.Seq, park.Seq, since)
	p.taken(t, tree.child, park.Seq)
	p.readRoute(t, tree.child, park.Seq, mark)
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

func (p *protectedParkRig) personEdit(t *testing.T, key string) admittedParkEvent {
	t.Helper()
	code, answer := dispatchAnswerWith(t, p.board.base, http.MethodPatch, "/api/v1/issues/"+key,
		map[string]any{"title": "Open child verifying, retitled before its park"}, signedInAsThePerson)
	if code != http.StatusOK {
		t.Fatalf("the person's title edit of %s = %d %s, want 200", key, code, answerNote(answer))
	}
	event := p.committed(t, key, "title")
	p.logEvent(t, key, event)
	if event.Actor.Kind != "user" || slices.Contains(event.Payload.Changed, "status") {
		t.Fatalf("premise: the edit is %s changing %v, want a user's edit that changes no status", event.actor(), event.Payload.Changed)
	}
	return event
}

func (p *protectedParkRig) deliverEditOnly(t *testing.T, key string, edit, park int64, since uint64) {
	t.Helper()
	split := func(held []*jetstream.RawStreamMsg) (edits, parks []*jetstream.RawStreamMsg, others int) {
		for _, msg := range held {
			switch decoded := admittedParkDecode(msg.Data); {
			case decoded.IssueKey == key && decoded.Seq == edit:
				edits = append(edits, msg)
			case decoded.IssueKey == key && decoded.Seq == park:
				parks = append(parks, msg)
			default:
				others++
			}
		}
		return edits, parks, others
	}
	if !testwait.Holds(testwait.Bounded(t, admittedParkExit, testwait.Margin()), idleRigPoll, func() bool {
		edits, parks, _ := split(p.heldSince(t, since))
		return len(edits) >= 2 && len(parks) >= 2
	}) {
		t.Fatalf("Dispatch's two copies of %s's events at sequences %d and %d are not all held after stream message %d", key, edit, park, since)
	}
	p.transform(t, nil)
	edits, parks, others := split(p.heldSince(t, since))
	subjects := func(msgs []*jetstream.RawStreamMsg) string {
		named := make([]string, 0, len(msgs))
		for _, msg := range msgs {
			named = append(named, fmt.Sprintf("%d %s", msg.Sequence, msg.Subject))
		}
		return strings.Join(named, ", ")
	}
	p.republish(t, edits)
	t.Logf("route: held Dispatch's issue events after stream message %d; delivered only the %d copies of %s's edit at sequence %d (%s), and withheld the %d copies of its park at sequence %d (%s) and %d other events: no delivered event applies the park",
		since, len(edits), key, edit, subjects(edits), len(parks), park, subjects(parks), others)
}

func (p *protectedParkRig) republish(t *testing.T, held []*jetstream.RawStreamMsg) {
	t.Helper()
	for _, stored := range held {
		msg := &nats.Msg{Subject: protectedParkNotices + strings.TrimPrefix(stored.Subject, admittedParkHeldPrefix), Data: stored.Data, Header: nats.Header{}}
		for name, values := range stored.Header {
			if !strings.EqualFold(name, "Nats-Msg-Id") {
				msg.Header[name] = values
			}
		}
		if _, err := p.js.PublishMsg(t.Context(), msg); err != nil {
			t.Fatalf("deliver held stream message %d on %s: %v", stored.Sequence, msg.Subject, err)
		}
	}
}

const (
	protectedParkReadLine = "workflow: took a stop from Dispatch's current facts, which no delivered event applied"
	protectedParkLogLine  = "issue worker: a stop the worker missed is taken at its own event"
)

func (p *protectedParkRig) readRoute(t *testing.T, key string, seq int64, mark int) {
	t.Helper()
	var lines []string
	unsettled, first := 0, ""
	for _, line := range strings.Split(p.logs.String()[mark:], "\n") {
		var entry map[string]any
		if json.Unmarshal([]byte(line), &entry) != nil || entry["issue"] != key {
			continue
		}
		if entry["msg"] == "intake: the issue worker could not settle the notification" {
			unsettled++
			continue
		}
		lines = append(lines, line)
		switch {
		case first != "":
		case entry["msg"] == protectedParkReadLine && entry["revision"] == float64(seq):
			first = protectedParkReadLine
		case entry["msg"] == protectedParkLogLine && entry["seq"] == float64(seq):
			first = protectedParkLogLine
		}
	}
	t.Logf("route: the daemon's lines since the park that name %s, besides %d notifications it could not settle yet:\n\t%s",
		key, unsettled, strings.Join(lines, "\n\t"))
	switch first {
	case protectedParkReadLine:
		t.Logf("route: the daemon took %s's park at sequence %d from its read of Dispatch's current facts, before any route took it at its own event; no delivered event applied it", key, seq)
	case protectedParkLogLine:
		t.Fatalf("inconclusive: the daemon took %s's park at its own event at sequence %d from Dispatch's log before its read of Dispatch's current facts; this trial does not test the read", key, seq)
	default:
		t.Fatalf("inconclusive: no daemon line %q or %q names %s at sequence %d, though the daemon took the park", protectedParkReadLine, protectedParkLogLine, key, seq)
	}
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
	before := p.snapshot(t, tree, session)
	status, answer := p.provenWrite(t, session, http.MethodPatch, "/api/v1/issues/"+key, body)
	t.Logf("%s, on a broker token of its own session with proof of possession: PATCH %s %v = %d %s", who, key, body, status, answerNote(answer))
	if status != http.StatusForbidden || refusalCode(answer) != code {
		t.Errorf("%s's PATCH %s %v = %d %s, want 403 %s", who, key, body, status, answerNote(answer), code)
	}
	p.unchanged(t, "after "+who+"'s refused PATCH "+key, tree, before)
}

func (p *protectedParkRig) snapshot(t *testing.T, tree admittedParkTree, writer string) protectedParkSnapshot {
	t.Helper()
	s := protectedParkSnapshot{writer: writer, issues: map[string]protectedParkIssue{}, rows: map[string]admittedParkRow{}, seen: map[string]int{},
		launches: map[string]map[string]int{}, workers: p.treeWorkers(tree)}
	for _, key := range []string{tree.root, tree.child} {
		s.issues[key] = p.issueRead(t, key)
		s.rows[key] = p.row(t, key)
		s.seen[key] = len(p.stopsSeen(t, key))
		s.launches[key] = p.launches(key)
	}
	stream, err := p.js.Stream(t.Context(), "ENVOY_NOTIFICATIONS")
	if err != nil {
		t.Fatalf("open the notification stream: %v", err)
	}
	info, err := stream.Info(t.Context())
	if err != nil {
		t.Fatalf("read the notification stream: %v", err)
	}
	s.stream = info.State.LastSeq
	return s
}

func protectedParkStopEvent(event admittedParkEvent, writer string) bool {
	return event.actor() == "session:"+writer || event.Type == "issue.stopped" || event.Type == "issue.closed" ||
		slices.ContainsFunc(event.Payload.Changed, func(field string) bool { return field == "status" || field == "labels" || field == "closed_at" })
}

func (p *protectedParkRig) differences(t *testing.T, tree admittedParkTree, before protectedParkSnapshot, final bool) (changed, unrelated []string) {
	t.Helper()
	stops := map[string]map[int64]bool{}
	for _, key := range []string{tree.root, tree.child} {
		stops[key] = map[int64]bool{}
		was, now := before.issues[key], p.issueRead(t, key)
		if now.Status != was.Status || !slices.Equal(now.Labels, was.Labels) {
			changed = append(changed, fmt.Sprintf("Dispatch shows %s %s with labels %v, was %s with %v", key, now.Status, now.Labels, was.Status, was.Labels))
		}
		if now.LastSeq != was.LastSeq {
			for _, event := range p.events(t, key) {
				switch {
				case event.Seq <= was.LastSeq:
				case protectedParkStopEvent(event, before.writer):
					stops[key][event.Seq] = true
					changed = append(changed, fmt.Sprintf("Dispatch committed %s's event %d at sequence %d after the write: %s by %s, changing %v, status %q",
						key, event.ID, event.Seq, event.Type, event.actor(), event.Payload.Changed, event.Payload.Status))
				default:
					unrelated = append(unrelated, fmt.Sprintf("%s's sequence %d: %s by %s, changing %v", key, event.Seq, event.Type, event.actor(), event.Payload.Changed))
				}
			}
		}
		if row := p.row(t, key); row != before.rows[key] {
			changed = append(changed, fmt.Sprintf("the daemon's stop mark of %s is %+v, was %+v", key, row, before.rows[key]))
		}
		if seen := len(p.stopsSeen(t, key)); seen != before.seen[key] {
			changed = append(changed, fmt.Sprintf("the daemon holds %d stop receipts of %s, was %d", seen, key, before.seen[key]))
		}
		if launched := p.launches(key); !maps.Equal(launched, before.launches[key]) {
			unrelated = append(unrelated, fmt.Sprintf("%s's role processes started %v times, was %v", key, launched, before.launches[key]))
		}
	}
	for _, notice := range p.noticesSince(t, before.stream, tree.root, tree.child) {
		if notice.stop || stops[notice.key][notice.seq] {
			changed = append(changed, fmt.Sprintf("the notification stream holds %s at stream message %d, a notice of %s's sequence %d",
				notice.subject, notice.stream, notice.key, notice.seq))
		} else {
			unrelated = append(unrelated, fmt.Sprintf("notice %s at stream message %d", notice.subject, notice.stream))
		}
	}
	gone, replaced := p.workerChanges(t, before.workers)
	unrelated = append(unrelated, replaced...)
	if final {
		changed = append(changed, gone...)
	}
	return changed, unrelated
}

func (p *protectedParkRig) unchanged(t *testing.T, when string, tree admittedParkTree, before protectedParkSnapshot) {
	t.Helper()
	var changed, unrelated []string
	if testwait.Holds(admittedParkQuiet, idleRigPoll, func() bool {
		changed, unrelated = p.differences(t, tree, before, false)
		return len(changed) > 0
	}) {
		t.Errorf("%s, within %s: %s\n%s", when, admittedParkQuiet, strings.Join(changed, "; "), p.diagnose())
		return
	}
	if !testwait.Holds(testwait.Bounded(t, admittedParkExit, testwait.Margin()), idleRigPoll, func() bool {
		changed, unrelated = p.differences(t, tree, before, true)
		return len(changed) == 0
	}) {
		t.Errorf("%s: %s\n%s", when, strings.Join(changed, "; "), p.diagnose())
		return
	}
	t.Logf("%s, for %s: Dispatch kept %s's and %s's status, labels and every status, label and stop event; the daemon kept their stop marks and receipts; each worker process runs or the same role runs again unstopped; changes no refused write makes: %v",
		when, admittedParkQuiet, tree.root, tree.child, unrelated)
}

func (p *protectedParkRig) noticesSince(t *testing.T, since uint64, keys ...string) []protectedParkNotice {
	t.Helper()
	stream, err := p.js.Stream(t.Context(), "ENVOY_NOTIFICATIONS")
	if err != nil {
		t.Fatalf("open the notification stream: %v", err)
	}
	var notices []protectedParkNotice
	for _, prefix := range []string{protectedParkNotices, admittedParkHeldPrefix} {
		for next := since + 1; ; {
			msg, err := stream.GetMsg(t.Context(), next, jetstream.WithGetMsgSubject(prefix+">"))
			if errors.Is(err, jetstream.ErrMsgNotFound) {
				break
			}
			if err != nil {
				t.Fatalf("read %s> from stream message %d: %v", prefix, next, err)
			}
			next = msg.Sequence + 1
			parts := strings.Split(strings.TrimPrefix(msg.Subject, prefix), ".")
			key := parts[0]
			if key == p.cfg.Project && len(parts) > 1 {
				key = parts[1]
			}
			if !slices.Contains(keys, key) {
				continue
			}
			notices = append(notices, protectedParkNotice{subject: msg.Subject, stream: msg.Sequence, key: key,
				seq: admittedParkDecode(msg.Data).Seq, stop: strings.HasSuffix(msg.Subject, ".issue.stopped")})
		}
	}
	return notices
}

func (p *protectedParkRig) workerChanges(t *testing.T, workers []admittedParkWorker) (gone, replaced []string) {
	t.Helper()
	for _, worker := range workers {
		runs, how := worker.runs()
		if runs {
			continue
		}
		var again []int
		for _, live := range p.liveWorkers(worker.issue) {
			if live.role == worker.role && live.pid != worker.pid {
				again = append(again, live.pid)
			}
		}
		if row := p.row(t, worker.issue); len(again) > 0 && row.stoppedBy == "" {
			replaced = append(replaced, fmt.Sprintf("%s's %s worker process %d (%s) was replaced by process %v", worker.issue, worker.role, worker.pid, how, again))
			continue
		}
		gone = append(gone, fmt.Sprintf("%s's %s worker process %d is %s, and no unstopped process of that role runs in its place", worker.issue, worker.role, worker.pid, how))
	}
	return gone, replaced
}

func (p *protectedParkRig) unreplaced(t *testing.T, workers []admittedParkWorker) []string {
	t.Helper()
	var gone, replaced []string
	testwait.Holds(testwait.Bounded(t, admittedParkExit, testwait.Margin()), idleRigPoll, func() bool {
		gone, replaced = p.workerChanges(t, workers)
		return len(gone) == 0
	})
	if len(replaced) > 0 {
		t.Logf("worker processes the daemon replaced, each with a new process of the same role: %v", replaced)
	}
	return gone
}

func (p *protectedParkRig) treeEnds(t *testing.T, what string, tree admittedParkTree) {
	t.Helper()
	if !testwait.Holds(testwait.Bounded(t, admittedParkExit, testwait.Margin()), idleRigPoll, func() bool { return len(p.treeWorkers(tree)) == 0 }) {
		var left []string
		for _, worker := range p.treeWorkers(tree) {
			_, how := worker.runs()
			left = append(left, fmt.Sprintf("%s's %s worker process %d (%s)", worker.issue, worker.role, worker.pid, how))
		}
		t.Fatalf("after %s, %s still run %s later\n%s", what, strings.Join(left, ", "), admittedParkExit, p.diagnose())
	}
}

func (p *protectedParkRig) watchTake(t *testing.T, key string) func() (string, int) {
	t.Helper()
	project := claimProjectOf(t, p.cfg)
	done, ended := make(chan struct{}), make(chan struct{})
	var current string
	polls := 0
	go func() {
		defer close(ended)
		ticker := time.NewTicker(20 * time.Millisecond)
		defer ticker.Stop()
		for {
			ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			var by, session string
			err := p.pool.QueryRow(ctx, `select coalesce((select stopped_by from issues where key = $1), ''), coalesce((select session from controllers where project = $2), '')`,
				key, project).Scan(&by, &session)
			cancel()
			if err == nil {
				polls++
				if by != "" {
					current = session
					return
				}
			}
			select {
			case <-done:
				return
			case <-ticker.C:
			}
		}
	}()
	var once sync.Once
	stop := func() (string, int) {
		once.Do(func() { close(done) })
		<-ended
		return current, polls
	}
	t.Cleanup(func() { stop() })
	return stop
}

func (p *protectedParkRig) controllerIs(t *testing.T, want string) {
	t.Helper()
	var session string
	if err := p.pool.QueryRow(t.Context(), `select coalesce((select session from controllers where project = $1), '')`, claimProjectOf(t, p.cfg)).Scan(&session); err != nil {
		t.Fatalf("read the daemon's controller record of %s: %v", p.cfg.Project, err)
	}
	t.Logf("the daemon's controller record of %s names %q", p.cfg.Project, session)
	if session != want {
		t.Fatalf("premise: the daemon's controller record of %s names %q, want %s", p.cfg.Project, session, want)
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

func (p *protectedParkRig) withheld(t *testing.T, tree admittedParkTree, seq int64) {
	t.Helper()
	read := readIssue(t, p.pool, tree.root)
	if read.LastDispatchSeq >= seq || read.StoppedBy != "" {
		t.Fatalf("inconclusive: before the controller changes, the daemon reads %s at sequence %d stopped by %q; it took the park at sequence %d before the trial could change the controller",
			tree.root, read.LastDispatchSeq, read.StoppedBy, seq)
	}
	t.Logf("withheld: before the controller changes, the daemon reads %s at sequence %d, before the park at %d, stopped by nobody", tree.root, read.LastDispatchSeq, seq)
}

func (p *protectedParkRig) settleDiagnosis(t *testing.T, before string) {
	t.Helper()
	stream, err := p.js.Stream(t.Context(), "ENVOY_NOTIFICATIONS")
	if err != nil {
		t.Fatalf("open the notification stream: %v", err)
	}
	name := "legion-go-" + p.cfg.Project + "-dispatch"
	var info *jetstream.ConsumerInfo
	settled := testwait.Holds(15*time.Second, idleRigPoll, func() bool {
		consumer, err := stream.Consumer(t.Context(), name)
		if err != nil {
			return false
		}
		info = consumer.CachedInfo()
		return info.NumPending == 0 && info.NumAckPending == 0
	})
	if info == nil {
		t.Logf("diagnosis: before %s, consumer %s could not be read", before, name)
		return
	}
	t.Logf("diagnosis: before %s, consumer %s settled %t: %d undelivered, %d delivered but unsettled, %d redelivered, ack floor at stream message %d, delivered to stream message %d",
		before, name, settled, info.NumPending, info.NumAckPending, info.NumRedelivered, info.AckFloor.Stream, info.Delivered.Stream)
	type nak struct {
		count int
		last  string
		line  string
	}
	naks := map[float64]*nak{}
	var order []float64
	for _, line := range strings.Split(p.logs.String(), "\n") {
		var entry map[string]any
		if json.Unmarshal([]byte(line), &entry) != nil || entry["msg"] != "intake: the issue worker could not settle the notification" {
			continue
		}
		seq, _ := entry["stream_seq"].(float64)
		if naks[seq] == nil {
			naks[seq] = &nak{}
			order = append(order, seq)
		}
		naks[seq].count++
		naks[seq].last = fmt.Sprint(entry["time"])
		naks[seq].line = fmt.Sprintf("issue %v revision %v event %v subject %v: %v", entry["issue"], entry["revision"], entry["event"], entry["subject"], entry["error"])
	}
	above := 0
	for _, seq := range order {
		n := naks[seq]
		state := "at or below the ack floor"
		if uint64(seq) > info.AckFloor.Stream {
			state = "above the ack floor"
			above++
		}
		t.Logf("diagnosis: stream message %v, %s, NAK %d times, last at %s: %s", seq, state, n.count, n.last, n.line)
	}
	t.Logf("diagnosis: %d stream messages have a NAK line; %d of them are above the ack floor; the consumer counts %d delivered but unsettled", len(order), above, info.NumAckPending)
}
