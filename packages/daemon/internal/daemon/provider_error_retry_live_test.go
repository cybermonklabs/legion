//go:build e2e

// This live proof follows what provider errors do to worker tasks and how the operator retries
// the affected claims. scripts/e2e/provider-error-retry.sh builds this driver with `-tags e2e`,
// starts nats-server and accepts a loopback PostgreSQL from the caller.
//
// The daemon is the whole daemon: run, the function `legion start` calls, through this package's
// own whole-daemon harness (startDaemonLogging) over the live-proof fixture (live_proof_test.go),
// so the proof exercises the real configuration, the real store and its migrations, the real HTTP
// API, the real claim supervision and its worker stream, and the real workflow. Each worker is a
// real `omp --mode rpc` under the real `legion worker-shim`, started as a child process group by
// localruntime_live_test.go, with this checkout's `@sjawhar/pi-envoy` and `@sjawhar/pi-legion`
// installed into an Oh My Pi profile of the run's own. The agents register
// and report ready over the daemon's own routes, as they do in production, and take each task the
// daemon publishes to their role as an Envoy card from the real listener every pane registers with
// (paneEnvoy, live_agent_proof_test.go), whose take Oh My Pi writes on the worker stream.
//
// What stands in is the model endpoint, and, as for every whole-daemon driver, the listener the
// daemon's own notices go to (noticeListener). Three HTTP stand-ins of the test's own answer the
// panes' provider requests, over the live-proof base this proof shares with the compaction proof —
// the stand-in, the answers it writes, the overlay writers, liveAgentProof's own reads and the
// recording log (live_agent_proof_test.go):
//
//   - overloaded: every request 529, with `retry-after: 3600`. The header is over the Oh My Pi
//     client's `maxRetryDelayMs` cap (60 s), which declines the retry and surfaces the original
//     status untouched (@oh-my-pi/pi-ai src/providers/anthropic-client.ts), so one send is one
//     request. Without it, the pane retries the same request eleven times over about fifty
//     seconds whatever `retry.enabled` and `retry.maxRetries` say, which would hide the ladder's
//     own gaps inside the host's.
//   - filtered: an OpenAI chat completion that streams text and then ends `finish_reason:
//     content_filter`, which Oh My Pi reports as the turn error `Provider finish_reason:
//     content_filter` with no HTTP status at all. The role's chain names one model, so no
//     fallback is left, and an error that carries no status is one the daemon publishes the task
//     again for.
//   - malformed: once armed, requests return 400 with an `invalid_request_error` body. The
//     tester's claim fails without holding the issue. The proof sets launch_failure_limit to 1,
//     so the first loss of the entered testing step stops automatic restarts for that entry.
//
// Each pane's Oh My Pi overlay sets `retry.enabled: false` (PI_CONFIG_FILES, the key an operator's
// `runtime.tmux.pi_config_files` carries), so the host walks no fallback chain of its own and
// every failed turn reaches the daemon.
//
// How long it takes. The ladder's first ladderWaitedOut rungs are waited out where they are real:
// 30 s, 60 s and 120 s of wall clock, measured between the daemon's sends. Every rung above them
// is driven on the daemon's own clock (ladderDriven, ladderClock), because waiting the fourth and
// fifth out would add twelve minutes and measure the same ladder twice.
//
// What the daemon already holds when it boots. Each issue is seeded holding its tree's admission
// slot, in a worker phase, with that worker's claim mid-launch and the task that phase's start
// carried pending on the claim — because a start is one row and carries its task (workflow's
// StartOrOwe), so a slotted worker holding no task at all is not a state a start leaves. It is
// the state admission repairs: resumeSlottedWorkers (internal/admit/admit.go) gives any such
// claim its phase's resume task on the first pass after boot, and a seed with no pending
// delivery meets that repair before this driver delivers anything of its own, which answers
// every deliver 409 "a delivery is already pending". A pending delivery of the issue's own
// generation and phase is what the repair passes over (workflow.StartFor, the delivery's
// StillWorked), so the seed holds one.
//
// The ladder's claim is seeded with the task step 1 measures, and step 1 reads the daemon's own
// first send of it rather than making one. That also keeps the repair off the planner for the
// whole run: a provider error takes the task back unconfirmed (supervise's takeBackPending), so
// it is still worked at every rung and while step 5 leaves the claim stopped. The other two
// claims are seeded with a warm-up task their stand-in answers, so each is idle and live before
// the proof delivers the task that will fail. For the tester, the seed also records the step's
// entry so the workflow can count its loss and send that entry's stored task on retry.
package daemon

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/fixtureenv"
	"github.com/sjawhar/legion/daemon/internal/modelfake"
	"github.com/sjawhar/legion/daemon/internal/notify"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/record/recordtest"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/treelifecycle"
)

// The three model stand-ins, by the provider name each is given in the run's models.yml.
const (
	overloadedProvider = "overloaded"
	filteredProvider   = "filtered"
	malformedProvider  = "malformed"
)

const (
	testerEntry          = 1
	testerPlace          = 3
	providerRestartLimit = 1
)

const taskCardTakenMessage = "supervise: the agent took the task from its Envoy card"

// ladderSends is how many times the daemon sends the ladder's task: the first send and five
// re-sends, so the sixth turn's error is the one that reaches providerErrorRunTold and tells the
// issue's architect and the project's controller.
const ladderSends = 6

// ladderWaitedOut is how many of the ladder's rungs the proof waits out where they are real: its
// first three. Every rung above them is driven (ladderDriven).
const ladderWaitedOut = 3

// ladderDrivenSpan is what a driven rung is armed for instead: short enough that the two rungs
// cost seconds rather than twelve minutes, long enough that the send is the timer's and not a
// race with the turn that armed it.
const ladderDrivenSpan = 2 * time.Second

// ladderDriven says whether wait is a rung of the ladder the proof drives on the daemon's clock
// rather than waits out, and the span it is armed for instead. The rungs are read off ladderDelays
// (live_agent_proof_test.go), so a ladder that grows a step or changes one is still shortened
// above ladderWaitedOut rather than leaving a literal duration behind that matches nothing.
func ladderDriven(wait time.Duration) (time.Duration, bool) {
	if slices.Contains(ladderDelays[ladderWaitedOut:], wait) {
		return ladderDrivenSpan, true
	}
	return 0, false
}

