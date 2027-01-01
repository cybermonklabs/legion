package daemon

import (
	"bytes"
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"net"
	"net/http"
	"net/http/httputil"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/envoy/cipherclient"
	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/execfile"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/runtime/sandbox"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

const (
	admittedParkSession = "ses-other"
	admittedParkProven  = "ses-proven-park"
	admittedParkExit    = 60 * time.Second
	admittedParkQuiet   = 3 * time.Second
	// admittedParkStartQuiet is how long the rig watches for a role process start that must not come after a
	// Dispatch message the daemon took. A start that a message the daemon took calls for shows well inside it:
	// the scratch control in TestAParkReplayedAfterALawfulResumeStopsNothing that moves the child to todo at that
	// point sees the child's start inside this window and fails.
	admittedParkStartQuiet = 1500 * time.Millisecond
	// admittedParkStopQuiet is how long the rig watches a fresh worker that a replay must not end. A stop that a
	// message the daemon took calls for ends the worker well inside it: the scratch control that parks the root
	// instead of the replay sees the worker end inside this window and fails.
	admittedParkStopQuiet  = time.Second
	admittedParkSweep      = 2 * time.Second
	admittedParkPoll       = 50 * time.Millisecond
	admittedParkRoundGrace = 2 * time.Second
	admittedParkRule       = "DISPATCH_PARENT_STATUS_RULE_PROJECTS="
)

type admittedParkRig struct {
	*idleWakeRig
	board  *scratchDispatch
	pids   string
	trees  []admittedParkTree
	other  *idleWakeRig
	holds  map[string][]admittedParkHold
	teams  map[string]admittedParkTeam
	active []string
	takes  *admittedParkTakes
	// taskRoles names the role of each issue's own task claim that taskSettled found.
	taskRoles map[string]string
	since     uint64
}

type admittedParkTree struct {
	name, root, child string
	grandchild        string
	outside           string
	ownTask           bool
}

type admittedParkHold struct {
	source, task, attempt string
	role                  claim.Role
	worker                admittedParkWorker
}

type admittedParkWorker struct {
	issue, role string
	pid         int
	started     string
}

type admittedParkEvent struct {
	ID        int64  `json:"id"`
	Seq       int64  `json:"seq"`
	Type      string `json:"type"`
	CreatedAt string `json:"created_at"`
	Actor     struct {
		Kind   string `json:"kind"`
		ID     string `json:"id"`
		Proven bool   `json:"proven"`
	} `json:"actor"`
	Payload struct {
		Status     string   `json:"status"`
		Changed    []string `json:"changed"`
		StatusRole string   `json:"status_role"`
	} `json:"payload"`
}

func (e admittedParkEvent) actor() string { return e.Actor.Kind + ":" + e.Actor.ID }

type admittedParkRow struct {
	stoppedBy, stopActor string
	stopSeq              int64
}

func admittedParkWhole(name string) admittedParkOptions {
	return admittedParkOptions{grandchildren: []string{name}, outsiders: []string{name}, active: []string{name}}
}

var admittedParkSessionActor = map[string]string{"kind": "session", "id": admittedParkSession}

func (p *admittedParkRig) parkProven(t *testing.T, tree admittedParkTree) {
	t.Helper()
	p.setting(t, false)
	p.park(t, tree, p.provenPark(tree.root), "session:"+admittedParkProven, true, false)
}

func TestASessionsCommittedParkOfAnAdmittedRootEndsItsOpenChildsWorkerProcess(t *testing.T) {
	t.Parallel()
	p := newAdmittedParkRigWith(t, admittedParkWhole("proven"), "proven")
	p.parkProven(t, p.trees[0])
}

func TestACompatibilityModeSessionParkOfAnAdmittedRootEndsItsOpenChildsWorkerProcessAndReplaysOnce(t *testing.T) {
	t.Parallel()
	p := newAdmittedParkRigWith(t, admittedParkWhole("compatibility"), "compatibility")
	tree := p.trees[0]
	p.setting(t, false)
	p.park(t, tree, func(t *testing.T) (int, []byte) {
		return dispatchAnswerWith(t, p.board.base, http.MethodPatch, "/api/v1/issues/"+tree.root,
			map[string]any{"status": "backlog", "actor": admittedParkSessionActor}, bearing(scratchAgentToken))
	}, "session:"+admittedParkSession, false, true)
}

func TestASessionsParkWhoseChildNoticeArrivesFirstEndsTheChildOnce(t *testing.T) {
	t.Parallel()
	p := newAdmittedParkRigWith(t, admittedParkWhole("reverse"), "reverse")
	tree := p.trees[0]
	p.setting(t, false)
	p.parkInOrder(t, tree, p.provenPark(tree.root), "session:"+admittedParkProven, true, false, true)
}

func TestAPersonsParkOfAnAdmittedRootEndsItsOpenChildsWorkerProcess(t *testing.T) {
	t.Parallel()
	p := newAdmittedParkRig(t, "person")
	tree := p.trees[0]
	p.park(t, tree, func(t *testing.T) (int, []byte) {
		return dispatchAnswerWith(t, p.board.base, http.MethodPatch, "/api/v1/issues/"+tree.root,
			map[string]any{"status": "backlog"}, signedInAsThePerson)
	}, "", false, false)
}

func TestAParkReplayedAfterALawfulResumeStopsNothing(t *testing.T) {
	t.Parallel()
	p := newAdmittedParkRig(t, "resume")
	p.parkProven(t, p.trees[0])
	p.resumeThenReplay(t, p.trees[0])
}

func TestAWithheldParkIsRecoveredFromDispatchHistoryAcrossARestart(t *testing.T) {
	t.Parallel()
	p := newAdmittedParkRig(t, "parked", "withheld")
	p.parkProven(t, p.trees[0])
	p.setting(t, false)
	p.withheld(t, p.trees[1], p.trees[:1])
}

func TestAPersonsRetitleOfAParkedRootKeepsItsStop(t *testing.T) {
	t.Parallel()
	p := newAdmittedParkRig(t, "retitled")
	p.parkProven(t, p.trees[0])
	p.parkedEdit(t, p.trees[0], "title", map[string]any{"title": "A person renamed the parked root"}, signedInAsThePerson)
}

func TestASessionsRetitleOfAParkedRootKeepsItsStop(t *testing.T) {
	t.Parallel()
	p := newAdmittedParkRig(t, "retitled")
	p.parkProven(t, p.trees[0])
	p.setting(t, false)
	p.parkedEdit(t, p.trees[0], "title", map[string]any{"title": "A session renamed the parked root", "actor": admittedParkSessionActor}, bearing(scratchAgentToken))
}

func TestAMoveBetweenParkedStatesKeepsTheStop(t *testing.T) {
	t.Parallel()
	p := newAdmittedParkRig(t, "moved")
	p.parkProven(t, p.trees[0])
	p.parkedEdit(t, p.trees[0], "status", map[string]any{"status": "icebox"}, signedInAsThePerson)
}

func TestASessionsTitleEditOfAnAdmittedRootStopsNothing(t *testing.T) {
	t.Parallel()
	p := newAdmittedParkRig(t, "title")
	p.titleEdit(t, p.trees[0], map[string]any{"title": "A renamed admitted root", "actor": admittedParkSessionActor})
}

func TestASessionsParkIsRefusedWhereTheProjectHasProvenSessions(t *testing.T) {
	t.Parallel()
	p := newAdmittedParkRig(t, "protected")
	dispatchCall(t, p.board.base, http.MethodPut, "/api/v1/projects/"+p.cfg.Project+"/proven-sessions", nil, nil)
	p.setting(t, true)
	p.refusedPark(t, p.trees[0], map[string]any{"status": "backlog", "actor": admittedParkSessionActor})
}

func TestATaskAddedAfterItsIssuePodWasBuiltStartsAfterThePodsUpdateRound(t *testing.T) {
	t.Parallel()
	p := newAdmittedParkRigWith(t, admittedParkOptions{outsiders: []string{"tasks"}, ownTasks: []string{"tasks"}, roundGrace: admittedParkRoundGrace}, "tasks")
	p.tasksRun(t)
}

func (p *admittedParkRig) provenPark(root string) func(t *testing.T) (int, []byte) {
	return func(t *testing.T) (int, []byte) {
		t.Helper()
		for attempt := 1; ; attempt++ {
			var read struct {
				Status  string `json:"status"`
				LastSeq int64  `json:"last_seq"`
			}
			dispatchCall(t, p.board.base, http.MethodGet, "/api/v1/issues/"+root, nil, &read)
			if read.Status != "in_progress" || read.LastSeq == 0 {
				t.Fatalf("premise: %s stands %q at sequence %d before the session's move, want in_progress at a known sequence", root, read.Status, read.LastSeq)
			}
			status, answer := p.provenWrite(t, admittedParkProven, http.MethodPatch, "/api/v1/issues/"+root,
				map[string]any{"status": "backlog", "expected_sequence": read.LastSeq})
			t.Logf("session %s, proven by the scratch broker's DPoP token and holding no controller, architect, daemon or person authority, PATCHed %s from in_progress to backlog at expected sequence %d with no actor: %d %s",
				admittedParkProven, root, read.LastSeq, status, answerNote(answer))
			if status != http.StatusConflict || refusalCode(answer) != "ISSUE_CHANGED" || attempt == 5 {
				return status, answer
			}
		}
	}
}

type admittedParkStop struct {
	rows map[string]admittedParkRow
	seen map[string]map[string]record.StopSeen
}

func (p *admittedParkRig) stopState(t *testing.T, tree admittedParkTree) admittedParkStop {
	t.Helper()
	s := admittedParkStop{rows: map[string]admittedParkRow{}, seen: map[string]map[string]record.StopSeen{}}
	for _, key := range []string{tree.root, tree.child, tree.grandchild} {
		if key != "" {
			s.rows[key], s.seen[key] = p.row(t, key), p.stopsSeen(t, key)
		}
	}
	return s
}

func (s admittedParkStop) same(other admittedParkStop) bool {
	if !maps.Equal(s.rows, other.rows) || len(s.seen) != len(other.seen) {
		return false
	}
	for key, seen := range s.seen {
		if len(seen) != len(other.seen[key]) {
			return false
		}
		for by, receipt := range seen {
			if now := other.seen[key][by]; now.BySeq != receipt.BySeq || !now.At.Equal(receipt.At) {
				return false
			}
		}
	}
	return true
}

func (p *admittedParkRig) parkedEdit(t *testing.T, tree admittedParkTree, field string, body map[string]any, credential func(*http.Request)) {
	t.Helper()
	before := p.stopState(t, tree)
	if root := before.rows[tree.root]; root.stoppedBy != tree.root || root.stopSeq == 0 {
		t.Fatalf("premise: %s holds no stop of its own park: %+v", tree.root, root)
	}
	starts := p.starts(tree.child)
	marks := p.logMarks()
	status, answer := dispatchAnswerWith(t, p.board.base, http.MethodPatch, "/api/v1/issues/"+tree.root, body, credential)
	if status != http.StatusOK {
		t.Fatalf("PATCH %s %v = %d %s, want 200", tree.root, body, status, answerNote(answer))
	}
	event := p.committed(t, tree.root, field)
	p.acknowledged(t, p.envelope(t, tree.root, event.Seq).Sequence, marks, fmt.Sprintf("%s's event %d", tree.root, event.Seq))
	after := p.stopState(t, tree)
	t.Logf("Dispatch committed event %d, %s at sequence %d of %s: actor %s proven %t, changed %v, status %s; stop source, actor, sequence and receipts before %+v, after %+v",
		event.ID, event.Type, event.Seq, tree.root, event.actor(), event.Actor.Proven, event.Payload.Changed, event.Payload.Status, before, after)
	if !before.same(after) {
		t.Fatalf("%s's %s edit at sequence %d by %s moved the stop: before %+v, after %+v", tree.root, field, event.Seq, event.actor(), before, after)
	}
	if testwait.Holds(admittedParkQuiet, idleRigPoll, func() bool { return p.starts(tree.child) > starts }) {
		t.Fatalf("%s's %s edit started %s (%d role processes, was %d)", tree.root, field, tree.child, p.starts(tree.child), starts)
	}
}

func (p *admittedParkRig) resumeThenReplay(t *testing.T, tree admittedParkTree) {
	t.Helper()
	parked := p.committed(t, tree.root, "status")
	if parked.Payload.Status != "backlog" || p.row(t, tree.root).stopSeq != parked.Seq {
		t.Fatalf("premise: %s's newest status change is %s at sequence %d and its stop_seq is %d, want its park to backlog", tree.root, parked.Payload.Status, parked.Seq, p.row(t, tree.root).stopSeq)
	}
	starts := p.starts(tree.child)
	if status, answer := dispatchAnswerWith(t, p.board.base, http.MethodPatch, "/api/v1/issues/"+tree.root,
		map[string]any{"status": "todo"}, signedInAsThePerson); status != http.StatusOK {
		t.Fatalf("the person's move of %s to todo = %d %s, want 200", tree.root, status, answerNote(answer))
	}
	settled(t, p.api, "readmit "+tree.root+" after the person's resume", func(s api.State) bool { return slices.Contains(s.Admission.Active, tree.root) })
	if testwait.Holds(admittedParkStartQuiet, idleRigPoll, func() bool { return p.starts(tree.child) > starts }) {
		t.Fatalf("the root %s's resume alone started %s (%d role processes, was %d)", tree.root, tree.child, p.starts(tree.child), starts)
	}
	p.openGate(t, p.idleWakeRig, tree.root)
	registered, prompted := p.taskSeen(t, tree.child)
	if status, answer := dispatchAnswerWith(t, p.board.base, http.MethodPatch, "/api/v1/issues/"+tree.child,
		map[string]any{"status": "todo"}, signedInAsThePerson); status != http.StatusOK {
		t.Fatalf("the person's move of %s to todo = %d %s, want 200", tree.child, status, answerNote(answer))
	}
	idleRigEventually(t, "a fresh worker of "+tree.child+" after its own resume", func() bool { return p.starts(tree.child) > starts })
	// The child's resume starts its architect and then its own task process: the replay's count of role processes
	// begins after both.
	p.taskSettledPast(t, tree.child, registered, prompted)
	worker := p.worker(t, tree.child)
	t.Logf("after a person resumed %s and then %s, %s's fresh %s worker is pid %d (%d role processes, was %d); replaying %s's park at sequence %d",
		tree.root, tree.child, tree.child, worker.role, worker.pid, p.starts(tree.child), starts, tree.root, parked.Seq)
	p.replay(t, tree, parked.Seq)
	if testwait.Holds(admittedParkStopQuiet, idleRigPoll, func() bool {
		runs, _ := worker.runs()
		return !runs || p.row(t, tree.child).stoppedBy != "" || !record.InWorkflow(*readIssue(t, p.pool, tree.child))
	}) {
		_, how := worker.runs()
		t.Fatalf("after the replay %s's fresh %s worker process %d is %s, or %s stands stopped %+v or out of the workflow", tree.child, worker.role, worker.pid, how, tree.child, p.row(t, tree.child))
	}
}

func (p *admittedParkRig) withheld(t *testing.T, tree admittedParkTree, parked []admittedParkTree) {
	t.Helper()
	type mark struct {
		seen   map[string]record.StopSeen
		row    admittedParkRow
		starts int
	}
	before := map[string]mark{}
	for _, other := range parked {
		for _, key := range []string{other.root, other.child, other.grandchild} {
			if key != "" {
				before[key] = mark{p.stopsSeen(t, key), p.row(t, key), p.starts(key)}
			}
		}
	}
	child := p.worker(t, tree.child)
	p.quiet(t)
	since := p.holdDispatch(t)
	if status, answer := p.provenPark(tree.root)(t); status != http.StatusOK {
		t.Fatalf("the move of %s to backlog = %d %s, want 200", tree.root, status, answerNote(answer))
	}
	event := p.committed(t, tree.root, "status")
	_, notices, others := p.heldMove(t, tree, event.Seq, since)
	var rest []*jetstream.RawStreamMsg
	withheld := len(notices)
	for _, msg := range others {
		if key := admittedParkDecode(msg.Data).IssueKey; key == tree.root || key == tree.child {
			withheld++
			continue
		}
		rest = append(rest, msg)
	}
	p.deliver(t, rest)
	early := testwait.Holds(admittedParkQuiet, idleRigPoll, func() bool { return p.row(t, tree.root).stopSeq != 0 })
	t.Logf("withheld %d held messages of %s and %s, %s's event %d and the notices among them, and delivered %d others; the daemon recorded the stop before its restart: %t; %s %+v",
		withheld, tree.root, tree.child, tree.root, event.Seq, len(rest), early, tree.root, p.row(t, tree.root))
	p.restart()
	idleRigEventually(t, fmt.Sprintf("the daemon to recover %s's withheld stop at sequence %d from Dispatch", tree.root, event.Seq), func() bool {
		return p.row(t, tree.root).stopSeq == event.Seq
	})
	if !testwait.Holds(testwait.Bounded(t, admittedParkExit, testwait.Margin()), admittedParkPoll, func() bool { runs, _ := child.runs(); return !runs }) {
		_, how := child.runs()
		t.Fatalf("%s's %s worker process %d still runs (%s) after the daemon recovered %s's withheld stop", tree.child, child.role, child.pid, how, tree.root)
	}
	row, seen := p.row(t, tree.root), p.stopsSeen(t, tree.child)[tree.root]
	t.Logf("recovered: %s stop_seq %d, stop_actor %q; %s's receipt by %s %+v", tree.root, row.stopSeq, row.stopActor, tree.child, tree.root, seen)
	if row.stopActor != "session:"+admittedParkProven || seen.BySeq != event.Seq {
		t.Fatalf("the recovered stop names %q with %s's receipt %+v, want session:%s and the receipt at %d", row.stopActor, tree.child, seen, admittedParkProven, event.Seq)
	}
	for key, was := range before {
		now := mark{p.stopsSeen(t, key), p.row(t, key), p.starts(key)}
		same := now.row == was.row && now.starts == was.starts && len(now.seen) == len(was.seen)
		for by, receipt := range was.seen {
			same = same && now.seen[by].BySeq == receipt.BySeq && now.seen[by].At.Equal(receipt.At)
		}
		if !same {
			t.Fatalf("across the restart %s moved from %+v to %+v", key, was, now)
		}
	}
	t.Logf("across the restart %d parked issues kept their receipts, stop marks and role-process counts", len(before))
}

type admittedParkOptions struct {
	dispatchEnv   func(project string) []string
	afterProject  func(t *testing.T, board *scratchDispatch, project string)
	tokenBroker   bool
	grandchildren []string
	outsiders     []string
	ownTasks      []string
	active        []string
	roundGrace    time.Duration
}

func newAdmittedParkRig(t *testing.T, names ...string) *admittedParkRig {
	t.Helper()
	return newAdmittedParkRigWith(t, admittedParkOptions{}, names...)
}

// admittedParkIntakeReturn caps how long the daemon's intake waits before a Dispatch notification it returned
// comes back (intake.ConsumerSpec.NakDelayCap). Intake returns a notification while the issue's worker is busy,
// and each return of the same message doubles the wait from 1 s (intake's issueReturnDelay). The rig waits for
// the ack floor after each delivery, so a worker busy for a moment held the rig for the doubled waits: in a
// local run at 585e8e08 merged with main a90ab40d, a message returned 4 times from 04:07:13.9 to 04:07:18.6
// came back at 04:07:26.9. These tests check what the daemon does with each notification, not when a returned
// one comes back.
const admittedParkIntakeReturn = time.Second

func admittedParkDaemonHooks(o *overrides) { o.intakeNakCap = admittedParkIntakeReturn }

func newAdmittedParkRigWith(t *testing.T, options admittedParkOptions, names ...string) *admittedParkRig {
	t.Helper()
	p := &admittedParkRig{pids: t.TempDir(), holds: map[string][]admittedParkHold{}, teams: map[string]admittedParkTeam{}, active: options.active, taskRoles: map[string]string{}}
	launchTools, wrap := p.wrapped(t, "legion")
	p.idleWakeRig = newIdleRigWith(t, idleRigOptions{
		orphanSweep:   admittedParkSweep,
		daemonHooks:   admittedParkDaemonHooks,
		podLoadSettle: idleRigFastPodLoadSettle,
		noWakeJitter:  true,
		configure: func(cfg *config.Config) {
			cfg.AdmissionCap, cfg.PodUpdateGrace = 4*len(names), 30*time.Minute
			if options.roundGrace != 0 {
				cfg.PodUpdateGrace = options.roundGrace
			}
			if options.tokenBroker {
				cfg.DispatchTokenBroker = true
			}
		},
		launchTools: launchTools,
		BeforeBoot: func(r *idleWakeRig) {
			wrap(r)
			env := append([]string{"ENVOY_URL=" + r.listener.url}, createsStaged...)
			if len(options.outsiders) > 0 {
				p.takes = newAdmittedParkTakes(t)
				env = append(env, "DISPATCH_PROOF_ORIGINS="+p.takes.url)
			}
			if options.dispatchEnv != nil {
				env = append(env, options.dispatchEnv(r.cfg.Project)...)
			}
			p.board = startScratchDispatchOn(t, scratchDispatchOptions{natsURL: r.natsURL, env: env})
			p.onBoard(t, r, "Admitted park")
			if p.takes != nil {
				p.takes.aim(t, p.board.base)
				r.cfg.DispatchURL = p.takes.url
			}
			if options.afterProject != nil {
				options.afterProject(t, p.board, r.cfg.Project)
			}
			for i, name := range names {
				p.trees = append(p.trees, admittedParkTree{name: name, root: r.cfg.Project + "-" + strconv.Itoa(i+1)})
			}
			n := len(names)
			for i := range p.trees {
				p.trees[i].ownTask = slices.Contains(options.ownTasks, p.trees[i].name)
				if slices.Contains(options.outsiders, p.trees[i].name) {
					n++
					p.trees[i].outside = r.cfg.Project + "-" + strconv.Itoa(n)
				}
			}
			for i := range p.trees {
				n++
				p.trees[i].child = r.cfg.Project + "-" + strconv.Itoa(n)
				for _, key := range []string{p.trees[i].root, p.trees[i].child} {
					p.seat(t, r, key, p.trees[i].root)
				}
			}
			for _, tree := range p.trees {
				if tree.outside != "" {
					p.seat(t, r, tree.outside, tree.outside)
				}
			}
		},
	})
	if len(options.grandchildren) > 0 {
		launchTools, wrap := p.wrapped(t, "legion-other")
		p.other = newIdleRigWith(t, idleRigOptions{
			natsURL:       p.natsURL,
			orphanSweep:   admittedParkSweep,
			daemonHooks:   admittedParkDaemonHooks,
			podLoadSettle: idleRigFastPodLoadSettle,
			noWakeJitter:  true,
			listenerName:  "idlerigother",
			configure: func(cfg *config.Config) {
				cfg.AdmissionCap, cfg.PodUpdateGrace = 4*len(options.grandchildren), 30*time.Minute
			},
			launchTools: launchTools,
			BeforeBoot: func(r *idleWakeRig) {
				wrap(r)
				p.onBoard(t, r, "Admitted park, other project")
				if p.takes != nil {
					r.cfg.DispatchURL = p.takes.url
				}
				n := 0
				for i := range p.trees {
					if !slices.Contains(options.grandchildren, p.trees[i].name) {
						continue
					}
					n++
					p.trees[i].grandchild = r.cfg.Project + "-" + strconv.Itoa(n)
					p.seat(t, r, p.trees[i].grandchild, p.trees[i].grandchild)
				}
			},
		})
	}
	for _, tree := range p.trees {
		if key := createDispatchIssue(t, p.board.base, tree.name, map[string]any{
			"project": p.cfg.Project, "title": "Admitted root " + tree.name, "labels": []string{"legion"},
		}, asPerson); key != tree.root {
			t.Fatalf("Dispatch made %s, want the root %s", key, tree.root)
		}
		setDispatchStatus(t, p.board.base, tree.root, "todo")
	}
	for _, tree := range p.trees {
		if tree.outside == "" {
			continue
		}
		if key := createDispatchIssue(t, p.board.base, tree.name, map[string]any{
			"project": p.cfg.Project, "title": "Outside team " + tree.name, "labels": []string{"legion"},
		}, asPerson); key != tree.outside {
			t.Fatalf("Dispatch made %s, want the outside team's issue %s", key, tree.outside)
		}
		setDispatchStatus(t, p.board.base, tree.outside, "todo")
	}
	settled(t, p.api, "admit each labelled root and outside team", func(s api.State) bool {
		for _, tree := range p.trees {
			for _, key := range []string{tree.root, tree.outside} {
				if key != "" && !slices.Contains(s.Admission.Active, key) {
					return false
				}
			}
		}
		return true
	})
	for _, tree := range p.trees {
		if key := createDispatchIssue(t, p.board.base, tree.name, map[string]any{
			"project": p.cfg.Project, "title": "Open child " + tree.name, "parent": tree.root, "labels": []string{"legion"},
		}, asPerson); key != tree.child {
			t.Fatalf("Dispatch made %s, want the child %s", key, tree.child)
		}
		if slices.Contains(options.active, tree.name) {
			p.agents.setPlan(tree.child, string(claim.RoleArchitect), idleRigPlan{StayInTurn: true, TurnOnMessage: true})
		}
	}
	for _, tree := range p.trees {
		if tree.outside != "" {
			p.outsideTeam(t, tree)
		}
	}
	for _, tree := range p.trees {
		p.release(t, tree)
		setDispatchStatus(t, p.board.base, tree.child, "todo")
		if tree.grandchild == "" {
			continue
		}
		if key := createDispatchIssue(t, p.board.base, tree.name, map[string]any{
			"project": p.other.cfg.Project, "title": "Open grandchild " + tree.name, "parent": tree.child, "labels": []string{"legion"},
		}, asPerson); key != tree.grandchild {
			t.Fatalf("Dispatch made %s, want the grandchild %s", key, tree.grandchild)
		}
		setDispatchStatus(t, p.board.base, tree.grandchild, "todo")
	}
	for _, tree := range p.trees {
		worker := p.worker(t, tree.child)
		state := p.api.state()
		t.Logf("admitted tree %s: root %s active %t; child %s in tree %q at %s; its %s worker is pid %d",
			tree.name, tree.root, slices.Contains(state.Admission.Active, tree.root), tree.child,
			state.Issues[tree.child].Tree, state.Issues[tree.child].Phase, worker.role, worker.pid)
	}
	for _, tree := range p.trees {
		if tree.grandchild == "" {
			continue
		}
		settled(t, p.other.api, "admit the labelled grandchild "+tree.grandchild+" in its own project", func(s api.State) bool {
			return slices.Contains(s.Admission.Active, tree.grandchild)
		})
		p.openGate(t, p.other, tree.grandchild)
	}
	for _, tree := range p.trees {
		if tree.grandchild == "" {
			continue
		}
		grandchild, child := p.worker(t, tree.grandchild), p.worker(t, tree.child)
		state := p.other.api.state()
		t.Logf("admitted tree %s: grandchild %s under %s, served by the daemon of project %s, in tree %q at %s; its %s worker is pid %d; %s's %s worker is pid %d",
			tree.name, tree.grandchild, tree.child, p.other.cfg.Project, state.Issues[tree.grandchild].Tree, state.Issues[tree.grandchild].Phase,
			grandchild.role, grandchild.pid, tree.child, child.role, child.pid)
	}
	for _, tree := range p.trees {
		if tree.outside != "" {
			p.holdOutside(t, tree)
			if tree.ownTask {
				p.teamTask(t, tree)
			}
		}
	}
	return p
}

func (p *admittedParkRig) wrapped(t *testing.T, name string) (func(*sandbox.Options), func(*idleWakeRig)) {
	wrapper := filepath.Join(p.pids, name)
	var standIn string
	return func(o *sandbox.Options) {
			if o.Tools.Legion == standIn {
				o.Tools.Legion = wrapper
			}
		}, func(r *idleWakeRig) {
			standIn = filepath.Join(r.toolsDir(), "legion")
			script := "#!/bin/sh\nprintf '%s\\n' \"$$\" >>" + shellQuote(p.pids) + "/\"$LEGION_ISSUE.$LEGION_ROLE\"\nexec " +
				shellQuote(standIn) + " \"$@\"\n"
			if err := execfile.Write(wrapper, []byte(script), 0o755); err != nil {
				t.Fatalf("write the legion wrapper that records each role process's pid: %v", err)
			}
		}
}

func (p *admittedParkRig) onBoard(t *testing.T, r *idleWakeRig, name string) {
	t.Helper()
	r.cfg.DispatchURL = p.board.base
	if err := os.WriteFile(r.cfg.DispatchTokenFile, []byte(p.board.token+"\n"), 0o600); err != nil {
		t.Fatalf("write the scratch Dispatch bearer: %v", err)
	}
	dispatchCall(t, p.board.base, http.MethodPost, "/api/v1/projects", map[string]any{"key": r.cfg.Project, "name": name}, nil)
	dispatchCall(t, p.board.base, http.MethodPut, "/api/v1/projects/"+r.cfg.Project+"/default-repository", map[string]any{"repo": liveRepo}, nil)
}

func (p *admittedParkRig) seat(t *testing.T, r *idleWakeRig, key, tree string) {
	t.Helper()
	token, err := claim.NewToken(r.project, key, claim.RoleArchitect)
	if err != nil {
		t.Fatal(err)
	}
	r.issues = append(r.issues, idleRigIssue{name: key, key: key, tree: tree, pod: sandbox.SandboxName(token),
		role: claim.RoleArchitect, roles: slices.Clone(claim.Roles)})
}

func (p *admittedParkRig) rigs() []*idleWakeRig {
	if p.other == nil {
		return []*idleWakeRig{p.idleWakeRig}
	}
	return []*idleWakeRig{p.idleWakeRig, p.other}
}

func (p *admittedParkRig) rigOf(key string) *idleWakeRig {
	if p.other != nil && strings.HasPrefix(key, p.other.cfg.Project+"-") {
		return p.other
	}
	return p.idleWakeRig
}

func (p *admittedParkRig) openGate(t *testing.T, r *idleWakeRig, key string) (idleRigRole, func() string) {
	t.Helper()
	var architect idleRigRole
	idleRigEventually(t, "the architect of "+key+" to register its role process", func() bool {
		architect = r.agents.role(key, string(claim.RoleArchitect))
		return architect.Registered > 0 && architect.Secret != "" && architect.Session != ""
	})
	grant := p.grantIn(t, r, key, key)
	document := dispatchPrimaryArtifact(t, p.board.base, key)
	status, answer := dispatchAnswerWith(t, p.board.base, http.MethodPost, "/api/v1/artifacts/"+document+"/reviews",
		map[string]any{"state": "approved"}, signedInAsThePerson)
	var review scratchReview
	if status != http.StatusCreated || json.Unmarshal(answer, &review) != nil {
		var listed []scratchReview
		dispatchCall(t, p.board.base, http.MethodGet, "/api/v1/artifacts/"+document+"/reviews", nil, &listed)
		for _, standing := range listed {
			if standing.State == "approved" && standing.Version > review.Version {
				review = standing
			}
		}
		t.Logf("the person's approval of %s's spec %s = %d %s; the approval standing on it is %+v", key, document, status, answerNote(answer), review)
	}
	if review.State != "approved" || review.Version == 0 {
		t.Fatalf("the person's approval of %s's spec %s = %d %s, and no approved version stands on it", key, document, status, answerNote(answer))
	}
	if status, answer := r.api.request(http.MethodPost, "/legion/v1/gates/register", api.GateRegisterRequest{
		GrantID: grant(), Issue: key, ArtifactID: document, Version: review.Version, Step: record.DesignStepSpec,
	}, false); status != http.StatusOK {
		t.Fatalf("the design-gate registration of %s's spec at its approved version %d by its architect session %s = %d %s, want 200",
			key, review.Version, r.agents.role(key, string(claim.RoleArchitect)).Session, status, answerNote(answer))
	}
	settled(t, r.api, "open the design gate of "+key, func(s api.State) bool {
		gate := s.Issues[key].DesignGate
		return gate != nil && gate.ApprovedVersion != nil && *gate.ApprovedVersion == review.Version
	})
	return r.agents.role(key, string(claim.RoleArchitect)), grant
}

func admittedParkHeldTask(role claim.Role) string {
	return ":::plan_task{#held role=\"" + string(role) + "\" merges=\"false\"}\nOriginal work an outside team holds.\n:::\n"
}

func (p *admittedParkRig) release(t *testing.T, tree admittedParkTree) {
	t.Helper()
	architect, _ := p.openGate(t, p.idleWakeRig, tree.root)
	grant := p.currentGrant(t, tree.root, tree.root)
	markdown := ":::plan_task{#child role=\"tester\" merges=\"false\" issue=\"dispatch://" + tree.child + "\"}\nDo the open child's work under its own issue.\n:::\n"
	if tree.ownTask {
		markdown += ":::plan_task{#own role=\"implementer\" merges=\"false\"}\nDo the root's own work in the root's pod.\n:::\n"
	}
	var plan string
	if tree.outside == "" {
		plan = p.registerPlan(t, p.idleWakeRig, tree.root, architect, grant, markdown)
	} else {
		plan = p.uploadPlan(t, tree.root, markdown+admittedParkHeldTask(claim.RoleTester))
		p.unseen(t, func() {
			p.takes.holdFor(t, tree.root, func() {
				p.registerPlanAt(t, p.idleWakeRig, tree.root, architect, grant, plan)
				p.forceOwnRead(t, tree.root)
				p.takeHeld(t, tree, tree.root, claim.RoleTester)
			})
		})
	}
	var snapshot dispatch.WorkflowSnapshot
	dispatchCallAs(t, p.board.base, http.MethodGet, "/api/v2/issues/"+tree.child+"/workflow", nil, &snapshot, asPerson)
	if snapshot.Parent == nil || snapshot.Parent.Issue != tree.root || snapshot.Parent.TaskKey == "" || !snapshot.Open {
		t.Fatalf("Dispatch's workflow of %s has parent %+v and open %t, want it bound to a task of %s's plan", tree.child, snapshot.Parent, snapshot.Open, tree.root)
	}
	t.Logf("released %s: a person approved %s's spec, whose architect session %s registered it, which opens the tree's design gate, and then registered plan %s, which binds the child to task %s; an open child that is not released waits for its plan and its release (workflow/architect_start.go:181)",
		tree.child, tree.root, architect.Session, plan, snapshot.Parent.TaskKey)
}

func (p *admittedParkRig) registerPlan(t *testing.T, r *idleWakeRig, key string, architect idleRigRole, grant func() string, markdown string) string {
	t.Helper()
	plan := p.uploadPlan(t, key, markdown)
	p.registerPlanAt(t, r, key, architect, grant, plan)
	return plan
}

func (p *admittedParkRig) uploadPlan(t *testing.T, key, markdown string) string {
	t.Helper()
	var uploaded struct {
		Artifact struct {
			ID string `json:"id"`
		} `json:"artifact"`
	}
	dispatchCallAs(t, p.board.base, http.MethodPost, "/api/v1/issues/"+key+"/artifacts",
		map[string]any{"name": "plan.md", "content": markdown}, &uploaded, asPerson)
	if uploaded.Artifact.ID == "" {
		t.Fatalf("Dispatch answered the upload of %s's plan with no artifact id", key)
	}
	return uploaded.Artifact.ID
}

func (p *admittedParkRig) registerPlanAt(t *testing.T, r *idleWakeRig, key string, architect idleRigRole, grant func() string, plan string) {
	t.Helper()
	var status int
	var body []byte
	idleRigEventually(t, "register_plan of "+key+"'s plan "+plan, func() bool {
		status, body = r.api.request(http.MethodPost, "/legion/v1/plans/register", api.PlanRegisterRequest{
			GrantID: grant(), Issue: key, ArtifactID: plan, Version: 1}, false)
		return refusalCode(body) != "VERSION_NOT_IN_DISPATCH"
	})
	if status != http.StatusOK {
		t.Fatalf("register_plan of %s's plan by its architect session %s = %d %s, want 200", key, architect.Session, status, answerNote(body))
	}
}

func (p *admittedParkRig) unseen(t *testing.T, do func()) {
	t.Helper()
	p.since = p.holdDispatch(t)
	do()
	p.transform(t, nil)
	p.deliver(t, p.heldSince(t, p.since))
}

// forceOwnRead (CONTROL ONLY, not for the PR): it delivers the Dispatch messages unseen holds so far,
// so the daemon reads source while its plan holds held, and waits until source's own team asked for
// held: the proxy refused that take, or Dispatch shows an attempt on held. Then it holds again.
func (p *admittedParkRig) forceOwnRead(t *testing.T, source string) {
	t.Helper()
	p.transform(t, nil)
	p.deliver(t, p.heldSince(t, p.since))
	if !testwait.Holds(testwait.Bounded(t, admittedParkExit, testwait.Margin()), admittedParkPoll, func() bool {
		p.takes.mu.Lock()
		refused := p.takes.refused[source]
		p.takes.mu.Unlock()
		if refused > 0 {
			return true
		}
		var snapshot dispatch.WorkflowSnapshot
		dispatchCallAs(t, p.board.base, http.MethodGet, "/api/v2/issues/"+source+"/workflow", nil, &snapshot, asPerson)
		return slices.ContainsFunc(snapshot.Tasks, func(slot dispatch.WorkflowTaskSlot) bool { return slot.ID == "held" && slot.Attempt != "" })
	}) {
		t.Fatalf("control: after the daemon read %s, its own team asked for task held in no way the rig saw", source)
	}
	p.takes.mu.Lock()
	refused := p.takes.refused[source]
	p.takes.mu.Unlock()
	t.Logf("control: the daemon read %s before the outside take, and its own team asked for task held (refused by the rig %d times)", source, refused)
	p.since = p.holdDispatch(t)
}

// admittedParkTakes carries the calls of a rig with an outside team to the scratch Dispatch: its
// daemons' calls and the rig's own proven writes, so that Dispatch takes the proofs they sign for
// this address (DISPATCH_PROOF_ORIGINS names it alone). While the rig gives an issue's task held to
// the outside team (holdFor), it refuses the issue's own team's take of held with the 409 that
// Dispatch gives a team whose task another team took; the daemon reads that as a custody refusal
// (taskCustodyRefusal, task_launch.go). unseen holds Dispatch's messages, but the daemon also reads
// the issue on its own: a retry after a failed launch, a message delivered before the hold. Such a
// read can take held for the issue's own team before takeHeld asks for it, and the outside take is
// then refused: TASK_TAKE_REFUSED, "task held is not ready for this team". Which team holds held is
// the premise of each test, not what it proves.
type admittedParkTakes struct {
	url string

	mu      sync.Mutex
	target  *url.URL
	held    map[string]bool
	refused map[string]int
}

func newAdmittedParkTakes(t *testing.T) *admittedParkTakes {
	t.Helper()
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("listen for the rig's calls to Dispatch: %v", err)
	}
	g := &admittedParkTakes{url: "http://" + listener.Addr().String(), held: map[string]bool{}, refused: map[string]int{}}
	proxy := &httputil.ReverseProxy{FlushInterval: -1, Rewrite: func(r *httputil.ProxyRequest) {
		g.mu.Lock()
		target := g.target
		g.mu.Unlock()
		r.SetURL(target)
		r.Out.Host = r.In.Host
	}}
	server := &http.Server{Handler: http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		g.mu.Lock()
		aimed := g.target != nil
		g.mu.Unlock()
		if !aimed {
			http.Error(w, "the rig's proxy to Dispatch has no Dispatch yet", http.StatusBadGateway)
			return
		}
		if issue, refused := g.ownTakeOfHeld(req); refused {
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusConflict)
			_ = json.NewEncoder(w).Encode(map[string]string{"code": "TASK_TAKE_REFUSED",
				"error": "the admitted-tree rig keeps task held of " + issue + " for the outside team"})
			return
		}
		proxy.ServeHTTP(w, req)
	})}
	go func() { _ = server.Serve(listener) }()
	t.Cleanup(func() { _ = server.Close() })
	return g
}

