//go:build e2e

// The live proof of what a provider error does to a worker's task (dispatch://INFRA-956 R2) and
// of the operator's hand on the claims it leaves (R3), driven against real Oh My Pi panes under
// the real daemon. scripts/e2e/provider-error-retry.sh builds this driver with `-tags e2e` and
// owns the nats-server and the PostgreSQL it runs against.
//
// The daemon is the whole daemon: run, the function `legion start` calls, through this package's
// own whole-daemon harness (startDaemonLogging) over the live-proof fixture (live_proof_test.go),
// so the proof exercises the real configuration, the real store and its migrations, the real HTTP
// API, the real claim supervision and its worker stream, and the real workflow. Each worker is a
// real `omp --mode rpc` under the real `legion worker-shim`, started by localruntime_live_test.go
// — a pod on a worker image from before dispatch://INFRA-3257 carries no tmux, so the pane is a
// child process group instead of a window — with this checkout's `@sjawhar/pi-envoy` and
// `@sjawhar/pi-legion` installed into an Oh My Pi profile of the run's own. The agents register,
// report ready and take their tasks over the daemon's own routes and stream, as they do in
// production.
//
// What stands in is the model endpoint and nothing else. Three HTTP stand-ins of the test's own
// answer the panes' provider requests, over the live-proof base this proof shares with the
// compaction proof — the stand-in, the answers it writes, the overlay writers, liveAgentProof's
// own reads and the recording log (live_agent_proof_test.go):
//
//   - overloaded: turn requests get 529 with `retry-after: 3600`; the handoff summary gets 400.
//     The retry header exceeds the Oh My Pi client's `maxRetryDelayMs` cap (60 s), which
//     makes it surface the original status instead of retrying, so one send is one
//     request. Without it, the pane retries the same request eleven times over about fifty
//     seconds whatever `retry.enabled` and `retry.maxRetries` say, which would hide the ladder's
//     own gaps inside the host's.
//   - filtered: an OpenAI chat completion that streams text and then ends `finish_reason:
//     content_filter`, which Oh My Pi reports as the turn error `Provider finish_reason:
//     content_filter` with no HTTP status at all. The role's chain names one model, so no
//     fallback is left, and an error that carries no status is one the daemon sends the task
//     again for.
//   - malformed: each armed turn gets 400 with an `invalid_request_error` body, which Oh My Pi reports
//     with status 400 — a client error that is none of 401, 403, 408 and 429. The daemon tries
//     one fresh session, then leaves a repeated failure to the workflow.
//
// Each pane's Oh My Pi overlay sets `retry.enabled: false` (PI_CONFIG_FILES, the key an operator's
// `runtime.tmux.pi_config_files` carries), so the host walks no fallback chain of its own and
// every failed turn reaches the daemon.
//
// How long it takes. The ladder's first ladderWaitedOut rungs are waited out where they are real:
// 30 s, 60 s and 120 s of wall clock, measured between the daemon's sends. Every rung above them
// is driven on the daemon's own clock (ladderDriven, ladderClock), because waiting the fourth and
// fifth out would add twelve minutes and measure the same ladder twice. With the pod's Oh My Pi
// the whole driver runs in about eight minutes, inside the twenty-minute bound
// scripts/e2e/lib/live-daemon-proof.sh gives it.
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
// claims are seeded with a warm-up task their stand-in answers (providerStandin.arm), so each is
// idle and live — a state the repair passes over too — by the time its own step delivers the
// task that step drives, exactly as those steps always have.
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
	"sync/atomic"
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
	"github.com/sjawhar/legion/daemon/internal/runtime"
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

// ladderSends is the first send and five re-sends. The sixth provider error queues the daemon's
// compaction, and the sixth in the fresh session is the one that earns the notice.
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

// providerErrorLive is one run of the proof: the booted daemon, the local runtime that started
// each pane, the daemon's own log as this driver reads it back, and the three issues it drives.
type providerErrorLive struct {
	liveAgentProof
	clock *ladderClock
	// ladder, refused and failing are the three issues, each in the phase its one worker works.
	ladder, refused, failing string
	// stands is each stand-in by its provider name.
	stands       map[string]*providerStandin
	ladderStart  api.OperatorClaim
	afterCompact *hostedTurnGate
	// seeded is the three issues as the seed wrote them, built once in newProviderErrorLive so
	// the task each claim holds pending at boot and the marker that task asks for are the same
	// in the seed and in the step that reads them back (seededIssue).
	seeded []seededIssue
	// ladderTask is the task the planner holds pending from the moment the daemon boots, which
	// step 1 measures the ladder's sends of, the ladder keeps on the claim, and the operator's
	// retry in step 5 sends to the fresh session.
	ladderTask string
}