// ladderTolerance is how much longer than its armed wait a send-to-send gap may be: the turn whose
// error armed the wait runs inside the gap, and so does the agent's own start of the next one.
const ladderTolerance = 45 * time.Second

const filterRouteCooldown = 5 * time.Minute
const cardTakeBound = time.Minute

// providerErrorLive is one run of the proof: the booted daemon, the local runtime that started
// each pane, the daemon's own log as this driver reads it back, and the three issues it drives.
type providerErrorLive struct {
	liveAgentProof
	clock *ladderClock
	// ladder, refused and failing are the three issues, each in the phase its one worker works.
	ladder, refused, failing string
	// stands is each stand-in by its provider name.
	stands map[string]*providerStandin
	// seeded is the three issues as the seed wrote them, built once in newProviderErrorLive so
	// the task each claim holds pending at boot and the marker that task asks for are the same
	// in the seed and in the step that reads them back (seededIssue).
	seeded []seededIssue
	// ladderTask is the task the planner holds pending from the moment the daemon boots, which
	// step 1 measures the ladder's sends of, the ladder keeps on the claim, and the operator's
	// retry in step 5 sends to the fresh session.
	ladderTask string
}

// TestAProviderErrorKeepsTheTaskAndTheOperatorRetriesWhatItLeavesLive drives the five steps in the
// order each one's state follows from the last: the ladder a 529 walks, the controller's notice at
// the sixth turn, a content filter's refusal that carries no status, an error that cannot clear,
// and the operator's commands over the claims the first and the fourth leave.
//
//nolint:paralleltest // it gives the process back the operator's own environment, as t.Setenv does (fixtureenv.Live).
func TestAProviderErrorKeepsTheTaskAndTheOperatorRetriesWhatItLeavesLive(t *testing.T) {
	fixtureenv.Live(t)
	r := newProviderErrorLive(t)
	r.step("step1-a-529-keeps-the-task-and-walks-the-30-60-120-ladder", r.ladderWalks)
	r.step("step2-the-sixth-turn-in-a-row-tells-the-controller", r.controllerIsTold)
	r.step("step3-a-content-filter-carries-no-status-and-the-task-goes-again", r.refusalGoesAgain)
	r.step("step4-a-400-fails-the-claim-without-holding-the-issue", r.cannotClearFails)
	r.step("step5-the-operator-stops-retries-and-reads-the-claims", r.operatorDrivesTheClaims)
}

// newProviderErrorLive readies everything a pane needs before the daemon boots: the `legion`
// binary and the two plugins built from this checkout, an Oh My Pi profile of the run's own routed
// to the three stand-ins, the three issues seeded with their phase worker mid-launch and that
// worker's task pending on its claim (seed), and the daemon booted over the local runtime.
func newProviderErrorLive(t *testing.T) *providerErrorLive {
	t.Helper()
	omp := os.Getenv(liveOmpPathEnv)
	if omp == "" {
		t.Skipf("%s is unset, so there is no Oh My Pi for a pane to run; scripts/e2e/provider-error-retry.sh requires it", liveOmpPathEnv)
	}
	proof := newLiveProof(t, "scripts/e2e/provider-error-retry.sh")
	proof.cfg.LaunchFailureLimit = providerRestartLimit
	r := &providerErrorLive{
		liveAgentProof: liveAgentProof{liveProof: proof, omp: omp},
		clock:          &ladderClock{},
		ladder:         proof.cfg.Project + "-1", refused: proof.cfg.Project + "-2", failing: proof.cfg.Project + "-3",
		stands: map[string]*providerStandin{},
	}
	r.seeded = []seededIssue{
		{key: r.ladder, title: "the issue whose provider is overloaded", phase: phase.Planning,
			role: claim.RolePlanner, provider: overloadedProvider, marker: "LADDER-" + randomSuffix(t)},
		{key: r.refused, title: "the issue whose turn a content filter refuses", phase: phase.Implementing,
			role: claim.RoleImplementer, provider: filteredProvider, marker: "WARM-IMPLEMENTER-" + randomSuffix(t)},
		{key: r.failing, title: "the issue whose provider request is malformed", phase: phase.Testing,
			role: claim.RoleTester, provider: malformedProvider, marker: "WARM-TESTER-" + randomSuffix(t)},
	}
	for i, seeded := range r.seeded {
		r.seeded[i].task = "Say the word " + seeded.marker + " and nothing else."
	}
	r.ladderTask = r.seededFor(r.ladder).task
	version, err := exec.Command(omp, "--version").Output()
	if err != nil {
		t.Fatalf("read the Oh My Pi version of %s: %v", omp, err)
	}
	r.note("Oh My Pi %s at %s (the pod's build, which is the fleet's pin and not this branch's fetch)",
		strings.TrimSpace(string(version)), omp)

	root := proofCheckoutRoot(t)
	work := t.TempDir()
	r.legion = buildProofLegion(t, root, work)
	home := filepath.Join(work, "omp-home")
	profile := "legion-provider-error-" + strings.ToLower(r.cfg.Project)
	installProofPlugins(t, root, work, home, profile, omp)
	for _, name := range []string{overloadedProvider, filteredProvider, malformedProvider} {
		r.stands[name] = newProviderStandin(t, name)
	}
	r.writeOmpProfile(home, profile)
	overlays := r.writeOverlays(work)

	r.rt = newLocalRuntime(t, r.cfg.StateDir, r.legion, omp, home, profile)
	r.rt.daemonURL = r.cfg.DaemonURL
	r.usePaneEnvoy()
	r.rt.overlays = func(token claim.Token) []string { return overlays[token] }

	r.seed()
	r.daemon = newRecordingLog(r.log())
	r.d = startDaemonLogging(t, r.cfg, r.overrides(), slog.New(r.daemon))
	r.registerController()
	return r
}