func (g *admittedParkTakes) aim(t *testing.T, base string) {
	t.Helper()
	target, err := url.Parse(base)
	if err != nil {
		t.Fatalf("parse the scratch Dispatch address %s: %v", base, err)
	}
	g.mu.Lock()
	g.target = target
	g.mu.Unlock()
}

// ownTakeOfHeld refuses a take of task held, by the issue's own team (no team_issue), of an issue
// the rig holds held of.
func (g *admittedParkTakes) ownTakeOfHeld(req *http.Request) (string, bool) {
	parts := strings.Split(req.URL.EscapedPath(), "/")
	if req.Method != http.MethodPost || len(parts) != 8 || parts[1] != "api" || parts[3] != "issues" || parts[5] != "tasks" || parts[7] != "take" {
		return "", false
	}
	issue, issueErr := url.PathUnescape(parts[4])
	task, taskErr := url.PathUnescape(parts[6])
	g.mu.Lock()
	held := g.held[issue]
	g.mu.Unlock()
	if issueErr != nil || taskErr != nil || !held || task != "held" && !strings.Contains(task, "#held@") {
		return "", false
	}
	body, err := io.ReadAll(req.Body)
	req.Body = io.NopCloser(bytes.NewReader(body))
	var take struct {
		TeamIssue string `json:"team_issue"`
	}
	if err != nil || json.Unmarshal(body, &take) != nil || take.TeamIssue != "" {
		return "", false
	}
	g.mu.Lock()
	g.refused[issue]++
	g.mu.Unlock()
	return issue, true
}