// TestAProviderErrorKeepsTheTaskAndTheOperatorRetriesWhatItLeavesLive drives the retry ladder,
// the daemon's recovery, a refusal without HTTP status, two 400 failures, and the operator's
// stop and fresh-session commands against the claims those steps leave.
//
//nolint:paralleltest // it gives the process back the operator's own environment, as t.Setenv does (fixtureenv.Live).
func TestAProviderErrorKeepsTheTaskAndTheOperatorRetriesWhatItLeavesLive(t *testing.T) {
	fixtureenv.Live(t)
	r := newProviderErrorLive(t)
	r.step("step1-a-529-keeps-the-task-and-walks-the-30-60-120-ladder", r.ladderWalks)
	r.step("step2-the-daemon-compacts-starts-fresh-and-then-tells-the-controller", r.controllerIsTold)
	r.step("step3-a-content-filter-carries-no-status-and-the-task-goes-again", r.refusalGoesAgain)
	r.step("step4-the-daemon-retries-a-400-once-and-the-workflow-records-the-next-failure", r.cannotClearFails)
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
	r.afterCompact = r.stands[overloadedProvider].holdTurnAfter(t, ladderSends)
	r.writeOmpProfile(home, profile)
	overlays := r.writeOverlays(work)

	r.rt = newLocalRuntime(t, r.cfg.StateDir, r.legion, omp, home, profile)
	r.rt.daemonURL, r.rt.envoyURL, r.rt.natsURLs = r.cfg.DaemonURL, newPaneListener(t), r.cfg.NatsURLs
	r.rt.overlays = func(token claim.Token) []string { return overlays[token] }

	r.seed()
	recordOutboxWrites(t, r.st.Pool())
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
		if _, err := r.st.AdmitClaim(ctx, supervise.Claim{
			Token: token, Project: r.project, Tree: seeded.key, Issue: seeded.key, Role: seeded.role,
			Generation: 1, State: supervise.StateLaunching,
			BootTokenHash: supervise.HashBootToken("interrupted-" + randomSuffix(t)), ServingGeneration: 1,
		}); err != nil {
			t.Fatalf("record the unfinished launch of %s: %v", token, err)
		}
		// Unconfirmed and unread: the launch this seed interrupts never put the task in front of
		// an agent, so the relaunched pane is sent it once it reports ready.
		if err := r.st.PutDelivery(ctx, token, supervise.Delivery{
			ID: "seeded-start-" + randomSuffix(t), Task: seeded.task, Generation: 1,
			Phase: seeded.phase, QueuedAt: time.Now(),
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

// ladderWalks drives the first half of R2: the task a 529 takes back stays on the claim, goes to
// the same session again after 30 s, 60 s and 120 s, and the claim neither fails nor loses it.
//
// The task is the one the planner's claim has held pending since the daemon booted, which is
// what its phase's start left there (seed), so the first send is the daemon's own and this step
// waits for it rather than delivering a task of its own. It is read off the delivery's read
// mark, the instant the shim acknowledged that first prompt, which a provider error keeps
// (supervise's takeBackPending) — so every gap below is measured from the send that began the
// ladder and not from a later rung. Each later send is the instant the daemon wrote its record
// that the wait is over, never the instant this step's poll read that record: the poll reads each
// record up to its interval late, so the difference of two reads can fall under the wait the
// daemon kept, or hide a send that came early.
func (r *providerErrorLive) ladderWalks() {
	t := r.t
	token := r.token(r.ladder, claim.RolePlanner)
	r.awaitReady(token)
	r.ladderStart = r.claim(token)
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
				record.Attrs["claim"] == string(token) &&
				record.at.After(sent[attempt-1])
		})
		armed := r.lastLog(func(record loggedRecord) bool {
			return record.Message == "supervise: this provider error can clear; the task goes to the same session again after a wait" &&
				record.Attrs["claim"] == string(token) &&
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

	errors := r.logs(func(record loggedRecord) bool {
		return record.Message == providerErroredMessage &&
			record.Attrs["claim"] == string(token) && record.Attrs["httpStatus"] == float64(529)
	})
	if len(errors) < ladderSends-1 {
		t.Fatalf("the daemon read %d turns ending in a 529, want at least %d", len(errors), ladderSends-1)
	}
	r.note("every turn ended in a 529 the pane reported retryable=%v on model %v",
		errors[0].Attrs["retryable"], errors[0].Attrs["model"])

	held := r.claim(token)
	if held.Pending == nil || held.Pending.Task != task {
		t.Fatalf("%s holds pending %+v, want the task it was given", token, held.Pending)
	}
	if claimHeldIn(held, supervise.StateFailed, nil) {
		t.Fatalf("%s failed while the ladder ran: %+v", token, held)
	}
	if issue := r.issue(r.ladder); issue.Phase == phase.Held {
		t.Fatalf("%s was held while the ladder ran: %+v", r.ladder, issue)
	}
	r.note("%s is %s, still holding its task (%d re-sends counted on the delivery), and %s is %s",
		token, held.State, ladderSends-1, r.ladder, r.issue(r.ladder).Phase)
	// The send's record precedes the HTTP request: wait for the stand-in itself, not for
	// the poll of that record to happen late enough for the request to arrive.
	r.await("the overloaded stand-in to receive every send carrying the task", paneReady, func() bool {
		return r.stands[overloadedProvider].requestsHolding(marker) >= ladderSends
	})
	r.note("the overloaded stand-in answered 529 to %d requests, %d of them carrying the task itself",
		r.stands[overloadedProvider].count(), r.stands[overloadedProvider].requestsHolding(marker))
}

// controllerIsTold reads the refused handoff and the fresh-session launch before allowing more
// errors. The outbox audit reads both recovery operations and notices together, even after a
// lane deletes its completed rows. The last notice must also reach the controller's topic.
func (r *providerErrorLive) controllerIsTold() {
	t := r.t
	token := r.token(r.ladder, claim.RolePlanner)
	before := r.ladderStart
	launches := len(r.rt.LaunchesOf(token))
	sixth := r.awaitHostedProviderError(token, 529, ladderSends, 0)
	r.note("%s reported its sixth consecutive 529 in session %s", token, before.Session)
	r.awaitHostedCompactRow(r.ladder)
	r.awaitHostedCompaction(token, sixth.at, false, ladderSends)
	compact := r.awaitHostedRecovery(token, "provider-errors", "compact", 1, "refused")
	if got := r.stands[overloadedProvider].summaryRefusals.Load(); got != 1 {
		t.Fatalf("the overloaded provider refused %d handoff requests, want one real handoff refusal", got)
	}
	if after := r.claim(token); before.Session == "" || after.Session != before.Session ||
		after.Generation != before.Generation || len(r.rt.LaunchesOf(token)) != launches {
		t.Fatalf("the refused compaction changed %s's session or launch: before %+v, after %+v", token, before, after)
	}
	readOwnRecoveryEffects(t, t.Context(), r.st.Pool(), r.ladder).
		wantStep(t, "after the sixth 529", "compact", "provider-errors", 1)
	r.note("the daemon's handoff was refused, with no fresh launch and no provider-errors notice")

	// The handoff resends the owed task before its mark can finish. Do not let that turn
	// report its error until the mark is committed, or it can see the compaction still acting.
	r.afterCompact.await(&r.liveAgentProof, "the first request after the refused handoff")
	firstFresh := r.stands[overloadedProvider].holdTurnAfter(t, 0)
	r.clock.fastRecovery.Store(true)
	defer r.clock.fastRecovery.Store(false)
	r.afterCompact.release()
	next := r.awaitHostedProviderError(token, 529, ladderSends+1, 0)
	if !next.at.After(compact.ended) {
		t.Fatalf("the seventh 529 was reported before the compaction finished: %s <= %s", next.at, compact.ended)
	}
	fresh := r.awaitHostedFreshSession(before, launches, "provider-errors", 2)
	effects := readOwnRecoveryEffects(t, t.Context(), r.st.Pool(), r.ladder)
	effects.want(t, "after the seventh 529", []string{"compact", "fresh_session"}, nil)
	effects.steps[1].wantRef(t, "after the seventh 529", "provider-errors", 2)
	r.note("the seventh 529 started exactly one fresh session with no provider-errors notice")

	from := r.daemon.count()
	firstFresh.release()
	for run := 1; run <= ladderSends; run++ {
		r.awaitHostedProviderError(token, 529, run, from)
	}
	topic := notify.RoleTopicPrefix + string(claim.ControllerToken(r.project))
	var told []listenerPublish
	r.await("the controller's notice after six 529s in the fresh session", paneReady, func() bool {
		told = nil
		for _, published := range r.notices.acceptedOn(topic) {
			if kind, _ := decodeNotice(t, published.Payload); kind == string(record.ProviderErrorsNotice) {
				told = append(told, published)
			}
		}
		return len(told) > 0
	})
	if want := noticeSummary(record.ProviderErrorsNotice, r.ladder); len(told) != 1 || told[0].Message != want {
		t.Fatalf("the controller's provider-errors notices = %+v, want only %q", told, want)
	}
	_, reason := decodeNotice(t, told[0].Payload)
	wantRecoveryReason(t, reason, "6 turns in a row", "compact", "fresh session")
	effects = readOwnRecoveryEffects(t, t.Context(), r.st.Pool(), r.ladder)
	effects.want(t, "after six 529s in the fresh session", []string{"compact", "fresh_session"},
		[]string{"notice/provider-errors", "controller_notice/provider-errors"})
	for _, notice := range effects.notices {
		if notice.id <= effects.steps[1].id {
			t.Fatalf("the provider-errors notice was written before the fresh session: %+v", notice)
		}
	}
	if after := r.claim(token); after.Session != fresh.Session || len(r.rt.LaunchesOf(token)) != launches+1 {
		t.Fatalf("the notice left %s in session %q after %d launches, want %q after %d",
			token, after.Session, len(r.rt.LaunchesOf(token)), fresh.Session, launches+1)
	}
	if issue := r.issue(r.ladder); issue.Phase != phase.Planning {
		t.Fatalf("%s was moved by the run of provider errors: %+v", r.ladder, issue)
	}
	r.note("six refused turns in the fresh session told the controller once on %s: %q", topic, reason)
}

// refusalGoesAgain drives the second half of R2: a turn a content filter ended carries no HTTP
// status, so the task goes to the same session again after 30 s and nobody is told to hold the
// issue.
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
	errored := r.awaitLogFrom("the turn a content filter ended", from, 4*time.Minute, func(record loggedRecord) bool {
		return record.Message == providerErroredMessage &&
			record.Attrs["claim"] == string(token)
	})
	// A refusal carries no HTTP status at all, and an error with no status is one the daemon
	// sends the task again for.
	if errored.Attrs["retryable"] != false || errored.Attrs["httpStatus"] != float64(0) {
		t.Fatalf("the refused turn was reported retryable=%v httpStatus=%v, want a plain refusal",
			errored.Attrs["retryable"], errored.Attrs["httpStatus"])
	}
	armed := r.awaitLogFrom("the refusal's wait", from, time.Minute, func(record loggedRecord) bool {
		return record.Message == "supervise: this provider error can clear; the task goes to the same session again after a wait" &&
			record.Attrs["claim"] == string(token)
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
	// The first send is the start of the turn the content filter ended: the daemon's own record of
	// it, which names the delivery the error names too. It is a record the daemon wrote once, so no
	// later send can stand in for it, and it is no moment this step read: both ends of the gap are
	// the daemon's own instants, as in ladderWalks. The turn starts after its prompt went out, so
	// the gap it gives is no longer than the one from the send itself.
	started := r.daemon.firstAfter(from, func(record loggedRecord) bool {
		return record.Message == "supervise: a turn started" && record.Attrs["claim"] == string(token) &&
			record.Attrs["delivery"] == errored.Attrs["delivery"]
	})
	if started == nil {
		t.Fatalf("the daemon recorded no start of the turn of delivery %v that the content filter ended",
			errored.Attrs["delivery"])
	}
	sent := started.at

	again := r.awaitLogFrom("the refused task sent again", from, ladderDelays[0]+ladderTolerance+time.Minute, func(record loggedRecord) bool {
		return record.Message == "supervise: the wait after a provider error is over; the task goes again" &&
			record.Attrs["claim"] == string(token)
	})
	gap := again.at.Sub(sent)
	if gap < ladderDelays[0] {
		t.Fatalf("the refused task went again %s after it was first sent, want at least %s", gap.Round(time.Millisecond), ladderDelays[0])
	}
	held := r.claim(token)
	if held.Pending == nil || held.Pending.Task != task {
		t.Fatalf("%s holds pending %+v, want the task it was given", token, held.Pending)
	}
	issue := r.issue(r.refused)
	if issue.Phase != phase.Implementing {
		t.Fatalf("%s is %s, want it still implementing and held for nobody", r.refused, issue.Phase)
	}
	if notices := r.architectNotices(r.refused, "held"); len(notices) != 0 {
		t.Fatalf("%s's architect was told %d held notices, want none", r.refused, len(notices))
	}
	r.note("the task went again %s after the first send, %s still holds it, %s is %s and its architect was told nothing",
		gap.Round(time.Second), token, r.refused, issue.Phase)
}

// cannotClearFails observes the daemon's one fresh session for a permanent error. The same
// error on the replacement must reach the workflow as a live worker's failure, not a hold.
func (r *providerErrorLive) cannotClearFails() {
	t := r.t
	token := r.token(r.failing, claim.RoleTester)
	r.awaitReady(token)
	r.awaitWarmedUp(r.failing)
	before := r.claim(token)
	launches := len(r.rt.LaunchesOf(token))
	second := r.stands[malformedProvider].holdTurnAfter(t, 1)
	r.stands[malformedProvider].arm()
	marker := "MALFORMED-" + randomSuffix(t)
	task := "Say the word " + marker + " and nothing else."
	from := r.daemon.count()
	status, body := r.d.request(http.MethodPost, "/legion/v1/operator/claims/"+string(token)+"/deliver",
		api.DeliverRequest{Task: task}, true)
	if status != http.StatusOK {
		t.Fatalf("deliver the malformed task = %d %s, want 200", status, body)
	}
	r.awaitHostedProviderError(token, 400, 1, from)
	fresh := r.awaitHostedFreshSession(before, launches, "failed-worker", 1)
	r.assertTesterFailureEffects(nil)
	r.note("the first HTTP 400 started session %s in place of %s and wrote no hold or worker-died notice",
		fresh.Session, before.Session)

	from = r.daemon.count()
	second.release()
	r.awaitHostedProviderError(token, 400, 1, from)
	var failed supervise.Claim
	r.await("the replacement tester's recorded failure", paneReady, func() bool {
		failed = r.hostedStoredClaim(token)
		return failed.State == supervise.StateFailed
	})
	if failed.Session != fresh.Session || failed.Generation != fresh.Generation || failed.FailureCause != supervise.CauseProviderError ||
		failed.FailedAt.IsZero() || failed.Failure == "" || len(r.rt.LaunchesOf(token)) != launches+1 {
		t.Fatalf("the repeated 400 left %+v, want the replacement launch's provider failure and no third launch", failed)
	}
	r.assertTesterFailureEffects(&failed)
	r.note("the replacement launch recorded %s and the owning testing step wrote one worker-died notice, without holding its task",
		failed.FailureCause)

	// Step 5 still retries this failed claim through the command line. Keep the first response
	// of that retry open until the driver reads the task the operator's fresh session was sent.
	r.stands[malformedProvider].holdTurnAfter(t, 0)
}

func (r *providerErrorLive) assertTesterFailureEffects(failed *supervise.Claim) {
	t := r.t
	t.Helper()
	ctx, pool := t.Context(), r.st.Pool()
	if failed != nil {
		r.await("the owning testing step's worker-died decision", paneReady, func() bool {
			return len(writtenNotices(t, pool, r.failing, "worker-died")) > 0
		})
	}
	var fresh, held, released int
	if err := pool.QueryRow(ctx, `select
		count(*) filter (where kind = 'supervise' and payload->>'op' = 'fresh_session'),
		count(*) filter (where kind in ('notice', 'controller_notice') and payload->>'kind' = 'held'),
		count(*) filter (where kind in ('issue_suspend', 'issue_release', 'issue_bundle')
			or (kind = 'supervise' and payload->>'op' in ('suspend', 'idle_release')))
		from outbox_written where issue = $1`, r.failing).Scan(&fresh, &held, &released); err != nil {
		t.Fatalf("read the tester's recovery and hold effects: %v", err)
	}
	if fresh != 1 || held != 0 || released != 0 {
		t.Fatalf("tester recovery wrote %d fresh-session, %d held and %d suspension/release effects, want 1/0/0",
			fresh, held, released)
	}
	issue := readIssue(t, pool, r.failing)
	if issue == nil || issue.Phase != phase.Testing || issue.Hold != nil {
		t.Fatalf("the tester's issue = %+v, want testing without a hold", issue)
	}
	plan, err := store.ReadOnly(ctx, pool, "read the tester's plan", func(ctx context.Context, tx pgx.Tx) (*record.StoredPlan, error) {
		return r.records.Plan(ctx, tx, r.failing, issue.Generation)
	})
	if err != nil || plan == nil || len(plan.Tasks) == 0 {
		t.Fatalf("read %s's tasks: plan %+v, error %v", r.failing, plan, err)
	}
	for _, task := range plan.Tasks {
		if task.State == record.TaskHeld || task.HoldReason != "" {
			t.Fatalf("the tester's task %s is held: %+v", task.Task, task)
		}
	}
	notices := writtenNotices(t, pool, r.failing, "worker-died")
	if failed == nil {
		if len(notices) != 0 {
			t.Fatalf("the recovered tester wrote worker-died notices: %+v", notices)
		}
		return
	}
	if len(notices) != 1 || notices[0].Role != claim.RoleTester || notices[0].Phase != phase.Testing ||
		notices[0].Failure == nil || notices[0].Failure.Cause != string(failed.FailureCause) ||
		notices[0].Failure.Detail != failed.Failure || strings.Contains(notices[0].Reason, "does not work") {
		t.Fatalf("worker-died = %+v, want one decision of the owning testing step for the replacement launch's failure %q",
			notices, failed.Failure)
	}
	r.waitArchitectNotices(r.failing, "worker-died", 1)
}

// These reads are shared by the two hosted recovery proofs. They correlate the daemon's
// operation, the persisted recovery mark and the pane's actual launch.
func (r *liveAgentProof) awaitHostedProviderError(token claim.Token, status, run, from int) *loggedRecord {
	r.t.Helper()
	errored := r.awaitLogFrom(fmt.Sprintf("%s's provider-error turn %d (HTTP %d)", token, run, status),
		from, paneReady, func(line loggedRecord) bool {
			return line.Message == providerErroredMessage && line.Attrs["claim"] == string(token) &&
				line.Attrs["httpStatus"] == float64(status) && line.Attrs["providerErrorRun"] == float64(run)
		})
	if status == 400 && errored.Attrs["retryable"] != false {
		r.t.Fatalf("%s's HTTP 400 was reported retryable=%v, want false", token, errored.Attrs["retryable"])
	}
	return errored
}

// Read the competing outcomes first. A daemon that still tells at six gives a direct failure
// with the unexpected notice, not a timeout waiting for a compaction it will never attempt.
func (r *liveAgentProof) awaitHostedCompactRow(issue string) {
	t := r.t
	t.Helper()
	var effects ownRecoveryEffects
	r.await("the sixth provider error's outbox decision for "+issue, paneReady, func() bool {
		effects = readOwnRecoveryEffects(t, t.Context(), r.st.Pool(), issue)
		return len(effects.steps) != 0 || len(effects.notices) != 0
	})
	effects.wantStep(t, "the sixth provider error", "compact", "provider-errors", 1)
}

func (r *liveAgentProof) awaitHostedCompaction(token claim.Token, after time.Time, compacted bool, run int) {
	r.t.Helper()
	ended := r.awaitLogFrom("the daemon's compaction of "+string(token)+" to end", 0, runtime.CompactTimeout, func(line loggedRecord) bool {
		return line.Message == "supervise: the compaction of the claim's session is over" &&
			line.Attrs["claim"] == string(token) && line.at.After(after)
	})
	if ended.Attrs["compacted"] != compacted || ended.Attrs["providerErrorRun"] != float64(run) {
		r.t.Fatalf("%s's compaction ended compacted=%v providerErrorRun=%v, want %t and %d",
			token, ended.Attrs["compacted"], ended.Attrs["providerErrorRun"], compacted, run)
	}
}

func (r *liveAgentProof) awaitHostedRecovery(token claim.Token, caseName, op string, step int, outcome string) ownRecoveryMark {
	t := r.t
	t.Helper()
	ctx, pool := t.Context(), r.st.Pool()
	r.await(fmt.Sprintf("%s's %s recovery step %d to end %s", token, caseName, step, outcome), paneReady, func() bool {
		var ended bool
		if err := pool.QueryRow(ctx, `select exists(select 1 from recoveries
			where claim = $1 and recovery = $2 and op = $3 and step = $4 and outcome = $5 and ended_at is not null)`,
			string(token), caseName, op, step, outcome).Scan(&ended); err != nil {
			t.Fatalf("read %s's %s recovery outcome: %v", token, caseName, err)
		}
		return ended
	})
	return recoveryMarkRow(t, ctx, pool, token, caseName)
}

func (r *liveAgentProof) hostedStoredClaim(token claim.Token) supervise.Claim {
	r.t.Helper()
	c, found, err := r.st.ReadClaim(r.t.Context(), token)
	if err != nil || !found {
		r.t.Fatalf("read %s's stored claim: found=%t, error=%v", token, found, err)
	}
	return c
}

func (r *liveAgentProof) awaitHostedFreshSession(before api.OperatorClaim, launches int, caseName string, step int) supervise.Claim {
	t := r.t
	t.Helper()
	token := before.Token
	r.awaitHostedRecovery(token, caseName, "fresh_session", step, "ran")
	var fresh supervise.Claim
	r.await(string(token)+"'s replacement pane to register and report ready", paneReady, func() bool {
		fresh = r.hostedStoredClaim(token)
		return fresh.Session != "" && fresh.Session != before.Session && supervise.SaidReady(fresh.State)
	})
	started := r.rt.LaunchesOf(token)
	if before.Session == "" || fresh.Generation <= before.Generation || len(started) != launches+1 ||
		started[launches].Generation != fresh.Generation || started[launches].ResumeSessionFile != "" ||
		fresh.Abandoned.Session != before.Session ||
		fresh.Abandoned.Why != "the daemon's own recovery of this agent started it in a new session" {
		t.Fatalf("%s's fresh session was %q (launch %d, abandoned %+v, %d launches), want one new launch without a resume of %q",
			token, fresh.Session, fresh.Generation, fresh.Abandoned, len(started), before.Session)
	}
	r.note("%s now runs in session %s (launch %d), replacing %s", token, fresh.Session, fresh.Generation, before.Session)
	return fresh
}

// hostedTurnGate holds exactly one model turn, after the requested number of intervening turns.
// Summary and side requests do not call it. Cancellation lets a stopped pane drop its request.
type hostedTurnGate struct {
	remaining atomic.Int32
	reached   chan struct{}
	resume    chan struct{}
	release   func()
}

func newHostedTurnGate(t *testing.T, turns int) *hostedTurnGate {
	gate := &hostedTurnGate{reached: make(chan struct{}), resume: make(chan struct{})}
	gate.remaining.Store(int32(turns))
	gate.release = sync.OnceFunc(func() { close(gate.resume) })
	t.Cleanup(gate.release)
	return gate
}

func (g *hostedTurnGate) wait(ctx context.Context) {
	if g == nil || g.remaining.Add(-1) != -1 {
		return
	}
	close(g.reached)
	select {
	case <-g.resume:
	case <-ctx.Done():
	}
}

func (g *hostedTurnGate) await(r *liveAgentProof, what string) {
	r.t.Helper()
	r.await(what, paneReady, func() bool {
		select {
		case <-g.reached:
			return true
		default:
			return false
		}
	})
}

// operatorDrivesTheClaims drives R3 with the `legion` binary this checkout built: the stop of a
// phase worker that is still working, its retry in a fresh session, and the same retry of the
// claim the malformed provider failed.
func (r *providerErrorLive) operatorDrivesTheClaims() {
	t := r.t
	planner := r.token(r.ladder, claim.RolePlanner)
	before := r.claim(planner)
	r.note("`legion claims stop` on %s, which is %s in session %s", planner, before.State, before.Session)
	r.note("%s", r.legionClaims("stop", "--claim", string(planner)))
	r.await(string(planner)+" to be queued after the operator's stop", 2*time.Minute, func() bool {
		return claimHeldIn(r.claim(planner), supervise.StateQueued, nil)
	})
	r.note("`legion claims list` now reads:\n%s", indentOutput(r.legionClaims("list")))

	r.note("%s", r.legionClaims("retry", "--claim", string(planner), "--fresh-session"))
	// The stopped planner still holds the task its ladder kept, so the fresh session is sent that
	// task, and the restart's own phase task waits in the outbox behind it ("a delivery is already
	// pending") until the kept one is retired. That is R2 and R3 together: a provider error takes
	// the task away from nobody, and neither does a stop and a retry.
	sent := r.awaitFreshSession(planner, before.Session)
	if sent != r.ladderTask {
		t.Fatalf("the planner's fresh session was sent %q, want the task its ladder kept, %q", sent, r.ladderTask)
	}

	failing := r.token(r.failing, claim.RoleTester)
	stale := r.claim(failing)
	r.note("`legion claims retry --fresh-session` on %s, which is %s in session %s", failing, stale.State, stale.Session)
	r.note("%s", r.legionClaims("retry", "--claim", string(failing), "--fresh-session"))
	r.awaitFreshSession(failing, stale.Session)
	if issue := r.issue(r.failing); issue.Phase != phase.Testing {
		t.Fatalf("%s is %s after its worker's retry, want it back in testing", r.failing, issue.Phase)
	}
	r.note("%s is still %s after the operator's retry", r.failing, r.issue(r.failing).Phase)
	r.note("`legion claims list` at the end reads:\n%s", indentOutput(r.legionClaims("list")))
}

// awaitFreshSession waits until token runs in a session other than old, having been relaunched
// with no recorded session to resume, and answers the task that new session was sent.
func (r *providerErrorLive) awaitFreshSession(token claim.Token, old string) string {
	t := r.t
	t.Helper()
	var now api.OperatorClaim
	r.await(string(token)+" to run in a session of its own", paneReady, func() bool {
		now = r.claim(token)
		return now.Session != "" && now.Session != old &&
			(claimHeldIn(now, supervise.StateReady, nil) || claimHeldIn(now, supervise.StateIdle, nil) ||
				claimHeldIn(now, supervise.StateWorking, nil))
	})
	launches := r.rt.LaunchesOf(token)
	last := launches[len(launches)-1]
	if last.ResumeSessionFile != "" {
		t.Fatalf("the retry of %s resumed %s, and --fresh-session asked for a new session", token, last.ResumeSessionFile)
	}
	var sent string
	r.await("the task "+string(token)+"'s new session was sent", 2*time.Minute, func() bool {
		held := r.claim(token)
		if held.Pending == nil {
			return false
		}
		sent = held.Pending.Task
		return sent != ""
	})
	r.note("%s was relaunched with no session to resume, registered %s (was %s), and that session was sent: %q",
		token, now.Session, old, sent)
	return sent
}

// awaitFirstSend waits until the claim's pending task is task and the daemon has put it in front
// of its agent, and answers the instant it did: the delivery's read mark, which the shim's
// acknowledgement of that first prompt set. A provider error keeps the mark while it takes the
// task back (supervise's takeBackPending), so the instant answered here stays the first send's
// however far the ladder climbs afterwards.
func (r *providerErrorLive) awaitFirstSend(token claim.Token, task string) time.Time {
	r.t.Helper()
	var at time.Time
	r.await(string(token)+" to be sent the task its start left pending", paneReady, func() bool {
		held := r.claim(token)
		if held.Pending == nil || held.Pending.Task != task || held.Pending.DeliveredAt == nil {
			return false
		}
		at = *held.Pending.DeliveredAt
		return true
	})
	return at
}

// awaitWarmedUp waits until the claim has answered the warm-up task its seed left pending and
// holds nothing (seed). Only then is the claim's next task this step's own, and only then is a
// deliver of it taken: the daemon refuses a second task while one is pending. A claim idle with
// no task is also one admission's repair of a slotted worker passes over, since the repair
// starts no phase whose claim is in a live state (workflow.StartFor).
func (r *providerErrorLive) awaitWarmedUp(issue string) {
	r.t.Helper()
	seeded := r.seededFor(issue)
	token := r.token(seeded.key, seeded.role)
	r.await(string(token)+" to answer the warm-up task its start left pending", paneReady, func() bool {
		held := r.claim(token)
		return held.Pending == nil && !held.InTurn
	})
	if got := r.stands[seeded.provider].requestsHolding(seeded.marker); got == 0 {
		r.t.Fatalf("the %s stand-in answered no request carrying %s's warm-up task", seeded.provider, token)
	}
	r.note("%s answered the warm-up task its start left pending (%q) and holds nothing, so what it is given next is this step's",
		token, seeded.task)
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
	writeProofFile(t, operator, fmt.Sprintf("# The operator's pane overlay (runtime.tmux.pi_config_files).\n"+
		"retry:\n  enabled: false\ncompaction:\n  keepRecentTokens: %d\n", compactKeepRecentTokens))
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

	mu              sync.Mutex
	armed           bool
	gate            *hostedTurnGate
	summaryRefusals atomic.Uint32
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

func (s *providerStandin) holdTurnAfter(t *testing.T, turns int) *hostedTurnGate {
	gate := newHostedTurnGate(t, turns)
	s.mu.Lock()
	defer s.mu.Unlock()
	s.gate = gate
	return gate
}

func (s *providerStandin) ServeHTTP(w http.ResponseWriter, req *http.Request) {
	body, ok := s.take(w, req)
	if !ok {
		return
	}
	s.mu.Lock()
	armed, gate := s.armed, s.gate
	s.mu.Unlock()
	if s.name != filteredProvider {
		switch {
		case !strings.HasSuffix(req.URL.Path, "/v1/messages"):
			s.warmAnswer(w, req)
			return
		case isSideQuestion(body):
			streamAnthropicText(w, s.name, "PROCEEDING")
			return
		}
	}
	if s.name == overloadedProvider {
		handoff := strings.Contains(body, compactHandoffMarker)
		if handoff || strings.Contains(body, compactSummaryMarker) {
			if handoff {
				s.summaryRefusals.Add(1)
			}
			writeInvalidRequest(w, anthropicRefusal("the summarizer refuses this request"))
			return
		}
	}
	if !armed {
		s.warmAnswer(w, req)
		return
	}
	gate.wait(req.Context())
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

// ladderClock shortens the last two rungs throughout the run and the rest only during the
// recovery step. Those later retries prove the notice boundary, not the time between sends.
type ladderClock struct {
	supervise.RealClock
	fastRecovery atomic.Bool
}

func (c *ladderClock) AfterFunc(d time.Duration, f func()) supervise.Cancel {
	if driven, ok := ladderDriven(d); ok {
		d = driven
	} else if c.fastRecovery.Load() && (slices.Contains(ladderDelays[:ladderWaitedOut], d) || d == 10*time.Minute) {
		d = ladderDrivenSpan
	}
	return c.RealClock.AfterFunc(d, f)
}