// registerController registers a controller session for the project. The daemon tells a
// controller nothing while none is registered (admit's wakeController), and the controller's copy
// of the notice a run of provider errors earns is the one thing step 2 reads, so a session is
// registered here as `legion controller start` registers the operator's own
// (ControllerLaunchOperator). No controller process runs: the proof reads what the daemon published
// to the listener for it, never what an agent did with it.
func (r *providerErrorLive) registerController() {
	t := r.t
	t.Helper()
	status, body := r.d.request(http.MethodPost, "/legion/v1/controller/secret",
		api.ControllerSecretRequest{PluginContract: api.DaemonAPIVersion()}, true)
	if status != http.StatusOK {
		t.Fatalf("the controller's boot secret = %d %s, want 200", status, body)
	}
	var capability api.ControllerSecretResponse
	if err := json.Unmarshal(body, &capability); err != nil {
		t.Fatalf("decode the controller's boot secret %s: %v", body, err)
	}
	session := "ses_controller_" + randomSuffix(t)
	if status, body := r.d.request(http.MethodPost, "/legion/v1/claims/register", claim.RegisterRequest{
		BootToken: capability.Secret, SessionID: session, OmpSessionFile: "/sessions/" + session + ".jsonl",
		AgentID: session, PluginContract: api.DaemonAPIVersion(),
	}, false); status != http.StatusOK {
		t.Fatalf("register the controller = %d %s, want 200", status, body)
	}
	// The listener names the registered session the controller role's live holder, as it does once
	// the controller claims the role, so a notice for it is published there (the outbox's
	// controllerNotice).
	r.notices.holds(string(claim.ControllerToken(r.project)), session)
	r.note("the project's controller is registered as %s and holds its role, so a notice for it is published rather than kept waiting", session)
}

// overrides is the daemon this proof boots: the local runtime's own wiring (daemonOverrides), the
// ladder's clock, and the workflow's App tokens stood in for.
func (r *providerErrorLive) overrides() overrides {
	o := r.rt.daemonOverrides(r.rt)
	o.clock, o.workflowTokens = r.clock, &workflowTokenRecorder{}
	return o
}

// seed records the three issues as the daemon would hold them at the moment each one's worker
// began: a root handed to Legion, in the phase its worker works, holding its tree's admission slot
// with its lifecycle open, that worker's claim mid-launch, which this boot relaunches, and the
// task that phase's start left pending on the claim. The claim is how the proof reaches three
// live panes without an operator's spawn, and the pending task is what keeps admission's repair
// of a slot whose worker has no task off them: resumeSlottedWorkers (internal/admit/admit.go)
// would otherwise give each claim its phase's resume task on the first pass after boot, and
// every deliver this driver makes would be refused "a delivery is already pending". A delivery
// of the issue's own generation and phase, unconfirmed, is one the repair passes over
// (workflow.StartFor, the delivery's StillWorked), which is also what a real start leaves
// behind: the relaunch and the task are written together (workflow's StartOrOwe).
func (r *providerErrorLive) seed() {
	t := r.t
	t.Helper()
	ctx := context.Background()
	for _, seeded := range r.issues() {
		r.board.show(seeded.key, "in_progress")
	}
	if err := store.Transact(ctx, r.st.Pool(), func(ctx context.Context, tx pgx.Tx) error {
		for _, seeded := range r.issues() {
			if _, err := seedIssueAt(ctx, tx, r.records, record.Issue{
				Key: seeded.key, Repo: liveRepo, DefaultBranch: "main", GitHubRepo: liveRepo, Tree: seeded.key,
				Project: r.cfg.Project, Title: seeded.title, Phase: seeded.phase, Generation: 1, Status: "in_progress",
				DispatchStatus: "in_progress", Rank: "U", LastDispatchSeq: 1, HandedOver: true,
			}, seeded.phase); err != nil {
				return err
			}
			if seeded.key == r.failing {
				// A synthetic run from SeedAt has no entry. Worker loss counts only an entered
				// run, and the operator's retry sends that run's stored task.
				if _, err := recordtest.SeedEntry(ctx, tx, r.records, seeded.key, seeded.role, record.RunEntry{
					Entry: testerEntry, Task: seeded.task, Given: seeded.task, From: phase.Implementing,
				}, time.Time{}); err != nil {
					return err
				}
			}
		}
		return r.admit(ctx, tx, r.ladder, r.refused, r.failing)
	}); err != nil {
		t.Fatalf("seed the issues: %v", err)
	}
	for _, seeded := range r.issues() {
		if _, err := r.st.OpenTreeLifecycle(ctx, r.project, seeded.key, treelifecycle.AuthorityWorkflow); err != nil {
			t.Fatalf("open the lifecycle of %s: %v", seeded.key, err)
		}
		token := r.token(seeded.key, seeded.role)
		var entry int64
		if seeded.key == r.failing {
			entry = testerEntry
		}
		if _, err := r.st.AdmitClaim(ctx, supervise.Claim{
			Token: token, Project: r.project, Tree: seeded.key, Issue: seeded.key, Role: seeded.role,
			Generation: 1, State: supervise.StateLaunching,
			BootTokenHash: supervise.HashBootToken("interrupted-" + randomSuffix(t)), ServingGeneration: 1, GivenEntry: entry,
		}); err != nil {
			t.Fatalf("record the unfinished launch of %s: %v", token, err)
		}
		// Unconfirmed and unread: the launch this seed interrupts never put the task in front of
		// an agent, so the relaunched pane is sent it once it reports ready.
		if err := r.st.PutDelivery(ctx, token, supervise.Delivery{
			ID: "seeded-start-" + randomSuffix(t), Task: seeded.task, Generation: 1,
			Phase: seeded.phase, Entry: entry, QueuedAt: time.Now(),
		}); err != nil {
			t.Fatalf("record the task %s's start left pending: %v", token, err)
		}
		writePrompt(t, r.cfg, token)
	}
	r.note("seeded %s (%s, %s), %s (%s, %s) and %s (%s, %s), each with its worker mid-launch holding the task "+
		"its phase's start left pending, which is the state admission's repair of a slotted worker passes over",
		r.ladder, phase.Planning, overloadedProvider, r.refused, phase.Implementing, filteredProvider,
		r.failing, phase.Testing, malformedProvider)
}

// seededIssue is one of the proof's three issues: its key, the phase it stands in, the role that
// works that phase, the stand-in that role's pane talks to, the task the seed leaves pending on
// that role's claim, and the word that task asks for, which tells this claim's turns from every
// other request its stand-in answers.
type seededIssue struct {
	key      string
	title    string
	phase    phase.Phase
	role     claim.Role
	provider string
	task     string
	marker   string
}