// holdFor keeps issue's task held from its own team while do registers the plan that holds it and the
// outside team takes it.
func (g *admittedParkTakes) holdFor(t *testing.T, issue string, do func()) {
	t.Helper()
	g.mu.Lock()
	g.held[issue], g.refused[issue] = true, 0
	g.mu.Unlock()
	defer func() {
		g.mu.Lock()
		delete(g.held, issue)
		refused := g.refused[issue]
		g.mu.Unlock()
		t.Logf("while the outside team took %s's task held, the rig refused %d takes of it by %s's own team", issue, refused, issue)
	}()
	do()
}

func (p *admittedParkRig) outsideTeam(t *testing.T, tree admittedParkTree) {
	t.Helper()
	p.openGate(t, p.idleWakeRig, tree.outside)
	team := admittedParkTeam{before: p.launchedPids()}
	if tree.ownTask {
		team.plan = p.uploadPlan(t, tree.outside, ":::plan_task{#own role=\""+string(admittedParkTeamTaskRole)+"\" merges=\"false\"}\nDo the outside team's own work in its own pod.\n:::\n")
	}
	p.teams[tree.name] = team
}

func (p *admittedParkRig) currentArchitect(t *testing.T, key string) idleRigRole {
	t.Helper()
	var architect idleRigRole
	idleRigEventually(t, "the current architect session of "+key, func() bool {
		architect = p.agents.role(key, string(claim.RoleArchitect))
		return architect.Registered > 0 && architect.Secret != "" && architect.Session != "" && p.architectClaim(key).Session == architect.Session
	})
	return architect
}

func (p *admittedParkRig) currentGrant(t *testing.T, key, tree string) func() string {
	return p.grantIn(t, p.idleWakeRig, key, tree)
}

// grantIn mints a grant on tree for the current architect session of key on r each time it is called. An
// update round can replace the architect's pod after the rig read its session: the relaunched architect
// registers a new session and secret, and the daemon refuses a grant asked with the old secret, 403
// INVALID_SESSION_SECRET. So each ask reads the session the daemon's claim holds now, and a refusal of a stale
// secret makes the rig read the session again and ask again.
func (p *admittedParkRig) grantIn(t *testing.T, r *idleWakeRig, key, tree string) func() string {
	return func() string {
		t.Helper()
		var architect idleRigRole
		var status int
		var body []byte
		stale, first := 0, true
		idleRigEventually(t, "a grant on "+tree+" for the current architect session of "+key, func() bool {
			architect = r.agents.role(key, string(claim.RoleArchitect))
			if architect.Registered == 0 || architect.Secret == "" || architect.Session == "" || p.architectClaim(key).Session != architect.Session {
				return false
			}
			secret := architect.Secret
			if first {
				// control: the first ask of each grant carries a secret the daemon does not hold, as a stale one would be.
				secret, first = secret+"-stale", false
			}
			status, body = r.api.request(http.MethodPost, "/legion/v1/grants", api.GrantRequest{
				SessionID: architect.Session, Secret: secret, Tree: tree, Issue: key}, false)
			if status == http.StatusForbidden && refusalCode(body) == "INVALID_SESSION_SECRET" {
				stale++
				return false
			}
			return true
		})
		if stale == 0 {
			t.Fatalf("control: the daemon answered the stale secret of %s's architect session on %s with %d %s, want 403 INVALID_SESSION_SECRET", key, tree, status, body)
		}
		t.Logf("control: the daemon refused %d grants on %s for %s's architect session as a stale secret before it granted one to session %s", stale, tree, key, architect.Session)
		var minted api.GrantResponse
		if status != http.StatusOK || json.Unmarshal(body, &minted) != nil || minted.GrantID == "" {
			t.Fatalf("the grant of %s's architect session %s on %s in tree %s = %d %s", key, architect.Session, key, tree, status, body)
		}
		return minted.GrantID
	}
}

func (p *admittedParkRig) takeHeld(t *testing.T, tree admittedParkTree, source string, role claim.Role) {
	t.Helper()
	architect, grant := p.currentArchitect(t, tree.outside), p.currentGrant(t, tree.outside, tree.outside)
	var status int
	var body []byte
	testwait.Holds(testwait.Bounded(t, admittedParkExit, testwait.Margin()), admittedParkPoll, func() bool {
		status, body = p.api.request(http.MethodPost, "/legion/v1/tasks/take", api.TaskTakeRequest{GrantID: grant(), Issue: source, Task: "held"}, false)
		return status != http.StatusConflict
	})
	var taken api.TaskTakeResponse
	if status != http.StatusOK || json.Unmarshal(body, &taken) != nil || taken.Attempt == "" {
		var snapshot dispatch.WorkflowSnapshot
		dispatchCallAs(t, p.board.base, http.MethodGet, "/api/v2/issues/"+source+"/workflow", nil, &snapshot, asPerson)
		t.Fatalf("the outside team %s's architect session %s took %s's original task held = %d %s, want 200 and an attempt; Dispatch's slots of %s: %+v",
			tree.outside, architect.Session, source, status, answerNote(body), source, snapshot.Tasks)
	}
	p.holds[tree.name] = append(p.holds[tree.name], admittedParkHold{source: source, task: taken.Task, attempt: taken.Attempt, role: role})
}

func (p *admittedParkRig) holdOutside(t *testing.T, tree admittedParkTree) {
	t.Helper()
	architect := p.currentArchitect(t, tree.child)
	plan := p.uploadPlan(t, tree.child, admittedParkHeldTask(claim.RoleReviewer))
	p.quiet(t)
	p.unseen(t, func() {
		p.takes.holdFor(t, tree.child, func() {
			p.registerPlanAt(t, p.idleWakeRig, tree.child, architect, p.currentGrant(t, tree.child, tree.root), plan)
			p.forceOwnRead(t, tree.child)
			p.takeHeld(t, tree, tree.child, claim.RoleReviewer)
		})
	})
	holds := p.holds[tree.name]
	var launched []admittedParkLaunch
	if !testwait.Holds(testwait.Bounded(t, 3*admittedParkExit, testwait.Margin()), admittedParkPoll, func() bool {
		p.outsideRuns(t)
		launched = p.outsideLaunches(tree)
		return len(launched) >= len(holds)
	}) {
		t.Fatalf("the outside team %s runs %d fresh role processes %+v for its %d original tasks %+v\nclaims: %+v\n%s",
			tree.outside, len(launched), launched, len(holds), holds, p.api.claims(), p.diagnose())
	}
	for i, hold := range holds {
		var snapshot dispatch.WorkflowSnapshot
		dispatchCallAs(t, p.board.base, http.MethodGet, "/api/v2/issues/"+hold.source+"/workflow", nil, &snapshot, asPerson)
		var attempt dispatch.WorkflowAttempt
		for _, candidate := range snapshot.Attempts {
			if candidate.ID == hold.attempt {
				attempt = candidate
			}
		}
		if attempt.TeamIssue != tree.outside || !attempt.Current || len(attempt.Launches) == 0 {
			t.Fatalf("Dispatch's attempt %s on %s's task %s has team issue %q, current %t and %d launches, want the outside team %s's current, launched attempt",
				hold.attempt, hold.source, hold.task, attempt.TeamIssue, attempt.Current, len(attempt.Launches), tree.outside)
		}
		match := slices.IndexFunc(launched, func(l admittedParkLaunch) bool { return hold.worker.pid != 0 && l.pid == hold.worker.pid })
		if match < 0 {
			match = slices.IndexFunc(launched, func(l admittedParkLaunch) bool {
				return slices.Contains(slices.Collect(maps.Values(l.env)), hold.attempt)
			})
		}
		if match < 0 {
			match = slices.IndexFunc(launched, func(l admittedParkLaunch) bool { return l.role == attempt.Definition.Role })
		}
		if match < 0 {
			match = i
		}
		holds[i].worker = launched[match].admittedParkWorker
		t.Logf("the outside team %s holds %s's task %s at attempt %s with %d launches in Dispatch; its process %d runs with %v",
			tree.outside, hold.source, hold.task, hold.attempt, len(attempt.Launches), launched[match].pid, launched[match].env)
	}
}

type admittedParkTeam struct {
	before []int
	plan   string
}

type admittedParkLaunch struct {
	admittedParkWorker
	env map[string]string
}

func (p *admittedParkRig) launchedPids() []int {
	var pids []int
	files, _ := filepath.Glob(filepath.Join(p.pids, "*.*"))
	for _, file := range files {
		raw, _ := os.ReadFile(file)
		for _, field := range strings.Fields(string(raw)) {
			if pid, err := strconv.Atoi(field); err == nil {
				pids = append(pids, pid)
			}
		}
	}
	return pids
}

func (p *admittedParkRig) outsideLaunches(tree admittedParkTree) []admittedParkLaunch {
	var fresh []admittedParkLaunch
	for _, pid := range p.launchedPids() {
		if slices.Contains(p.teams[tree.name].before, pid) {
			continue
		}
		cmdline, err := os.ReadFile("/proc/" + strconv.Itoa(pid) + "/cmdline")
		if err != nil || !strings.Contains(string(cmdline), "TestIdleRigRoleProcess") {
			continue
		}
		environ, err := os.ReadFile("/proc/" + strconv.Itoa(pid) + "/environ")
		if err != nil {
			continue
		}
		env := map[string]string{}
		for _, variable := range strings.Split(string(environ), "\x00") {
			name, value, ok := strings.Cut(variable, "=")
			if ok && strings.HasPrefix(name, "LEGION_") && !strings.Contains(name, "SECRET") && !strings.Contains(name, "TOKEN") {
				env[name] = value
			}
		}
		state, started, err := admittedParkStat(pid)
		role := env["LEGION_ROLE"]
		if err != nil || state == "Z" || state == "X" || role == string(claim.RoleArchitect) || role == string(claim.RolePlanner) ||
			!slices.Contains([]string{tree.outside, tree.root, tree.child}, env["LEGION_ISSUE"]) {
			continue
		}
		fresh = append(fresh, admittedParkLaunch{admittedParkWorker{issue: env["LEGION_ISSUE"], role: role, pid: pid, started: started}, env})
	}
	return fresh
}