// issues is the three issues as newProviderErrorLive built them.
func (r *providerErrorLive) issues() []seededIssue { return r.seeded }

// seededFor is the seeded issue of key, and fails the run when the key is none of the three.
func (r *providerErrorLive) seededFor(key string) seededIssue {
	r.t.Helper()
	for _, seeded := range r.issues() {
		if seeded.key == key {
			return seeded
		}
	}
	r.t.Fatalf("this proof seeds no issue %s", key)
	return seededIssue{}
}

// token is the claim token of role on key, as the daemon spells it.
func (r *providerErrorLive) token(key string, role claim.Role) claim.Token {
	r.t.Helper()
	token, err := claim.NewToken(r.project, key, role)
	if err != nil {
		r.t.Fatal(err)
	}
	return token
}

// ---- the steps ---------------------------------------------------------------------------------

// ladderWalks shows that after an HTTP 529 the planner keeps its task and the daemon republishes
// it to the same session after 30 s, 60 s and 120 s without failing the claim.
//
// The task is the one the planner's claim has held pending since the daemon booted, which is
// what its phase's start left there (seed), so the first send is the daemon's own and this step
// waits for it rather than delivering a task of its own. It is read off the delivery's read
// mark, the instant the listener stored the first publish of it for the planner's session
// (supervise's taskPublished), which a provider error keeps (supervise's takeBackPending) — so
// every gap below is measured from the send that began the ladder and not from a later rung. Each
// later send is the instant the daemon wrote its record that the wait is over, never the instant
// this step's poll read that record: the poll reads each record up to its interval late, so the
// difference of two reads can fall under the wait the daemon kept, or hide a send that came early.
//
// Each turn's 529 is read twice: the worker stream's answer stopped on the provider's error in the
// turn that took the task, which keeps the task (providerErroredMessage), and the plugin's report
// of the turn names the status (providerErrorReportMessage). Each send of the ladder is a publish
// the listener stored new for the planner's session (publishedUnderNewKeys): the turn before it
// took the card of the one before, so the task goes under a key of its own each time.
func (r *providerErrorLive) ladderWalks() {
	t := r.t
	token := r.token(r.ladder, claim.RolePlanner)
	r.awaitReady(token)
	marker, task := r.seededFor(r.ladder).marker, r.ladderTask
	sent := []time.Time{r.awaitFirstSend(token, task)}
	r.note("the daemon held the task %q for %s from the moment it booted and sent it at %s",
		task, token, sent[0].Format(time.RFC3339))

	for attempt := 1; attempt < ladderSends; attempt++ {
		delay := ladderDelays[attempt-1]
		within := delay + ladderTolerance
		if driven, ok := ladderDriven(delay); ok {
			within = driven + ladderTolerance
		}
		resent := r.awaitLog("the ladder's send "+strconv.Itoa(attempt+1), within+time.Minute, func(record loggedRecord) bool {
			return record.Message == "supervise: the wait after a provider error is over; the task goes again" &&
				record.at.After(sent[attempt-1])
		})
		armed := r.lastLog(func(record loggedRecord) bool {
			return record.Message == "supervise: this provider error can clear; the task goes to the same session again after a wait" &&
				record.Attrs["attempt"] == float64(attempt)
		})
		if armed == nil {
			t.Fatalf("the daemon armed no wait for send %d of the ladder", attempt+1)
		}
		if wait, want := armed.Attrs["wait"], delay.String(); wait != want {
			t.Fatalf("the ladder armed %v before send %d, want %s", wait, attempt+1, want)
		}
		gap := resent.at.Sub(sent[attempt-1])
		sent = append(sent, resent.at)
		if driven, ok := ladderDriven(delay); ok {
			r.note("send %d came %s after send %d; its %s wait was driven on the daemon's clock to %s",
				attempt+1, gap.Round(time.Second), attempt, delay, driven)
			continue
		}
		if gap < delay || gap > delay+ladderTolerance {
			t.Fatalf("send %d of the ladder came %s after send %d, want between %s and %s",
				attempt+1, gap.Round(time.Millisecond), attempt, delay, delay+ladderTolerance)
		}
		r.note("send %d came %s after send %d, and the daemon had armed %s (cause %q)",
			attempt+1, gap.Round(time.Second), attempt, delay, armed.Attrs["cause"])
	}

	reports := r.logs(func(record loggedRecord) bool {
		return record.Message == providerErrorReportMessage && record.Attrs["claim"] == string(token) &&
			record.Attrs["httpStatus"] == float64(529)
	})
	kept := r.logs(func(record loggedRecord) bool {
		return record.Message == providerErroredMessage && record.Attrs["claim"] == string(token)
	})
	if len(reports) < ladderSends-1 || len(kept) < ladderSends-1 {
		t.Fatalf("the daemon read %d turn reports ending in a 529 and kept the task after %d turns that took it, want at least %d of each",
			len(reports), len(kept), ladderSends-1)
	}
	r.note("the pane reported each turn ending in a 529 (%d reports), and the daemon kept the task after each turn whose answer the worker stream showed stopped on the error (%d)",
		len(reports), len(kept))

	held := r.claim(token)
	if held.Pending == nil || held.Pending.Task != task {
		t.Fatalf("%s holds pending %+v, want the task it was given", token, held.Pending)
	}
	if held.State == string(supervise.StateFailed) {
		t.Fatalf("%s failed while the ladder ran: %+v", token, held)
	}
	if issue := r.issue(r.ladder); issue.Phase == phase.Held {
		t.Fatalf("%s was held while the ladder ran: %+v", r.ladder, issue)
	}
	r.note("%s is %s, still holding its task (%d re-sends counted on the delivery), and %s is %s",
		token, held.State, ladderSends-1, r.ladder, r.issue(r.ladder).Phase)
	for _, card := range r.publishedUnderNewKeys(token, held, ladderSends) {
		r.awaitCardTake(card, cardTakeBound)
	}
	// The send's record precedes the HTTP request: wait for the stand-in itself, not for
	// the poll of that record to happen late enough for the request to arrive.
	r.await("the overloaded stand-in to receive every send carrying the task", paneReady, func() bool {
		return r.stands[overloadedProvider].requestsHolding(marker) >= ladderSends
	})
	r.note("the overloaded stand-in answered 529 to %d requests, %d of them carrying the task itself",
		r.stands[overloadedProvider].count(), r.stands[overloadedProvider].requestsHolding(marker))
}