func (p *admittedParkRig) outsideRuns(t *testing.T) {
	t.Helper()
	for _, tree := range p.trees {
		holds := p.holds[tree.name]
		for i := range holds {
			hold := &holds[i]
			raw, _ := os.ReadFile(filepath.Join(p.pids, tree.outside+"."+string(hold.role)))
			starts := strings.Fields(string(raw))
			if hold.worker.pid == 0 && len(starts) == 1 {
				if worker, err := admittedParkProcess(p.pids, tree.outside, string(hold.role)); err == nil {
					hold.worker = worker
				}
			}
			if hold.worker.pid == 0 && len(starts) < 2 {
				continue
			}
			if runs, how := hold.worker.runs(); !runs || len(starts) > 1 {
				t.Fatalf("the outside team %s's %s process for %s's task %s (attempt %s) ended while the rig waited: of the %d processes %v started for that role, the first (pid %d) is %s; the team's processes for other trees' tasks must run through the whole test\nthe daemon's log lines naming %s:\n%s",
					tree.outside, hold.role, hold.source, hold.task, hold.attempt, len(starts), starts, hold.worker.pid, how, tree.outside, p.logLines(tree.outside, 60))
			}
		}
	}
}

func (p *admittedParkRig) outsideKept(t *testing.T, tree admittedParkTree) {
	t.Helper()
	for _, hold := range p.holds[tree.name] {
		if runs, how := hold.worker.runs(); !runs {
			t.Fatalf("(o) the outside team %s's original %s worker process %d on %s's task %s (attempt %s) is %s after the stop of %s",
				tree.outside, hold.worker.role, hold.worker.pid, hold.source, hold.task, hold.attempt, how, tree.root)
		}
		var snapshot dispatch.WorkflowSnapshot
		dispatchCallAs(t, p.board.base, http.MethodGet, "/api/v2/issues/"+hold.source+"/workflow", nil, &snapshot, asPerson)
		held := false
		for _, slot := range snapshot.Tasks {
			held = held || slot.Key == hold.task && slot.Attempt == hold.attempt && slot.ClosedAt == nil && !slot.Cancelled
		}
		if !held {
			t.Fatalf("(o) Dispatch no longer holds %s's task %s at the outside team's attempt %s after the stop of %s: %+v", hold.source, hold.task, hold.attempt, tree.root, snapshot.Tasks)
		}
	}
	t.Logf("(o) the outside team %s kept its original processes and attempts %+v", tree.outside, p.holds[tree.name])
}

func (p *admittedParkRig) park(t *testing.T, tree admittedParkTree, write func(*testing.T) (int, []byte), want string, proven, replay bool) {
	t.Helper()
	p.parkInOrder(t, tree, write, want, proven, replay, false)
}

func (p *admittedParkRig) parkInOrder(t *testing.T, tree admittedParkTree, write func(*testing.T) (int, []byte), want string, proven, replay, noticeFirst bool) {
	t.Helper()
	p.taskSettled(t, tree.child)
	if tree.grandchild != "" {
		p.taskSettled(t, tree.grandchild)
	}
	child := p.worker(t, tree.child)
	var roots []admittedParkWorker
	for _, worker := range p.liveWorkers(tree.root) {
		if !slices.ContainsFunc(p.holds[tree.name], func(hold admittedParkHold) bool { return hold.worker.pid == worker.pid }) {
			roots = append(roots, worker)
		}
	}
	if slices.ContainsFunc(p.holds[tree.name], func(hold admittedParkHold) bool { return hold.worker.pid == child.pid }) {
		t.Fatalf("premise: the worker process %d found for %s is the outside team's", child.pid, tree.child)
	}
	var grand []admittedParkWorker
	logged := 0
	if tree.grandchild != "" {
		grand = append(grand, p.worker(t, tree.grandchild))
		logged = len(strings.Split(p.rigOf(tree.grandchild).logs.String(), "\n"))
		if seen := p.stopsSeen(t, tree.grandchild); len(seen) != 0 {
			t.Fatalf("premise: %s holds stop receipts %v before the move", tree.grandchild, seen)
		}
	}
	starts, prompts := p.starts(tree.child), p.prompts(tree.child)
	if seen := p.stopsSeen(t, tree.child); len(seen) != 0 {
		t.Fatalf("premise: %s holds stop receipts %v before the move", tree.child, seen)
	}
	if slices.Contains(p.active, tree.name) {
		var active, waiting api.OperatorClaim
		if !testwait.Holds(testwait.Bounded(t, admittedParkExit, testwait.Margin()), admittedParkPoll, func() bool {
			active, waiting = p.architectClaim(tree.child), p.architectClaim(tree.root)
			return active.InTurn && waiting.Token != "" && !waiting.InTurn
		}) {
			t.Fatalf("premise: %s's architect claim %+v is not in a turn, or %s's architect claim %+v is not waiting", tree.child, active, tree.root, waiting)
		}
		t.Logf("local workers before the move: %s's architect claim %s is active, in a turn since %v; %s's architect claim %s waits, its last turn ended %v",
			tree.child, active.Token, active.LastTurnStart, tree.root, waiting.Token, waiting.LastTurnEnd)
	}
	t.Logf("before the move: %s's %s worker is pid %d; %s has %d live worker processes %+v; grandchild workers %+v",
		tree.child, child.role, child.pid, tree.root, len(roots), roots, grand)
	p.quiet(t)
	since := p.holdDispatch(t)
	status, answer := write(t)
	if status != http.StatusOK {
		t.Fatalf("the move of %s to backlog = %d %s, want 200", tree.root, status, answerNote(answer))
	}
	event := p.committed(t, tree.root, "status")
	if want == "" {
		want, proven = event.actor(), event.Actor.Proven
	}
	t.Logf("Dispatch committed event %d, %s at sequence %d of %s at %s: actor %s proven %t, changed %v, status %s, status_role %q",
		event.ID, event.Type, event.Seq, tree.root, event.CreatedAt, event.actor(), event.Actor.Proven, event.Payload.Changed, event.Payload.Status, event.Payload.StatusRole)
	if event.actor() != want || event.Actor.Proven != proven || event.Payload.Status != "backlog" || event.Payload.StatusRole != "" {
		t.Fatalf("premise: the committed move is %s proven %t to %s with status_role %q, want %s proven %t to backlog with none",
			event.actor(), event.Actor.Proven, event.Payload.Status, event.Payload.StatusRole, want, proven)
	}
	source, notices, others := p.heldMove(t, tree, event.Seq, since)
	notice := admittedParkDecode(notices[0].Data)
	t.Logf("held every Dispatch issue event after stream message %d: %s's event %d as stream messages %v; %s's issue.stopped at its own sequence %d by %s at by_seq %d (cause %s) as stream messages %v; %d others",
		since, tree.root, event.Seq, admittedParkSequences(source), tree.child, notice.Seq, notice.Payload.By, notice.Payload.BySeq, notice.Payload.Cause,
		admittedParkSequences(notices), len(others))
	if notice.Payload.By != tree.root || notice.Payload.BySeq != event.Seq || !p.ownNotice(t, tree.child, notice) {
		t.Fatalf("Dispatch's issue.stopped notice of %s at its sequence %d names %s at by_seq %d, want its own event naming %s at %d", tree.child, notice.Seq, notice.Payload.By, notice.Payload.BySeq, tree.root, event.Seq)
	}
	exited := func() bool {
		for _, worker := range append(append([]admittedParkWorker{child}, roots...), grand...) {
			if runs, _ := worker.runs(); runs {
				return false
			}
		}
		return true
	}
	ended := func(held string) {
		t.Helper()
		if !testwait.Holds(testwait.Bounded(t, admittedParkExit, testwait.Margin()), admittedParkPoll, exited) {
			_, how := child.runs()
			left := []string{}
			for _, worker := range append(append([]admittedParkWorker{child}, roots...), grand...) {
				if runs, state := worker.runs(); runs {
					left = append(left, fmt.Sprintf("%s %s pid %d %s", worker.issue, worker.role, worker.pid, state))
				}
			}
			t.Fatalf("(a) %s's %s worker process %d still runs %s after the daemon took %s's move to backlog at sequence %d by %s, %s (%s); still running: %v; "+
				"receipts of %s %v; %s %+v; %s %+v\n%s",
				tree.child, child.role, child.pid, admittedParkExit, tree.root, event.Seq, event.actor(), held, how, left, tree.child, p.stopsSeen(t, tree.child),
				tree.root, p.row(t, tree.root), tree.child, p.row(t, tree.child), p.diagnose())
		}
		read := readIssue(t, p.pool, tree.child)
		if read.StoppedBy != tree.root || record.InWorkflow(*read) {
			t.Fatalf("(b) %s stands %s at %s stopped by %q (%s), want out of the workflow and stopped by %s", tree.child, read.Status, read.Phase, read.StoppedBy, held, tree.root)
		}
	}
	first, second := others, notices
	if noticeFirst {
		first, second = notices, others
	}
	p.deliver(t, first)
	if !noticeFirst {
		p.taken(t, tree.root, event.Seq)
		ended("with its issue.stopped notice still held")
	}
	mid := p.stopsSeen(t, tree.child)[tree.root]
	_, how := child.runs()
	t.Logf("before the second delivery: %s's receipt by %s %+v; %s %+v; %s %+v; %s's worker %d %s",
		tree.child, tree.root, mid, tree.root, p.row(t, tree.root), tree.child, p.row(t, tree.child), tree.child, child.pid, how)
	p.deliver(t, second)
	p.taken(t, tree.root, event.Seq)
	if noticeFirst {
		ended("its issue.stopped notice delivered first")
	}
	childSeen, rootSeen, row := p.stopsSeen(t, tree.child), p.stopsSeen(t, tree.root), p.row(t, tree.root)
	t.Logf("receipts: issue_stops_seen %s by %s = %+v; %s by %s = %+v; %s stop_seq %d, stop_actor %q; %s stop_actor %q",
		tree.child, tree.root, childSeen[tree.root], tree.root, tree.root, rootSeen[tree.root], tree.root, row.stopSeq, row.stopActor,
		tree.child, p.row(t, tree.child).stopActor)
	if childSeen[tree.root].BySeq != event.Seq || row.stopSeq != event.Seq {
		t.Fatalf("(c) the stop is recorded at %s's receipt %d and %s's stop_seq %d, want both at sequence %d",
			tree.child, childSeen[tree.root].BySeq, tree.root, row.stopSeq, event.Seq)
	}
	if mid.BySeq != 0 && (!childSeen[tree.root].At.Equal(mid.At) || childSeen[tree.root].BySeq != mid.BySeq) {
		t.Fatalf("(c) the second delivery moved %s's receipt from %+v to %+v: the stop applied twice", tree.child, mid, childSeen[tree.root])
	}
	if row.stopActor != want {
		t.Fatalf("(d) %s's stop_actor is %q, want %q", tree.root, row.stopActor, want)
	}
	idleRigEventually(t, "no start owed to "+tree.child, func() bool { return len(startRowsOf(t, p.pool, tree.child)) == 0 })
	if testwait.Holds(admittedParkStartQuiet, idleRigPoll, func() bool { return p.starts(tree.child) > starts || p.prompts(tree.child) > prompts }) {
		t.Fatalf("(e) after the stop %s started %d role processes (was %d) and took %d prompts (was %d)",
			tree.child, p.starts(tree.child), starts, p.prompts(tree.child), prompts)
	}
	if tree.grandchild != "" {
		p.grandchildStopped(t, tree, event.Seq, others, logged)
	}
	if tree.outside != "" {
		p.outsideKept(t, tree)
	}
	if replay {
		p.replay(t, tree, event.Seq)
	}
}

// taskSettled waits until key's own task process, the "-task-" claim that key's team runs in key's pod after
// key's admission, is registered and has taken its first prompt. Before that process starts, an update round of
// the pod ends and starts key's architect again. So a worker or a count read earlier names an architect the
// round already ended, and reads the later starts and prompt as ones after the stop. In a local run at
// 585e8e08 merged with main a90ab40d, the child's task process registered 4.5 s after its admission and 1.7 s
// before the park's stop; the rig had read the child's worker and counts before the round. The claim's state after
// that first prompt does not matter: in a local run of Compat (a tree with an outside team) at 07976b96, the child's
// task claim registered and took its prompt, and a wait for it to stand ready or working timed out.
func (p *admittedParkRig) taskSettled(t *testing.T, key string) {
	t.Helper()
	p.taskSettledPast(t, key, 0, 0)
}

// taskSettledPast waits as taskSettled does for a registration and a prompt of key's own task process past the
// counts registered and prompted, which taskSeen read earlier.
func (p *admittedParkRig) taskSettledPast(t *testing.T, key string, registeredBefore, promptedBefore int) {
	t.Helper()
	r := p.rigOf(key)
	last := "no task claim"
	if !testwait.Holds(testwait.Bounded(t, admittedParkExit, testwait.Margin()), admittedParkPoll, func() bool {
		last = "no task claim"
		for _, c := range r.api.claims() {
			if c.Issue != key || !strings.Contains(string(c.Token), "-task-") {
				continue
			}
			role := string(c.Role)
			registered, prompted := r.agents.role(key, role).Registered, len(r.agents.prompts(key, role))
			last = fmt.Sprintf("task claim %s (role %s, %s, in a turn %t, round %q): registered %d, prompts %d", c.Token, role, c.State, c.InTurn, c.UpdateRound, registered, prompted)
			if registered > registeredBefore && prompted > promptedBefore {
				if p.taskRoles == nil {
					p.taskRoles = map[string]string{}
				}
				p.taskRoles[key] = role
				return true
			}
		}
		return false
	}) {
		t.Fatalf("%s's own task process did not register and take a prompt past %d registrations and %d prompts within %s: %s\nclaims: %+v",
			key, registeredBefore, promptedBefore, admittedParkExit, last, r.api.claims())
	}
	t.Logf("%s's own task process settled (past %d registrations and %d prompts) before the rig read the workers and counts: %s", key, registeredBefore, promptedBefore, last)
}

// taskSeen reads how often key's own task process, of the role taskSettled found, registered and was prompted.
func (p *admittedParkRig) taskSeen(t *testing.T, key string) (registered, prompted int) {
	t.Helper()
	role, ok := p.taskRoles[key]
	if !ok {
		t.Fatalf("premise: no own task process of %s settled before", key)
	}
	r := p.rigOf(key)
	return r.agents.role(key, role).Registered, len(r.agents.prompts(key, role))
}

func (p *admittedParkRig) grandchildStopped(t *testing.T, tree admittedParkTree, seq int64, held []*jetstream.RawStreamMsg, logged int) {
	t.Helper()
	key, r := tree.grandchild, p.rigOf(tree.grandchild)
	var notice admittedParkEnvelope
	for _, msg := range held {
		if strings.HasSuffix(msg.Subject, "."+key+".issue.stopped") {
			notice = admittedParkDecode(msg.Data)
		}
	}
	if notice.Payload.By != tree.root || notice.Payload.BySeq != seq || !p.ownNotice(t, key, notice) {
		t.Fatalf("(g) Dispatch's issue.stopped notice of %s at its sequence %d names %s at by_seq %d, want its own event naming %s at %d", key, notice.Seq, notice.Payload.By, notice.Payload.BySeq, tree.root, seq)
	}
	idleRigEventually(t, fmt.Sprintf("the daemon of project %s to claim %s's stop by %s at by_seq %d", r.cfg.Project, key, tree.root, seq), func() bool {
		return p.stopsSeen(t, key)[tree.root].BySeq == seq
	})
	seen, row, read := p.stopsSeen(t, key), p.row(t, key), readIssue(t, r.pool, key)
	lines := strings.Split(r.logs.String(), "\n")
	traced := 0
	for _, line := range lines[min(logged, len(lines)):] {
		var entry map[string]any
		if json.Unmarshal([]byte(line), &entry) == nil && entry["msg"] == "workflow: a stop reached an issue" && entry["issue"] == key && entry["by"] == tree.root {
			traced++
		}
	}
	working := slices.ContainsFunc(r.api.claims(), func(c api.OperatorClaim) bool { return c.Issue == key && idleRigWorking(c) })
	t.Logf("(g) the daemon of project %s took %s's issue.stopped at its sequence %d by %s at by_seq %d: receipt %+v, stopped_by %q, stop_seq %d, status %s at %s; %d \"workflow: a stop reached an issue\" lines name it since the move; a working claim stands: %t",
		r.cfg.Project, key, notice.Seq, notice.Payload.By, notice.Payload.BySeq, seen[tree.root], row.stoppedBy, row.stopSeq, read.Status, read.Phase, traced, working)
	if seen[tree.root].BySeq != seq || read.StoppedBy != tree.root || record.InWorkflow(*read) || traced != 1 || working {
		t.Fatalf("(g) %s holds receipt %+v, stands %s at %s stopped by %q, has %d stop trace lines and a working claim %t; want the receipt of %s at %d, out of the workflow stopped by it, one trace line and no working claim\n%s",
			key, seen[tree.root], read.Status, read.Phase, read.StoppedBy, traced, working, tree.root, seq, p.logLines(key, 60))
	}
}

const admittedParkHeldPrefix = "notifications.held.dispatch.issue."

func (p *admittedParkRig) holdDispatch(t *testing.T) uint64 {
	t.Helper()
	stream, err := p.js.Stream(t.Context(), "ENVOY_NOTIFICATIONS")
	if err != nil {
		t.Fatalf("open the notification stream: %v", err)
	}
	info, err := stream.Info(t.Context())
	if err != nil {
		t.Fatalf("read the notification stream: %v", err)
	}
	p.transform(t, &jetstream.SubjectTransformConfig{Source: "notifications.dispatch.issue.>", Destination: admittedParkHeldPrefix + ">"})
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
		defer cancel()
		if err := p.setTransform(ctx, nil); err != nil {
			t.Errorf("clear the hold of Dispatch's issue events: %v", err)
		}
	})
	return info.State.LastSeq
}

func (p *admittedParkRig) heldMove(t *testing.T, tree admittedParkTree, seq int64, since uint64) (source, notices, others []*jetstream.RawStreamMsg) {
	t.Helper()
	var held []*jetstream.RawStreamMsg
	grand := 0
	if !testwait.Holds(testwait.Bounded(t, admittedParkExit, testwait.Margin()), admittedParkPoll, func() bool {
		held, source, notices, others, grand = p.heldSince(t, since), nil, nil, nil, 0
		for _, msg := range held {
			switch decoded := admittedParkDecode(msg.Data); {
			case strings.HasSuffix(msg.Subject, "."+tree.child+".issue.stopped"):
				notices = append(notices, msg)
			case decoded.IssueKey == tree.root && decoded.Seq == seq:
				source = append(source, msg)
				others = append(others, msg)
			default:
				if tree.grandchild != "" && strings.HasSuffix(msg.Subject, "."+tree.grandchild+".issue.stopped") {
					grand++
				}
				others = append(others, msg)
			}
		}
		return len(source) >= 2 && len(notices) >= 2 && (tree.grandchild == "" || grand >= 2)
	}) {
		subjects := make([]string, 0, len(held))
		for _, msg := range held {
			subjects = append(subjects, fmt.Sprintf("%d %s", msg.Sequence, msg.Subject))
		}
		t.Fatalf("Dispatch's two copies of %s's event %d and of %s's issue.stopped notice are not all held after stream message %d; held: %v",
			tree.root, seq, tree.child, since, subjects)
	}
	p.transform(t, nil)
	return source, notices, others
}

func (p *admittedParkRig) heldSince(t *testing.T, since uint64) []*jetstream.RawStreamMsg {
	t.Helper()
	stream, err := p.js.Stream(t.Context(), "ENVOY_NOTIFICATIONS")
	if err != nil {
		t.Fatalf("open the notification stream: %v", err)
	}
	var held []*jetstream.RawStreamMsg
	for next := since + 1; ; {
		msg, err := stream.GetMsg(t.Context(), next, jetstream.WithGetMsgSubject(admittedParkHeldPrefix+">"))
		if errors.Is(err, jetstream.ErrMsgNotFound) {
			return held
		}
		if err != nil {
			t.Fatalf("read the held messages from stream message %d: %v", next, err)
		}
		held = append(held, msg)
		next = msg.Sequence + 1
	}
}

func (p *admittedParkRig) deliver(t *testing.T, held []*jetstream.RawStreamMsg) {
	t.Helper()
	if len(held) == 0 {
		return
	}
	marks := p.logMarks()
	var last uint64
	for _, stored := range held {
		msg := &nats.Msg{Subject: "notifications.dispatch.issue." + strings.TrimPrefix(stored.Subject, admittedParkHeldPrefix), Data: stored.Data, Header: nats.Header{}}
		for key, values := range stored.Header {
			if !strings.EqualFold(key, "Nats-Msg-Id") {
				msg.Header[key] = values
			}
		}
		ack, err := p.js.PublishMsg(t.Context(), msg)
		if err != nil {
			t.Fatalf("deliver held stream message %d on %s: %v", stored.Sequence, msg.Subject, err)
		}
		last = ack.Sequence
	}
	p.acknowledged(t, last, marks, fmt.Sprintf("the %d delivered messages", len(held)))
}

func (p *admittedParkRig) quiet(t *testing.T) {
	t.Helper()
	stream, err := p.js.Stream(t.Context(), "ENVOY_NOTIFICATIONS")
	if err != nil {
		t.Fatalf("open the notification stream: %v", err)
	}
	newest, err := stream.GetLastMsgForSubject(t.Context(), "notifications.dispatch.issue.>")
	if err != nil {
		t.Fatalf("read the newest Dispatch issue message: %v", err)
	}
	p.acknowledged(t, newest.Sequence, p.logMarks(), "every Dispatch issue message before the move")
}

func (p *admittedParkRig) logMarks() map[*idleWakeRig]int {
	marks := map[*idleWakeRig]int{}
	for _, r := range p.rigs() {
		marks[r] = len(strings.Split(r.logs.String(), "\n"))
	}
	return marks
}

func (p *admittedParkRig) acknowledged(t *testing.T, last uint64, marks map[*idleWakeRig]int, what string) {
	t.Helper()
	stream, err := p.js.Stream(t.Context(), "ENVOY_NOTIFICATIONS")
	if err != nil {
		t.Fatalf("open the notification stream: %v", err)
	}
	floors := func() (bool, string) {
		all, read := true, []string{}
		for _, r := range p.rigs() {
			name := "legion-go-" + r.cfg.Project + "-dispatch"
			consumer, err := stream.Consumer(t.Context(), name)
			if err != nil {
				all, read = false, append(read, fmt.Sprintf("%s: %v", name, err))
				continue
			}
			info := consumer.CachedInfo()
			all = all && info.AckFloor.Stream >= last
			read = append(read, fmt.Sprintf("%s: ack floor %d, delivered %d, ack pending %d, redelivered %d, pending %d",
				name, info.AckFloor.Stream, info.Delivered.Stream, info.NumAckPending, info.NumRedelivered, info.NumPending))
		}
		return all, strings.Join(read, "; ")
	}
	if !testwait.Holds(testwait.Bounded(t, 3*admittedParkExit, testwait.Margin()), admittedParkPoll, func() bool { p.outsideRuns(t); all, _ := floors(); return all }) {
		_, read := floors()
		var stuck, keys []string
		for _, r := range p.rigs() {
			consumer, err := stream.Consumer(t.Context(), "legion-go-"+r.cfg.Project+"-dispatch")
			if err != nil {
				continue
			}
			floor := consumer.CachedInfo().AckFloor.Stream
			for seq := floor + 1; seq <= min(floor+12, last); seq++ {
				msg, err := stream.GetMsg(t.Context(), seq)
				if err != nil {
					continue
				}
				stuck = append(stuck, fmt.Sprintf("%s %d %s", r.cfg.Project, seq, msg.Subject))
				for _, part := range strings.Split(msg.Subject, ".") {
					if strings.Contains(part, "-") && slices.ContainsFunc(p.rigs(), func(rig *idleWakeRig) bool { return claim.ProjectOfKey(part) == rig.cfg.Project }) {
						keys = append(keys, strings.ToLower(part)+`"`, strings.ToLower(part)+"-")
					}
				}
			}
		}
		lines := []string{}
		for _, r := range p.rigs() {
			logged, own := strings.Split(r.logs.String(), "\n"), []string{}
			for _, line := range logged[min(marks[r], len(logged)):] {
				lower := strings.ToLower(line)
				if strings.Contains(line, `"event_id"`) || strings.Contains(line, `"consumer"`) || strings.Contains(line, "intake") ||
					slices.ContainsFunc(keys, func(key string) bool { return strings.Contains(lower, key) }) {
					own = append(own, r.cfg.Project+": "+line)
				}
			}
			if len(own) > 120 {
				own = append(own[:20], append([]string{fmt.Sprintf("… %d lines left out …", len(own)-120)}, own[len(own)-100:]...)...)
			}
			lines = append(lines, own...)
		}
		t.Fatalf("the daemons have not acknowledged %s through stream message %d: %s\nthe first messages past each floor: %v\ntheir intake log lines and every line about those messages' issues since then:\n%s",
			what, last, read, stuck, strings.Join(lines, "\n"))
	}
}

func admittedParkSequences(msgs []*jetstream.RawStreamMsg) []uint64 {
	sequences := make([]uint64, 0, len(msgs))
	for _, msg := range msgs {
		sequences = append(sequences, msg.Sequence)
	}
	return sequences
}

type admittedParkEnvelope struct {
	IssueKey string `json:"issue_key"`
	Seq      int64  `json:"seq"`
	Type     string `json:"type"`
	Payload  struct {
		By    string `json:"by"`
		BySeq int64  `json:"by_seq"`
		Cause string `json:"cause"`
	} `json:"payload"`
}