// controllerIsTold reads the controller's copy of the notice a run of provider errors earns, one
// of two, since the issue's architect and the project's controller are each told: at the sixth
// turn in a row the controller is told, once, and nothing is held.
func (r *providerErrorLive) controllerIsTold() {
	t := r.t
	topic := notify.RoleTopicPrefix + string(claim.ControllerToken(r.project))
	var told []listenerPublish
	r.await("the controller's notice of a run of provider errors", 3*time.Minute, func() bool {
		told = nil
		for _, published := range r.notices.acceptedOn(topic) {
			var payload struct {
				Kind   string `json:"kind"`
				Reason string `json:"reason"`
			}
			if err := json.Unmarshal([]byte(published.Payload), &payload); err != nil {
				t.Fatalf("decode the controller notice %q: %v", published.Payload, err)
			}
			if payload.Kind == string(record.ProviderErrorsNotice) {
				published.Payload = payload.Reason
				told = append(told, published)
			}
		}
		return len(told) == 1
	})
	r.note("the controller was told once on %s: %q", topic, told[0].Payload)
	if !strings.Contains(told[0].Payload, strconv.Itoa(ladderSends)+" turns in a row") {
		t.Fatalf("the controller's notice does not name the run of %d turns: %q", ladderSends, told[0].Payload)
	}
	if issue := r.issue(r.ladder); issue.Phase == phase.Held {
		t.Fatalf("%s was held by the run of provider errors: %+v", r.ladder, issue)
	}
	r.note("%s is still %s: the notice holds nothing, and no attempt limit holds the issue",
		r.ladder, r.issue(r.ladder).Phase)
}

// refusalGoesAgain shows that a turn ended by a content filter carries no HTTP status, so the
// daemon republishes the task to the same session after 30 s under a new key without an issue hold.
//
// The claim answers the warm-up task its seed left pending first, so it is idle and holds
// nothing when this step gives it the task whose turns the filter refuses, and the stand-in is
// armed only once that is true: the refusals this step reads are this task's and no other's.
func (r *providerErrorLive) refusalGoesAgain() {
	t := r.t
	token := r.token(r.refused, claim.RoleImplementer)
	r.awaitReady(token)
	r.awaitWarmedUp(r.refused)
	r.stands[filteredProvider].arm()
	marker := "FILTERED-" + randomSuffix(t)
	task := "Say the word " + marker + " and nothing else."
	// The log is marked before the task is given: the daemon errors and decides inside a few
	// milliseconds of each other, so a mark taken after the first record would miss the decision
	// that belongs to it and read the ladder's next step instead.
	from := r.daemon.count()
	status, body := r.d.request(http.MethodPost, "/legion/v1/operator/claims/"+string(token)+"/deliver",
		api.DeliverRequest{Task: task}, true)
	if status != http.StatusOK {
		t.Fatalf("deliver the refused task = %d %s, want 200", status, body)
	}
	errored := r.awaitLogFrom("the turn a content filter ended, which took the task", from, 4*time.Minute, func(record loggedRecord) bool {
		return record.Message == providerErroredMessage &&
			record.Attrs["claim"] == string(token)
	})
	delivery, _ := errored.Attrs["delivery"].(string)
	if delivery == "" {
		t.Fatal("the content filter's error log did not name the delivery it kept")
	}
	// A refusal carries no HTTP status at all, and an error with no status is one the daemon
	// publishes the task again for. The status is the turn report's.
	reported := r.awaitLogFrom("the content filter's turn report", from, time.Minute, func(record loggedRecord) bool {
		return record.Message == providerErrorReportMessage && record.Attrs["claim"] == string(token)
	})
	if reported.Attrs["httpStatus"] != float64(0) {
		t.Fatalf("the refused turn was reported with httpStatus %v, want none", reported.Attrs["httpStatus"])
	}
	armed := r.awaitLogFrom("the refusal's wait", from, time.Minute, func(record loggedRecord) bool {
		return record.Message == "supervise: this provider error can clear; the task goes to the same session again after a wait" &&
			record.Attrs["claim"] == string(token) && record.Attrs["delivery"] == delivery
	})
	if armed.Attrs["wait"] != ladderDelays[0].String() {
		t.Fatalf("the refusal armed %v, want %s", armed.Attrs["wait"], ladderDelays[0])
	}
	// The cause names the status or nothing: the daemon builds it from structured fields alone,
	// never from a provider's text, and this turn carries no status.
	cause, _ := armed.Attrs["cause"].(string)
	if cause != "a provider error" {
		t.Fatalf("the refusal's cause is %q, want the words an error with no status gives", cause)
	}
	r.note("the content filter ended the turn with no HTTP status and the daemon armed %v: %q",
		armed.Attrs["wait"], cause)
	filtered := r.stands[filteredProvider]
	firstRequests := filtered.requestsHolding(marker)
	if firstRequests == 0 {
		t.Fatalf("the filter saw no request carrying delivery %s", delivery)
	}
	// The error log names the taken delivery before its retry timer is armed. A turn can start
	// before the pane writes the Envoy card, so the start log need not name the delivery.
	again := r.awaitLogFrom("the refused task sent again", from, ladderDelays[0]+ladderTolerance+time.Minute, func(record loggedRecord) bool {
		return record.Message == "supervise: the wait after a provider error is over; the task goes again" &&
			record.Attrs["claim"] == string(token) && record.Attrs["delivery"] == delivery
	})
	gap := again.at.Sub(errored.at)
	if gap < ladderDelays[0] || gap > ladderDelays[0]+ladderTolerance {
		t.Fatalf("delivery %s went again %s after its provider error, want between %s and %s",
			delivery, gap.Round(time.Millisecond), ladderDelays[0], ladderDelays[0]+ladderTolerance)
	}
	held := r.claim(token)
	if held.Pending == nil || held.Pending.ID != delivery || held.Pending.Task != task {
		t.Fatalf("%s holds pending %+v, want delivery %s with the task it was given", token, held.Pending, delivery)
	}
	issue := r.issue(r.refused)
	if issue.Phase != phase.Implementing {
		t.Fatalf("%s is %s, want it still implementing and held for nobody", r.refused, issue.Phase)
	}
	if notices := r.architectNotices(r.refused, "held"); len(notices) != 0 {
		t.Fatalf("%s's architect was told %d held notices, want none", r.refused, len(notices))
	}
	r.note("the task went again %s after its provider error, %s still holds it, %s is %s and its architect got no held notice",
		gap.Round(time.Second), token, r.refused, issue.Phase)
	cards := r.publishedUnderNewKeys(token, held, 2)
	retry := cards[1]
	if gap := retry.At.Sub(errored.at); gap < ladderDelays[0] || gap > ladderDelays[0]+ladderTolerance {
		t.Fatalf("delivery %s was published again %s after its provider error, want between %s and %s",
			delivery, gap.Round(time.Millisecond), ladderDelays[0], ladderDelays[0]+ladderTolerance)
	}
	r.awaitCardTake(cards[0], cardTakeBound)
	r.awaitCardTake(retry, filterRouteCooldown+cardTakeBound)
	r.await("the filtered model to receive the retried task", cardTakeBound, func() bool {
		return filtered.requestsHolding(marker) > firstRequests
	})
	r.note("%s took retry card %s in session %s, and the filtered model received the task again", token, retry.EventID, retry.Holder)
}

// cannotClearFails drives an HTTP 400 on the entered testing step. The claim fails without a
// restart or an issue hold, and the architect gets worker-died and worker-restarts-stopped.
// The issue stays in testing and the task keeps the same entry.
func (r *providerErrorLive) cannotClearFails() {
	t := r.t
	token := r.token(r.failing, claim.RoleTester)
	r.awaitReady(token)
	r.awaitWarmedUp(r.failing)
	r.requireTesterEntry(token)
	session := r.claim(token).Session
	launches := len(r.rt.LaunchesOf(token))
	r.stands[malformedProvider].arm()
	marker := "MALFORMED-" + randomSuffix(t)
	task := "Say the word " + marker + " and nothing else."
	from := r.daemon.count()
	status, body := r.d.request(http.MethodPost, "/legion/v1/operator/claims/"+string(token)+"/deliver",
		api.DeliverRequest{Task: task}, true)
	if status != http.StatusOK {
		t.Fatalf("deliver the malformed task = %d %s, want 200", status, body)
	}
	taken, _ := r.awaitTaskTaken(token, session, task)
	reported := r.awaitLogFrom("the malformed turn's report", from, 4*time.Minute, func(record loggedRecord) bool {
		return record.Message == providerErrorReportMessage && record.Attrs["claim"] == string(token)
	})
	if reported.Attrs["httpStatus"] != float64(400) {
		t.Fatalf("the malformed turn was reported with httpStatus %v, want 400", reported.Attrs["httpStatus"])
	}
	if r.stands[malformedProvider].requestsHolding(marker) == 0 {
		t.Fatalf("the malformed provider saw no model request carrying delivery %s", taken.DeliveryID)
	}
	var failed api.OperatorClaim
	r.await("the claim to fail", 4*time.Minute, func() bool {
		failed = r.claim(token)
		return failed.State == string(supervise.StateFailed)
	})
	if failed.Failure == nil || failed.Failure.Cause != supervise.CauseProviderError || failed.Session != session ||
		failed.Pending == nil || failed.Pending.ID != taken.DeliveryID || failed.Pending.Task != task {
		t.Fatalf("%s in session %q failed with %+v and pending %+v, want the provider failure in %s keeping delivery %s", token,
			failed.Session, failed.Failure, failed.Pending, session, taken.DeliveryID)
	}
	r.note("the turn ended in HTTP 400 and %s is %s, keeping delivery %s", token, failed.State, failed.Pending.ID)

	topic := notify.RoleTopicPrefix + string(r.token(r.failing, claim.RoleArchitect))
	var died, stopped []record.Notice
	r.await("the architect's worker-died and worker-restarts-stopped notices", 2*time.Minute, func() bool {
		died, stopped = nil, nil
		for _, published := range r.notices.acceptedOn(topic) {
			var notice record.Notice
			if err := json.Unmarshal([]byte(published.Payload), &notice); err != nil {
				t.Fatalf("decode the architect's notice %q: %v", published.Payload, err)
			}
			switch notice.Kind {
			case "held":
				t.Fatalf("the tester's failure sent a held notice: %+v", notice)
			case "worker-died":
				died = append(died, notice)
			case "worker-restarts-stopped":
				stopped = append(stopped, notice)
			}
		}
		return len(died) > 0 && len(stopped) > 0
	})
	if len(died) != 1 || died[0].Role != claim.RoleTester || died[0].Phase != phase.Testing ||
		died[0].Failure == nil || died[0].Failure.Cause != string(supervise.CauseProviderError) ||
		died[0].Failure.Detail != failed.Failure.Detail {
		t.Fatalf("the architect got worker-died %+v, want one for the tester in testing with failure %+v", died, failed.Failure)
	}
	wantStop := fmt.Sprintf("task default of %s, the claim %s at run %d of the step at place %d, ended at least %d times",
		r.failing, token, testerEntry, testerPlace, providerRestartLimit)
	if len(stopped) != 1 || stopped[0].Role != claim.RoleTester || stopped[0].Phase != phase.Testing ||
		!strings.Contains(stopped[0].Reason, wantStop) {
		t.Fatalf("the architect got worker-restarts-stopped %+v, want one for testing naming %q", stopped, wantStop)
	}
	if got := len(r.rt.LaunchesOf(token)); got != launches || r.claim(token).State != string(supervise.StateFailed) {
		t.Fatalf("%s did not stay failed without another launch: had %d launches, now %d", token, launches, got)
	}
	r.requireTesterEntry(token)
	r.note("%s stayed in testing with no hold; its architect received worker-died (%s) and worker-restarts-stopped: %s",
		r.failing, died[0].Failure.Cause, stopped[0].Reason)
}