func admittedParkDecode(data []byte) admittedParkEnvelope {
	var envelope struct {
		Payload json.RawMessage `json:"payload"`
	}
	var event admittedParkEnvelope
	if json.Unmarshal(data, &envelope) != nil {
		return event
	}
	_ = json.Unmarshal(admittedParkUnquoted(envelope.Payload), &event)
	var inner struct {
		Payload json.RawMessage `json:"payload"`
	}
	if json.Unmarshal(admittedParkUnquoted(envelope.Payload), &inner) == nil && len(inner.Payload) > 0 {
		_ = json.Unmarshal(admittedParkUnquoted(inner.Payload), &event.Payload)
	}
	return event
}

func admittedParkUnquoted(raw json.RawMessage) []byte {
	var text string
	if json.Unmarshal(raw, &text) == nil {
		return []byte(text)
	}
	return raw
}

func (p *admittedParkRig) transform(t *testing.T, transform *jetstream.SubjectTransformConfig) {
	t.Helper()
	if err := p.setTransform(t.Context(), transform); err != nil {
		t.Fatal(err)
	}
}

func (p *admittedParkRig) setTransform(ctx context.Context, transform *jetstream.SubjectTransformConfig) error {
	stream, err := p.js.Stream(ctx, "ENVOY_NOTIFICATIONS")
	if err != nil {
		return fmt.Errorf("open the notification stream: %w", err)
	}
	info, err := stream.Info(ctx)
	if err != nil {
		return fmt.Errorf("read the notification stream's configuration: %w", err)
	}
	config := info.Config
	config.SubjectTransform = transform
	if _, err := p.js.UpdateStream(ctx, config); err != nil {
		return fmt.Errorf("set the notification stream's subject transform to %+v: %w", transform, err)
	}
	return nil
}

func (p *admittedParkRig) provenWrite(t *testing.T, session, method, path string, body any) (int, []byte) {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	token := sharedScratchBroker().mint(session, p.cfg.Project, false, keyThumbprint(t, key))
	client := &http.Client{Timeout: 10 * time.Second, Transport: cipherclient.NewDPoPTransport(key, http.DefaultTransport)}
	base := p.board.base
	if p.takes != nil {
		base = p.takes.url
	}
	return dispatchAnswerWithClient(t, client, base, method, path, body, func(request *http.Request) {
		request.Header.Set("Authorization", "DPoP "+token)
	})
}

func (p *admittedParkRig) titleEdit(t *testing.T, tree admittedParkTree, body map[string]any) {
	t.Helper()
	child := p.worker(t, tree.child)
	status, answer := dispatchAnswerWith(t, p.board.base, http.MethodPatch, "/api/v1/issues/"+tree.root, body, bearing(scratchAgentToken))
	if status != http.StatusOK {
		t.Fatalf("PATCH %s %v = %d %s, want 200", tree.root, body, status, answerNote(answer))
	}
	event := p.committed(t, tree.root, "title")
	t.Logf("Dispatch committed event %d, %s at sequence %d of %s: actor %s, changed %v, status %s",
		event.ID, event.Type, event.Seq, tree.root, event.actor(), event.Payload.Changed, event.Payload.Status)
	stored := p.envelope(t, tree.root, event.Seq)
	dispatchHandled(t, p.js, p.cfg.Project, stored.Sequence)
	p.unstopped(t, tree, child)
}

func (p *admittedParkRig) refusedPark(t *testing.T, tree admittedParkTree, body map[string]any) {
	t.Helper()
	child := p.worker(t, tree.child)
	before := len(p.events(t, tree.root))
	status, answer := dispatchAnswerWith(t, p.board.base, http.MethodPatch, "/api/v1/issues/"+tree.root, body, bearing(scratchAgentToken))
	var read struct {
		Status string `json:"status"`
	}
	dispatchCall(t, p.board.base, http.MethodGet, "/api/v1/issues/"+tree.root, nil, &read)
	after := len(p.events(t, tree.root))
	t.Logf("with proven_sessions on, PATCH %s %v = %d %s; %s stands %s with %d events, %d before", tree.root, body, status, answerNote(answer), tree.root, read.Status, after, before)
	if status != http.StatusForbidden || refusalCode(answer) != "STATUS_WRITE_NOT_PERMITTED" || read.Status == "backlog" || after != before {
		t.Fatalf("Dispatch answered %d %s and %s stands %s with %d events, %d before; want 403 STATUS_WRITE_NOT_PERMITTED and nothing committed",
			status, answerNote(answer), tree.root, read.Status, after, before)
	}
	p.unstopped(t, tree, child)
}

func (p *admittedParkRig) unstopped(t *testing.T, tree admittedParkTree, child admittedParkWorker) {
	t.Helper()
	if testwait.Holds(admittedParkQuiet, idleRigPoll, func() bool {
		runs, _ := child.runs()
		return !runs || p.row(t, tree.child).stoppedBy != "" || p.row(t, tree.root).stoppedBy != ""
	}) {
		_, how := child.runs()
		t.Fatalf("%s's worker process %d (%s) or a stop mark changed: %s %+v, %s %+v\n%s", tree.child, child.pid, how,
			tree.root, p.row(t, tree.root), tree.child, p.row(t, tree.child), p.diagnose())
	}
	if seen := p.stopsSeen(t, tree.child); len(seen) != 0 || !record.InWorkflow(*readIssue(t, p.pool, tree.child)) {
		t.Fatalf("%s holds stop receipts %v or left the workflow", tree.child, seen)
	}
}

func (p *admittedParkRig) setting(t *testing.T, want bool) {
	t.Helper()
	var projects []struct {
		Key            string `json:"key"`
		ProvenSessions bool   `json:"proven_sessions"`
	}
	dispatchCall(t, p.board.base, http.MethodGet, "/api/v1/projects", nil, &projects)
	rule := "unset"
	for _, entry := range p.board.command.Env {
		if value, ok := strings.CutPrefix(entry, admittedParkRule); ok {
			rule = strconv.Quote(value)
		}
	}
	for _, project := range projects {
		if project.Key != p.cfg.Project {
			continue
		}
		t.Logf("GET /api/v1/projects lists %s with proven_sessions %t; scratch Dispatch runs with %s%s", project.Key, project.ProvenSessions, admittedParkRule, rule)
		if project.ProvenSessions != want || slices.Contains(strings.Split(strings.Trim(rule, `"`), ","), p.cfg.Project) {
			t.Fatalf("%s has proven_sessions %t and the parent status rule lists %s, want proven_sessions %t and %s not listed", project.Key, project.ProvenSessions, rule, want, project.Key)
		}
		return
	}
	t.Fatalf("GET /api/v1/projects lists no project %s", p.cfg.Project)
}

func (p *admittedParkRig) envelope(t *testing.T, key string, seq int64) *jetstream.RawStreamMsg {
	t.Helper()
	ctx := t.Context()
	stream, err := p.js.Stream(ctx, "ENVOY_NOTIFICATIONS")
	if err != nil {
		t.Fatalf("open the notification stream: %v", err)
	}
	var stored *jetstream.RawStreamMsg
	idleRigEventually(t, fmt.Sprintf("the notification stream to hold an envelope of %s's event at sequence %d", key, seq), func() bool {
		for _, subject := range []string{
			"notifications.dispatch.issue." + p.cfg.Project + "." + key + ".issue.updated",
			"notifications.dispatch.issue." + key + ".issue.updated",
		} {
			for next := uint64(1); stored == nil; {
				msg, err := stream.GetMsg(ctx, next, jetstream.WithGetMsgSubject(subject))
				if errors.Is(err, jetstream.ErrMsgNotFound) {
					break
				}
				if err != nil {
					t.Fatalf("read %s from stream message %d: %v", subject, next, err)
				}
				if admittedParkEnvelopeSeq(msg.Data, key) == seq {
					stored = msg
				}
				next = msg.Sequence + 1
			}
		}
		return stored != nil
	})
	return stored
}

func (p *admittedParkRig) replay(t *testing.T, tree admittedParkTree, seq int64) {
	t.Helper()
	ctx := t.Context()
	stored := p.envelope(t, tree.root, seq)
	before := map[string]record.StopSeen{tree.root: p.stopsSeen(t, tree.root)[tree.root], tree.child: p.stopsSeen(t, tree.child)[tree.root]}
	applied := p.loggedWhere("workflow: a stop reached an issue", func(entry map[string]any) bool { return entry["issue"] == tree.root })
	starts := p.starts(tree.child)
	ack, err := p.js.Publish(ctx, stored.Subject, stored.Data)
	if err != nil {
		t.Fatalf("republish stream message %d on %s: %v", stored.Sequence, stored.Subject, err)
	}
	dispatchHandled(t, p.js, p.cfg.Project, ack.Sequence)
	after := map[string]record.StopSeen{tree.root: p.stopsSeen(t, tree.root)[tree.root], tree.child: p.stopsSeen(t, tree.child)[tree.root]}
	again := p.loggedWhere("workflow: a stop reached an issue", func(entry map[string]any) bool { return entry["issue"] == tree.root })
	t.Logf("replayed stream message %d as %d: receipts %v then %v; applied %d then %d; role processes of %s %d then %d",
		stored.Sequence, ack.Sequence, before, after, applied, again, tree.child, starts, p.starts(tree.child))
	for key, seen := range before {
		if !after[key].At.Equal(seen.At) || after[key].BySeq != seen.BySeq {
			t.Fatalf("the replay moved %s's receipt from %+v to %+v", key, seen, after[key])
		}
	}
	if again != applied || p.starts(tree.child) != starts {
		t.Fatalf("the replay applied the stop again (%d, was %d) or started %s (%d role processes, was %d)", again, applied, tree.child, p.starts(tree.child), starts)
	}
}

func admittedParkEnvelopeSeq(data []byte, key string) int64 {
	var envelope struct {
		Payload json.RawMessage `json:"payload"`
	}
	if json.Unmarshal(data, &envelope) != nil {
		return 0
	}
	raw := []byte(envelope.Payload)
	var text string
	if json.Unmarshal(envelope.Payload, &text) == nil {
		raw = []byte(text)
	}
	var event struct {
		IssueKey string `json:"issue_key"`
		Seq      int64  `json:"seq"`
	}
	if json.Unmarshal(raw, &event) != nil || event.IssueKey != key {
		return 0
	}
	return event.Seq
}

func (p *admittedParkRig) events(t *testing.T, key string) []admittedParkEvent {
	t.Helper()
	var events []admittedParkEvent
	dispatchCall(t, p.board.base, http.MethodGet, "/api/v1/issues/"+key+"/events", nil, &events)
	return events
}

func (p *admittedParkRig) committed(t *testing.T, key, field string) admittedParkEvent {
	t.Helper()
	events := p.events(t, key)
	for i := len(events) - 1; i >= 0; i-- {
		if events[i].Type == "issue.updated" && slices.Contains(events[i].Payload.Changed, field) {
			return events[i]
		}
	}
	t.Fatalf("%s's event log holds no issue.updated that changed %s: %+v", key, field, events)
	return admittedParkEvent{}
}

func (p *admittedParkRig) taken(t *testing.T, key string, seq int64) {
	t.Helper()
	idleRigEventually(t, fmt.Sprintf("the daemon to take %s's event at sequence %d", key, seq), func() bool {
		read := readIssue(t, p.rigOf(key).pool, key)
		return read != nil && int64(read.LastDispatchSeq) >= seq
	})
}

func (p *admittedParkRig) roles(key string) []string {
	files, _ := filepath.Glob(filepath.Join(p.pids, key+".*"))
	roles := make([]string, 0, len(files))
	for _, file := range files {
		roles = append(roles, strings.TrimPrefix(filepath.Base(file), key+"."))
	}
	return roles
}

func (p *admittedParkRig) worker(t *testing.T, key string) admittedParkWorker {
	t.Helper()
	r := p.rigOf(key)
	var found admittedParkWorker
	last := "no working claim"
	if !testwait.Holds(testwait.Remaining(t), admittedParkPoll, func() bool {
		if !slices.ContainsFunc(r.api.claims(), func(c api.OperatorClaim) bool { return c.Issue == key && idleRigWorking(c) }) {
			return false
		}
		last = "a working claim, and no registered role process"
		for _, role := range p.roles(key) {
			if r.agents.role(key, role).Registered == 0 {
				continue
			}
			worker, err := admittedParkProcess(p.pids, key, role)
			if err != nil {
				last = err.Error()
				continue
			}
			found = worker
			return true
		}
		return false
	}) {
		t.Fatalf("no worker process of %s is registered and working: %s\nclaims: %+v\nthe daemon's log lines naming %s:\n%s\n%s\n%s",
			key, last, r.api.claims(), key, p.logLines(key, 200), p.admissionReading(t, key), r.diagnose())
	}
	return found
}

func (p *admittedParkRig) logLines(key string, most int) string {
	var named []string
	for _, line := range strings.Split(p.rigOf(key).logs.String(), "\n") {
		if strings.Contains(line, `"`+key+`"`) || strings.Contains(line, "-"+strings.ToLower(key)+"-") || strings.Contains(line, "-"+strings.ToLower(key)+`"`) {
			named = append(named, line)
		}
	}
	if len(named) > most {
		named = append(named[:most/2], append([]string{fmt.Sprintf("… %d lines left out …", len(named)-most)}, named[len(named)-most/2:]...)...)
	}
	return strings.Join(named, "\n")
}