func (r *providerErrorLive) requireTesterEntry(token claim.Token) {
	r.t.Helper()
	issue := r.issue(r.failing)
	if issue.Phase != phase.Testing || issue.Generation != 1 || issue.HeldFrom != "" || issue.HoldReason != "" {
		r.t.Fatalf("%s: phase %s, generation %d, held from %q for %q; want testing at generation 1 without a hold",
			r.failing, issue.Phase, issue.Generation, issue.HeldFrom, issue.HoldReason)
	}
	if len(issue.Tasks) != 1 {
		r.t.Fatalf("%s has %d tasks, want one", r.failing, len(issue.Tasks))
	}
	if task := issue.Tasks[0]; task.ID != "default" || task.State != string(record.TaskRunning) ||
		task.Phase != string(phase.Testing) || task.Position != testerPlace || task.PhaseEntry != testerEntry ||
		task.Claim != token {
		r.t.Fatalf("%s has task %+v, want default running at testing place %d, entry %d, on %s",
			r.failing, task, testerPlace, testerEntry, token)
	}
}

// operatorDrivesTheClaims stops the planner and retries both phase workers through the built
// `legion` binary. The planner takes its owed task; the tester takes the task stored at its
// testing entry, not the operator's errand that failed its previous session.
func (r *providerErrorLive) operatorDrivesTheClaims() {
	t := r.t
	planner := r.token(r.ladder, claim.RolePlanner)
	before := r.claim(planner)
	r.note("`legion claims stop` on %s, which is %s in session %s", planner, before.State, before.Session)
	r.note("%s", r.legionClaims("stop", "--claim", string(planner)))
	r.await(string(planner)+" to retire", 2*time.Minute, func() bool {
		return r.claim(planner).State == string(supervise.StateRetired)
	})
	r.note("`legion claims list` now reads:\n%s", indentOutput(r.legionClaims("list")))

	r.note("%s", r.legionClaims("retry", "--claim", string(planner), "--fresh-session"))
	plannerSession := r.awaitFreshSession(planner, before.Session)
	kept, _ := r.awaitTaskTaken(planner, plannerSession, r.ladderTask)
	held := r.claim(planner)
	if held.Pending == nil || held.Pending.ID != kept.DeliveryID || held.Pending.Task != r.ladderTask {
		t.Fatalf("the planner holds %+v after taking delivery %s, want its kept ladder task %q",
			held.Pending, kept.DeliveryID, r.ladderTask)
	}

	failing := r.token(r.failing, claim.RoleTester)
	stale := r.claim(failing)
	if stale.State != string(supervise.StateFailed) {
		t.Fatalf("%s was %s before the retry, want it still failed at the restart limit", failing, stale.State)
	}
	stand := r.stands[malformedProvider]
	entryTask := r.seededFor(r.failing).task
	sends := stand.requestsHolding(entryTask)
	stand.disarm()
	r.note("`legion claims retry --fresh-session` on %s, which is %s in session %s", failing, stale.State, stale.Session)
	from := r.daemon.count()
	r.note("%s", r.legionClaims("retry", "--claim", string(failing), "--fresh-session"))
	testerSession := r.awaitFreshSession(failing, stale.Session)
	r.awaitLogFrom("the operator's retry to restart the tester's workflow phase", from, time.Minute, func(line loggedRecord) bool {
		return line.Message == "api: a retry restarted a phase" && line.Attrs["claim"] == string(failing) &&
			line.Attrs["phase"] == string(phase.Testing)
	})
	reissued, tookAt := r.awaitTaskTaken(failing, testerSession, entryTask)
	r.await("the tester's model to receive the stored testing task", 2*time.Minute, func() bool {
		return stand.requestsHolding(entryTask) > sends
	})
	end := streamTurnEnded(failing)
	// A run the turn continues into need not repeat the delivery ID from its first run.
	r.awaitLogFrom("the worker stream to end the stored testing task's turn", from, time.Minute, func(line loggedRecord) bool {
		delivery := line.Attrs["delivery"]
		return end(line) && line.at.After(tookAt) && line.Attrs["generation"] == float64(reissued.Generation) &&
			line.Attrs["endRead"] != false && line.Attrs["turnContinues"] != true &&
			(delivery == nil || delivery == reissued.DeliveryID)
	})
	r.await("the tester's fresh session to settle the stored testing delivery", 2*time.Minute, func() bool {
		held := r.claim(failing)
		return held.Session == testerSession && held.State == string(supervise.StateIdle) && held.Pending == nil
	})
	r.requireTesterEntry(failing)
	r.note("%s stayed in testing and the tester's fresh session settled entry %d's stored task as delivery %s",
		r.failing, testerEntry, reissued.DeliveryID)
	r.note("`legion claims list` at the end reads:\n%s", indentOutput(r.legionClaims("list")))
}

// awaitFreshSession waits until token runs in a new session without resuming the old session file.
func (r *providerErrorLive) awaitFreshSession(token claim.Token, old string) string {
	t := r.t
	t.Helper()
	var now api.OperatorClaim
	r.await(string(token)+" to run in a session of its own", paneReady, func() bool {
		now = r.claim(token)
		return now.Session != "" && now.Session != old &&
			(now.State == string(supervise.StateReady) || now.State == string(supervise.StateIdle) ||
				now.State == string(supervise.StateWorking))
	})
	launches := r.rt.LaunchesOf(token)
	last := launches[len(launches)-1]
	if last.ResumeSessionFile != "" {
		t.Fatalf("the retry of %s resumed %s, and --fresh-session asked for a new session", token, last.ResumeSessionFile)
	}
	r.note("%s was relaunched with no session to resume and registered %s (was %s)", token, now.Session, old)
	return now.Session
}

// ---- the Oh My Pi profile and the overlays -----------------------------------------------------------

// writeOmpProfile writes the profile every pane shares: the three stand-in providers, the models
// they serve, and the settings a pane needs to run unattended. The model each role uses is its own
// overlay's (writeOverlays).
func (r *providerErrorLive) writeOmpProfile(home, profile string) {
	t := r.t
	t.Helper()
	agent := filepath.Join(home, ".omp", "profiles", profile, "agent")
	if err := os.MkdirAll(agent, 0o700); err != nil {
		t.Fatalf("make the profile's agent directory %s: %v", agent, err)
	}
	var models, enabled strings.Builder
	models.WriteString("# Written by packages/daemon/internal/daemon/provider_error_retry_live_test.go.\nproviders:\n")
	for _, name := range []string{overloadedProvider, filteredProvider, malformedProvider} {
		api := "anthropic-messages"
		base := r.stands[name].url
		if name == filteredProvider {
			api, base = "openai-completions", base+"/v1"
		}
		fmt.Fprintf(&models, "  %s:\n    baseUrl: %s\n    api: %s\n    apiKey: a-literal-key-no-endpoint-checks\n"+
			"    models:\n      - id: %s\n        name: %s\n", name, base, api, name+"-model", name)
		fmt.Fprintf(&enabled, "  - %s\n", standinModel(name))
	}
	writeProofFile(t, filepath.Join(agent, "models.yml"), models.String())
	writeProofFile(t, filepath.Join(agent, "config.yml"),
		"# Written by packages/daemon/internal/daemon/provider_error_retry_live_test.go.\n"+
			"enabledModels:\n"+enabled.String()+
			// A fresh profile opens Oh My Pi's setup wizard, and a pane waiting on it never starts.
			"startup:\n  setupWizard: false\n")
}

// writeOverlays writes the Oh My Pi overlays each pane is told through PI_CONFIG_FILES: the
// operator's own, shared by every pane, which turns `retry.enabled` off so the host walks no
// fallback chain and every failed turn reaches the daemon; and one per claim naming the single
// model that claim's stand-in serves (writeRoleOverlay), so each claim's chain has no fallback
// below it.
func (r *providerErrorLive) writeOverlays(work string) map[claim.Token][]string {
	t := r.t
	t.Helper()
	dir := filepath.Join(work, "overlays")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	operator := filepath.Join(dir, "operator.yml")
	writeProofFile(t, operator, "# The operator's pane overlay (runtime.tmux.pi_config_files).\nretry:\n  enabled: false\n")
	overlays := map[claim.Token][]string{}
	for _, seeded := range r.issues() {
		path := filepath.Join(dir, string(seeded.role)+".yml")
		writeRoleOverlay(t, path, standinModel(seeded.provider))
		overlays[r.token(seeded.key, seeded.role)] = []string{operator, path}
	}
	return overlays
}

// ---- the model stand-ins -------------------------------------------------------------------------

// providerStandin is one provider endpoint of this proof's own: it answers every model request
// the way its provider name says, over the stand-in both proofs share (live_agent_proof_test.go),
// which records each request so a step can count the ones a task reached it in.
//
// Until it is armed it answers a turn instead, which is how the claim it serves answers the
// warm-up task its seed left pending and reaches the step that drives it idle, holding nothing
// (seed, awaitWarmedUp). The overloaded one is armed from the start, because the task its claim
// holds at boot is the ladder step 1 measures and every turn of it must end in the 529.
type providerStandin struct {
	*modelStandin

	mu    sync.Mutex
	armed bool
}

func newProviderStandin(t *testing.T, name string) *providerStandin {
	t.Helper()
	s := &providerStandin{modelStandin: &modelStandin{name: name}, armed: name == overloadedProvider}
	s.serve(t, s)
	return s
}

// arm is the step's word that every turn from now on is answered the way this stand-in's
// provider name says.
func (s *providerStandin) arm() {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.armed = true
}

// disarm makes the provider accept requests again before the operator retries the failed claim.
func (s *providerStandin) disarm() {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.armed = false
}

func (s *providerStandin) refusing() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.armed
}

func (s *providerStandin) ServeHTTP(w http.ResponseWriter, req *http.Request) {
	if _, ok := s.take(w, req); !ok {
		return
	}
	if !s.refusing() {
		s.warmAnswer(w, req)
		return
	}
	switch s.name {
	case overloadedProvider:
		writeOverloaded(w)
	case malformedProvider:
		// No word of this body is one Oh My Pi reads as transient, so the turn error is reported
		// `retryable: false` with status 400.
		writeInvalidRequest(w, `{"type":"invalid_request_error","message":"messages: unexpected role"}`)
	case filteredProvider:
		s.streamContentFilter(w)
	}
}

// warmAnswer answers one request of an unarmed stand-in with a turn that ends: the Messages
// stream for the two `anthropic-messages` providers, a chat completion that stops for the
// `openai-completions` one, and a token count for Oh My Pi's own count request, which is no turn
// and which an Anthropic stream would not answer.
func (s *providerStandin) warmAnswer(w http.ResponseWriter, req *http.Request) {
	if s.name == filteredProvider {
		s.streamCompletion(w, "stop")
		return
	}
	if !strings.HasSuffix(req.URL.Path, "/v1/messages") {
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"input_tokens":1000}`)
		return
	}
	streamAnthropicText(w, s.name, "WARMED")
}

// streamContentFilter answers one OpenAI chat completion: text, then a chunk whose
// `finish_reason` is `content_filter`, which is what a provider's own filter leaves behind.
func (s *providerStandin) streamContentFilter(w http.ResponseWriter) {
	s.streamCompletion(w, "content_filter")
}

// streamCompletion answers one OpenAI chat completion of text and a last chunk carrying finish,
// as modelfake writes it: `content_filter` is the refusal step 3 reads, and `stop` the warm-up
// turn a stand-in answers before it is armed.
func (s *providerStandin) streamCompletion(w http.ResponseWriter, finish string) {
	modelfake.WriteTurn(w, modelfake.Chat, filteredProvider+standinModelID, modelfake.Turn{Text: "I can start on that", Stop: finish})
}

// ---- the daemon's clock --------------------------------------------------------------------------

// ladderClock is the wall clock with the ladder's driven rungs shortened: a timer armed for one
// of them (ladderDriven, read off ladderDelays) fires after ladderDrivenSpan instead, because
// waiting the fourth and fifth rungs out would add twelve minutes and prove the same doubling the
// first three do. Every other duration the daemon arms — its probe interval, its registration
// deadline, and the ladder's own waited-out rungs — passes through untouched, so what the proof
// measures is measured where it is real.
type ladderClock struct {
	supervise.RealClock
}

func (c *ladderClock) AfterFunc(d time.Duration, f func()) supervise.Cancel {
	if driven, ok := ladderDriven(d); ok {
		d = driven
	}
	return c.RealClock.AfterFunc(d, f)
}