func (p *admittedParkRig) admissionReading(t *testing.T, key string) string {
	t.Helper()
	r := p.rigOf(key)
	var out strings.Builder
	for _, tree := range p.trees {
		if tree.child == key || tree.root == key || tree.grandchild == key {
			fmt.Fprintf(&out, "the same filter finds %d daemon log lines naming %s and %d naming %s\n",
				admittedParkLines(p.logLines(tree.root, 1<<30)), tree.root, admittedParkLines(p.logLines(tree.child, 1<<30)), tree.child)
		}
	}
	if read := readIssue(t, r.pool, key); read != nil {
		parent := "none"
		if read.Parent != nil {
			parent = *read.Parent
		}
		fmt.Fprintf(&out, "the daemon records %s: tree %q, parent %s, status %s, dispatch status %s, phase %s, last dispatch seq %d, handed over %t, stopped by %q\n",
			key, read.Tree, parent, read.Status, read.DispatchStatus, read.Phase, read.LastDispatchSeq, read.HandedOver, read.StoppedBy)
	} else {
		fmt.Fprintf(&out, "the daemon holds no record of %s\n", key)
	}
	var slotted bool
	_ = r.pool.QueryRow(t.Context(), `select exists (select 1 from slots where issue = $1)`, key).Scan(&slotted)
	fmt.Fprintf(&out, "%s holds an admission slot: %t\n", key, slotted)
	state := r.api.state()
	for _, tree := range p.trees {
		if tree.child != key && tree.root != key && tree.grandchild != key {
			continue
		}
		for _, member := range []string{tree.root, tree.child, tree.grandchild} {
			if member == "" {
				continue
			}
			issue, _ := json.Marshal(p.rigOf(member).api.state().Issues[member])
			fmt.Fprintf(&out, "the state of %s on the daemon of its project: %s\n", member, issue)
		}
	}
	admission, _ := json.Marshal(state.Admission)
	fmt.Fprintf(&out, "the daemon's admission: %s\n", admission)
	status, workflow := dispatchAnswerAs(t, p.board.base, http.MethodGet, "/api/v2/issues/"+key+"/workflow", nil, asPerson)
	if len(workflow) > 4000 {
		workflow = workflow[:4000]
	}
	fmt.Fprintf(&out, "Dispatch's workflow of %s (%d): %s\n", key, status, workflow)
	if stream, err := p.js.Stream(t.Context(), "ENVOY_NOTIFICATIONS"); err == nil {
		consumers := stream.ListConsumers(t.Context())
		for info := range consumers.Info() {
			fmt.Fprintf(&out, "consumer %s: pending %d, ack pending %d, redelivered %d, delivered stream seq %d, ack floor stream seq %d, filters %v\n",
				info.Name, info.NumPending, info.NumAckPending, info.NumRedelivered, info.Delivered.Stream, info.AckFloor.Stream, info.Config.FilterSubjects)
		}
		if err := consumers.Err(); err != nil {
			fmt.Fprintf(&out, "list the notification stream's consumers: %v\n", err)
		}
	}
	return out.String()
}

func admittedParkLines(text string) int {
	if text == "" {
		return 0
	}
	return strings.Count(text, "\n") + 1
}

func (p *admittedParkRig) liveWorkers(key string) []admittedParkWorker {
	var live []admittedParkWorker
	for _, role := range p.roles(key) {
		if worker, err := admittedParkProcess(p.pids, key, role); err == nil {
			live = append(live, worker)
		}
	}
	return live
}

func admittedParkProcess(dir, key, role string) (admittedParkWorker, error) {
	raw, err := os.ReadFile(filepath.Join(dir, key+"."+role))
	if err != nil {
		return admittedParkWorker{}, err
	}
	lines := strings.Fields(string(raw))
	if len(lines) == 0 {
		return admittedParkWorker{}, fmt.Errorf("no pid recorded for %s/%s", key, role)
	}
	pid, err := strconv.Atoi(lines[len(lines)-1])
	if err != nil {
		return admittedParkWorker{}, err
	}
	proc := "/proc/" + strconv.Itoa(pid)
	cmdline, err := os.ReadFile(proc + "/cmdline")
	if err != nil || !strings.Contains(string(cmdline), "TestIdleRigRoleProcess") {
		return admittedParkWorker{}, fmt.Errorf("pid %d of %s/%s runs %q (%v), not the role process", pid, key, role, cmdline, err)
	}
	environ, err := os.ReadFile(proc + "/environ")
	vars := strings.Split(string(environ), "\x00")
	if err != nil || !slices.Contains(vars, "LEGION_ISSUE="+key) || !slices.Contains(vars, "LEGION_ROLE="+role) {
		return admittedParkWorker{}, fmt.Errorf("pid %d carries no LEGION_ISSUE=%s and LEGION_ROLE=%s (%v)", pid, key, role, err)
	}
	state, started, err := admittedParkStat(pid)
	if err != nil || state == "Z" || state == "X" {
		return admittedParkWorker{}, fmt.Errorf("pid %d of %s/%s stands %q (%v)", pid, key, role, state, err)
	}
	return admittedParkWorker{issue: key, role: role, pid: pid, started: started}, nil
}

func admittedParkStat(pid int) (state, started string, err error) {
	raw, err := os.ReadFile("/proc/" + strconv.Itoa(pid) + "/stat")
	if err != nil {
		return "", "", err
	}
	at := strings.LastIndexByte(string(raw), ')')
	if at < 0 {
		return "", "", fmt.Errorf("unreadable stat of pid %d: %q", pid, raw)
	}
	fields := strings.Fields(string(raw)[at+1:])
	if len(fields) < 20 {
		return "", "", fmt.Errorf("unreadable stat of pid %d: %q", pid, raw)
	}
	return fields[0], fields[19], nil
}

func (w admittedParkWorker) runs() (bool, string) {
	state, started, err := admittedParkStat(w.pid)
	switch {
	case errors.Is(err, os.ErrNotExist):
		return false, "gone"
	case err != nil:
		return true, err.Error()
	case started != w.started:
		return false, "gone, its pid reused"
	case state == "Z" || state == "X":
		return false, "exited, state " + state
	}
	return true, "running, state " + state
}

func (p *admittedParkRig) starts(key string) int {
	count := 0
	for _, role := range p.roles(key) {
		raw, _ := os.ReadFile(filepath.Join(p.pids, key+"."+role))
		count += len(strings.Fields(string(raw)))
	}
	return count
}

func (p *admittedParkRig) prompts(key string) int {
	count := 0
	for _, role := range p.roles(key) {
		count += len(p.rigOf(key).agents.prompts(key, role))
	}
	return count
}

func (p *admittedParkRig) stopsSeen(t *testing.T, key string) map[string]record.StopSeen {
	t.Helper()
	rows, err := p.rigOf(key).pool.Query(t.Context(), "select by_key, by_seq, seen_at from issue_stops_seen where issue = $1", key)
	if err != nil {
		t.Fatalf("read the stop receipts of %s: %v", key, err)
	}
	defer rows.Close()
	seen := map[string]record.StopSeen{}
	for rows.Next() {
		var by string
		var one record.StopSeen
		if err := rows.Scan(&by, &one.BySeq, &one.At); err != nil {
			t.Fatalf("read a stop receipt of %s: %v", key, err)
		}
		seen[by] = one
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("read the stop receipts of %s: %v", key, err)
	}
	return seen
}

func (p *admittedParkRig) row(t *testing.T, key string) admittedParkRow {
	t.Helper()
	var row admittedParkRow
	if err := p.rigOf(key).pool.QueryRow(t.Context(), "select stopped_by, stop_actor, stop_seq from issues where key = $1", key).
		Scan(&row.stoppedBy, &row.stopActor, &row.stopSeq); err != nil {
		t.Fatalf("read the stop mark of %s: %v", key, err)
	}
	return row
}

func (p *admittedParkRig) architectClaim(key string) api.OperatorClaim {
	for _, c := range p.rigOf(key).api.claims() {
		if c.Issue == key && c.Role == claim.RoleArchitect && idleRigWorking(c) {
			return c
		}
	}
	return api.OperatorClaim{}
}

func (p *admittedParkRig) ownNotice(t *testing.T, key string, notice admittedParkEnvelope) bool {
	t.Helper()
	return notice.IssueKey == key && slices.ContainsFunc(p.events(t, key), func(event admittedParkEvent) bool {
		return event.Type == "issue.stopped" && event.Seq == notice.Seq
	})
}

func (p *admittedParkRig) taskClaimOf(key string, role claim.Role) api.OperatorClaim {
	for _, c := range p.rigOf(key).api.claims() {
		if c.Issue == key && c.Role == role && strings.Contains(string(c.Token), "-task-") {
			return c
		}
	}
	return api.OperatorClaim{}
}

func (p *admittedParkRig) tasksRun(t *testing.T) {
	t.Helper()
	for _, tree := range p.trees {
		var root, team api.OperatorClaim
		if !testwait.Holds(testwait.Bounded(t, 3*admittedParkExit, testwait.Margin()), admittedParkPoll, func() bool {
			p.outsideRuns(t)
			root, team = p.taskClaimOf(tree.root, claim.RoleImplementer), p.taskClaimOf(tree.outside, admittedParkTeamTaskRole)
			return idleRigWorking(root) && root.Locator != nil && team.UpdateRound != ""
		}) {
			t.Fatalf("%s's task claim %s is %s at generation %d (last start failure %q, round %q) and runs no process after its pod's update round, or the outside team %s's own task claim %s waits for no round of its pod",
				tree.root, root.Token, root.State, root.Generation, root.LastStartFailure, root.UpdateRound, tree.outside, team.Token)
		}
		round := team.UpdateRound
		var opened *time.Time
		if err := p.rigOf(tree.outside).pool.QueryRow(t.Context(), "select min(update_opened_at) from claims where issue = $1 and update_round = $2",
			tree.outside, round).Scan(&opened); err != nil || opened == nil {
			t.Fatalf("read when round %s of the outside team %s's pod opened: %v (opened %v)", round, tree.outside, err, opened)
		}
		bound := opened.Add(admittedParkRoundGrace)
		past := max(time.Until(bound), 0) + 2*admittedParkSweep
		if testwait.Holds(past, admittedParkPoll, func() bool {
			team = p.taskClaimOf(tree.outside, admittedParkTeamTaskRole)
			return team.UpdateRound != round || !claimHeldIn(team, supervise.StateQueued, nil) || team.Locator != nil ||
				slices.ContainsFunc(p.holds[tree.name], func(hold admittedParkHold) bool { runs, _ := hold.worker.runs(); return !runs })
		}) {
			t.Fatalf("within %s of round %s of the outside team %s's pod, which opened at %s and passed its %s bound at %s, so until two sweeps past that bound, the team's own task claim %s became %s with round %q and process %+v, or one of the team's %d original task processes ended: the round did not wait for them",
				past, round, tree.outside, opened.Format(time.RFC3339Nano), admittedParkRoundGrace, bound.Format(time.RFC3339Nano), team.Token, team.State, team.UpdateRound, team.Locator, len(p.holds[tree.name]))
		}
		if !claimHeldIn(team, supervise.StateQueued, nil) || team.Locator != nil || team.Budgets.LaunchFailures != 0 || team.LastStartFailure != "" {
			t.Fatalf("the outside team %s's own task claim %s is %s at generation %d with %d launch failures, last start failure %q and process %+v; want it queued, uncharged, while round %s of its pod waits for the outside task processes",
				tree.outside, team.Token, team.State, team.Generation, team.Budgets.LaunchFailures, team.LastStartFailure, team.Locator, team.UpdateRound)
		}
		for _, hold := range p.holds[tree.name] {
			if runs, how := hold.worker.runs(); !runs {
				t.Fatalf("the outside team %s's process %d for %s's task %s ended (%s) while round %s of its pod waited", tree.outside, hold.worker.pid, hold.source, hold.task, how, team.UpdateRound)
			}
		}
		t.Logf("%s's task claim %s runs a process in a pod built with its role; the outside team %s's own task claim %s waits, queued at generation %d with no launch failure, for round %s of its pod, which holds its %d original task processes",
			tree.root, root.Token, tree.outside, team.Token, team.Generation, team.UpdateRound, len(p.holds[tree.name]))
	}
}

const admittedParkTeamTaskRole = claim.RoleImplementer

func (p *admittedParkRig) teamTask(t *testing.T, tree admittedParkTree) {
	t.Helper()
	architect, plan := p.currentArchitect(t, tree.outside), p.teams[tree.name].plan
	p.registerPlanAt(t, p.idleWakeRig, tree.outside, architect, p.currentGrant(t, tree.outside, tree.outside), plan)
	t.Logf("the outside team %s's architect session %s registered plan %s, which adds the team's own %s task after its pod was built and while its %d original task processes run there",
		tree.outside, architect.Session, plan, admittedParkTeamTaskRole, len(p.holds[tree.name]))
}
