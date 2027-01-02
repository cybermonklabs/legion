package daemon

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"net/http"
	"reflect"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/envoy/dispatchwire/report"
	"github.com/sjawhar/envoy/envoybus/envoybustest"
	"github.com/sjawhar/envoy/listenerwire"

	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/notify"
	"github.com/sjawhar/legion/daemon/internal/pods"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/runtime/sandbox"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

const nativeRetroTask = "generated/retro/1/default/build"

type nativeRetroFinding struct {
	text, id string
	kept     *jetstream.RawStreamMsg
	wake     *jetstream.RawStreamMsg
}

type nativeRetroFindingClock struct {
	supervise.RealClock
	advance atomic.Int64
	fixed   atomic.Int64
}

func (c *nativeRetroFindingClock) Now() time.Time {
	if at := c.fixed.Load(); at != 0 {
		return time.Unix(0, at)
	}
	return c.RealClock.Now().Add(time.Duration(c.advance.Load()))
}

type nativeRetroQueuedStart struct {
	held atomic.Bool
	row  atomic.Int64
}

type nativeRetroStartGate struct {
	entered chan int64
	release chan struct{}
}

type nativeRetroFindingRig struct {
	*idleWakeRig
	st            *store.Store
	issue         idleRigIssue
	architect     idleRigIssue
	original      idleRigRole
	retro         supervise.Claim
	stream        jetstream.Stream
	runtime       *atomic.Pointer[sandbox.Runtime]
	startGate     *atomic.Pointer[nativeRetroStartGate]
	queuedStart   *nativeRetroQueuedStart
	client        *dispatch.HTTPClient
	closedAt      time.Time
	closedPull    dispatch.WorkflowPull
	initialStarts map[string]int
	closeRequests int
	protected     *nativeRetroProtectedFlow
}

func TestAGeneratedRetrosFindingReachesItsRootArchitectAfterVerifiedClose(t *testing.T) {
	t.Parallel()
	runProtectedRetroFinding(t, false, true, nil)
}

func TestTheOriginalArchitectReceivesARetainedRetroFindingAcrossCloseAndRestart(t *testing.T) {
	t.Parallel()
	t.Run("exit-after-close", func(t *testing.T) {
		t.Parallel()
		runProtectedRetroFinding(t, false, false, nil)
	})
	t.Run("exit-before-close", func(t *testing.T) {
		t.Parallel()
		runProtectedRetroFinding(t, true, false, nil)
	})
}

func TestTheRosterTakesVerifiedCloseBeforeTheRetrosFindingReachesTheOriginalArchitect(t *testing.T) {
	t.Parallel()
	roster := &nativeRetroRosterFirst{closing: make(chan struct{}, 1), proceed: make(chan struct{})}
	runProtectedRetroFinding(t, false, true, roster)
}

func TestAReplayCannotRenewTheAuthenticatedFindingOfAnOldLauncher(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name        string
		legacyExit  bool
		expired     bool
		acceptFirst bool
	}{
		{name: "original-retention-live", legacyExit: true},
		{name: "original-retention-expired", legacyExit: true, expired: true},
		{name: "timed-launch-copy-expires-before-intake", expired: true},
		{name: "timed-launch-copy-expires-after-queueing", expired: true, acceptFirst: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			flow := &nativeRetroProtectedFlow{legacyExit: tc.legacyExit}
			r := makeNativeRetroFindingRig(t, flow)
			flow.finishClose(r)
			r.setFindingWakePaused(true)
			finding := flow.publish(r, "the unchanged example still omits the empty case.")
			endedAt := r.reportAndExitRetro()
			var envelope idleRigEnvelope
			var wake listenerwire.LegionWakeReport
			if err := json.Unmarshal(finding.wake.Data, &envelope); err != nil {
				t.Fatal(err)
			}
			if err := json.Unmarshal([]byte(envelope.Payload), &wake); err != nil {
				t.Fatal(err)
			}
			proof := wake.Publication
			if proof == nil || proof.Session != r.retro.Session || proof.ID != finding.id {
				t.Fatal("the actual listener did not name the authenticated publication of the original retrospective")
			}
			deadline := time.UnixMilli(min(proof.Until, proof.At+time.Hour.Milliseconds()))
			if !tc.legacyExit && !deadline.Before(endedAt.Add(time.Hour)) {
				t.Fatal("the authenticated copy must expire while the timed launch still authorizes a wake")
			}
			r.stopDaemon()
			r.holdFindingStarts()
			if tc.expired && !tc.acceptFirst {
				r.clock.(*nativeRetroFindingClock).fixed.Store(deadline.UnixNano())
			}
			r.boot()
			r.setFindingWakePaused(false)
			r.awaitWakeAck(finding, finding.wake.Sequence)
			if tc.acceptFirst {
				r.requireQueuedFindingStarts(1)
				r.stopDaemon()
				r.clock.(*nativeRetroFindingClock).fixed.Store(deadline.UnixNano())
				r.boot()
				row := r.releaseFindingStarts()
				testwait.WithinPolling(t, 15*time.Second, testwait.Poll, "the start of the expired copy to settle", func() bool {
					var exists bool
					if err := r.pool.QueryRow(t.Context(), `select exists(select 1 from outbox where id = $1)`, row).Scan(&exists); err != nil {
						t.Fatal(err)
					}
					return !exists
				})
			}
			if tc.expired {
				r.awaitWakeAck(finding, r.replay(finding.wake))
				r.requireQueuedFindingStarts(0)
				if !r.architectStopped() || flow.replyCount(r, finding) != 0 {
					t.Fatal("an expired authenticated copy woke the architect")
				}
				return
			}
			r.requireQueuedFindingStarts(1)
			r.releaseFindingStarts()
			flow.awaitReply(r, finding)
			flow.assertReplay(r, finding)
			launch := r.readRetroLaunch()
			var until int64
			if err := r.pool.QueryRow(t.Context(), `select (extract(epoch from retro_finding_until) * 1000)::bigint
				from task_agent_launches where binding_id = $1 and retro_exited_at is null`, launch.BindingID).Scan(&until); err != nil || until != deadline.UnixMilli() {
				t.Fatalf("the authenticated legacy wake deadline changed: got %d, want the original deadline %d: %v", until, deadline.UnixMilli(), err)
			}
		})
	}
}

type nativeRetroLegacyObserver struct{ *sandbox.Runtime }

func (rt nativeRetroLegacyObserver) Probe(ctx context.Context, loc runtime.Locator) (runtime.Observation, error) {
	seen, err := rt.Runtime.Probe(ctx, loc)
	seen.ExitedAt = time.Time{}
	return seen, err
}

func (rt nativeRetroLegacyObserver) ObserveProcess(ctx context.Context, loc runtime.Locator) (runtime.Observation, error) {
	seen, err := rt.Runtime.ObserveProcess(ctx, loc)
	seen.ExitedAt = time.Time{}
	return seen, err
}

func (rt nativeRetroLegacyObserver) Observe(ctx context.Context) (<-chan runtime.Observation, error) {
	base, err := rt.Runtime.Observe(ctx)
	if err != nil {
		return nil, err
	}
	out := make(chan runtime.Observation)
	go func() {
		defer close(out)
		for seen := range base {
			seen.ExitedAt = time.Time{}
			select {
			case out <- seen:
			case <-ctx.Done():
				return
			}
		}
	}()
	return out, nil
}

func TestNativeRetroOnlyHoldsItsOwnRootAndRespectsOperatorStop(t *testing.T) {
	t.Parallel()
	r := newNativeRetroFindingRig(t)
	before := r.beforeClose()
	r.closeIssue(nil)
	r.requireIdleViewHoldsOnlyItsRetro()
	finding := r.keepFinding("After verified Close, the live retro found a second missing example.", "retro-after-verified-close")
	r.awaitWakeAck(finding, finding.wake.Sequence)
	r.awaitFinding(finding)
	r.replayFindings(before, finding)
	r.requireStopWinsOverLateFinding()
}

func newNativeRetroFindingRig(t *testing.T) *nativeRetroFindingRig {
	t.Helper()
	return makeNativeRetroFindingRig(t, nil)
}

func makeNativeRetroFindingRig(t *testing.T, protected *nativeRetroProtectedFlow) *nativeRetroFindingRig {
	t.Helper()
	const name = "late-retro"
	ctx := t.Context()
	var st *store.Store
	var attempt string
	var sandboxRuntime atomic.Pointer[sandbox.Runtime]
	var startGate atomic.Pointer[nativeRetroStartGate]
	var queuedStart nativeRetroQueuedStart
	listenerEnv := []string{"ENVOY_WEBHOOKS=github", "ENVOY_GITHUB_WEBHOOK_SECRET=" + findingWebhookSecret, "ENVOY_REVIEWER_APP_ID=1"}
	if protected != nil {
		broker := sharedScratchBroker()
		listenerEnv = append(listenerEnv, "ENVOY_AGENT_SECRETS_URL="+broker.url, "ENVOY_AGENT_SECRETS_ACCOUNT_TOKEN_FILE="+broker.accountFile)
	}
	seed := idleRigSeed{name: name, roles: []claim.Role{claim.RoleRetro}, withoutTask: true,
		plan: &idleRigPlan{TakeTurn: true, HoldTurn: true}}
	if protected != nil {
		seed.roles = []claim.Role{claim.RoleArchitect}
		seed.plan = nil
	}
	rig := newIdleRigWith(t, idleRigOptions{
		Clock:       &nativeRetroFindingClock{},
		ListenerEnv: listenerEnv,
		wrapRuntime: func(rt *sandbox.Runtime) runtime.Runtime {
			sandboxRuntime.Store(rt)
			if protected != nil && protected.legacyExit {
				return nativeRetroLegacyObserver{rt}
			}
			return rt
		},
		daemonHooks: func(o *overrides) {
			if protected != nil {
				o.githubAPI = protected.driver.githubURL
				if roster := protected.rosterFirst; roster != nil {
					o.taskQueue = func(q *taskIssueQueue) { roster.queue = q }
					o.beforeOutboxStatusWrite = func(row record.OutboxRow) {
						payload, err := record.DecodeOutboxPayload(row)
						status, ok := payload.(record.StatusWrite)
						if err != nil || !ok || status.Kind != record.CloseStatusRow {
							return
						}
						select {
						case roster.closing <- struct{}{}:
						default:
						}
						select {
						case <-roster.proceed:
						case <-t.Context().Done():
						}
					}
				}
			}
			o.holdOutbox = func(row record.OutboxRow) bool {
				if row.Kind != record.OutboxKindSupervise || !queuedStart.held.Load() {
					return false
				}
				payload, err := record.DecodeOutboxPayload(row)
				start, ok := payload.(record.SuperviseRequest)
				if err != nil || !ok || !start.RetroWake || start.RetroCloseAt == nil {
					return false
				}
				queuedStart.row.Store(row.ID)
				return true
			}
			o.beforeStartRecord = func(ctx context.Context, row record.OutboxRow) {
				gate := startGate.Load()
				if gate == nil {
					return
				}
				payload, err := record.DecodeOutboxPayload(row)
				start, ok := payload.(record.SuperviseRequest)
				if err != nil || !ok || !start.RetroWake {
					return
				}
				select {
				case gate.entered <- row.ID:
				case <-ctx.Done():
					return
				}
				select {
				case <-gate.release:
				case <-ctx.Done():
				}
			}
		},
		BeforeBoot: func(r *idleWakeRig) {
			issue := r.issue(name)
			st = openOutboxStore(t, r.pool)
			if protected != nil {
				protected.prepare(r, st, issue.key)
				for _, role := range []claim.Role{claim.RoleImplementer, claim.RoleReviewer, claim.RoleMerger, claim.RoleRetro} {
					r.agents.setPlan(issue.key, string(role), idleRigPlan{StayInTurn: true})
				}
				return
			}
			pull := dispatch.WorkflowPull{Repository: liveRepo, Number: idleRigPullNumber(issue.key), Head: idleRigHead(issue.key)}
			attempt = r.tasks.giveDefinition(ctx, st, issue.key, dispatch.WorkflowTask{
				ID: nativeRetroTask, BlockID: nativeRetroTask, Role: string(claim.RoleRetro), Type: "review", Agent: string(claim.RoleRetro),
				Repository: pull.Repository, PullRequest: pull.Number,
			}, &pull, 1)
		},
	}, seed)
	issue := rig.issue(name)
	stream, err := rig.js.Stream(ctx, "ENVOY_NOTIFICATIONS")
	if err != nil {
		t.Fatal(err)
	}
	r := &nativeRetroFindingRig{idleWakeRig: rig, st: st, issue: issue, stream: stream,
		client: dispatch.New(rig.cfg.DispatchURL, api.DaemonAPIVersion(), nil), runtime: &sandboxRuntime, startGate: &startGate, queuedStart: &queuedStart}
	if protected != nil {
		r.protected = protected
		r.client = protected.client
		r.issue.role = claim.RoleRetro
		protected.start(r)
		r.initialStarts = r.processStarts()
		return r
	}
	testwait.WithinPolling(t, 45*time.Second, testwait.Poll, "the generated retro's bound turn to start", func() bool {
		c := r.retroClaim()
		return c.State == supervise.StateWorking && c.Pending != nil && c.Pending.TaskLaunch != nil &&
			c.Pending.TaskLaunch.Task == nativeRetroTask && c.Pending.TaskLaunch.Attempt == attempt
	})
	r.retro = r.retroClaim()
	r.architect = rig.startArchitect(issue)
	r.original = rig.agents.role(r.architect.key, string(r.architect.role))
	held := rig.api.claim(rig.token(r.architect))
	if r.original.Session == "" || held.Session != r.original.Session {
		t.Fatalf("the original architect's process registered session %q and the daemon holds %q", r.original.Session, held.Session)
	}
	if r.retro.Session == "" || r.retro.Session == r.original.Session || r.token(r.issue) == r.token(r.architect) {
		t.Fatalf("retro and architect must have separate live sessions and role claims: retro %s/%s, architect %s/%s",
			r.token(r.issue), r.retro.Session, r.token(r.architect), r.original.Session)
	}
	r.initialStarts = r.processStarts()
	for _, role := range []idleRigIssue{r.architect, r.issue} {
		if got := r.initialStarts[idleRigKey(role.key, string(role.role))]; got != 1 {
			t.Fatalf("initial %s process starts = %d, want one", role.role, got)
		}
	}
	t.Logf("original architect session %s, retro session %s, launch %d", r.original.Session, r.retro.Session, r.retro.Pending.TaskLaunch.Launch)
	return r
}

func (r *nativeRetroFindingRig) token(issue idleRigIssue) claim.Token {
	if r.protected != nil && issue.role == claim.RoleRetro && issue.key == r.issue.key {
		return r.retro.Token
	}
	return r.idleWakeRig.token(issue)
}

func (r *nativeRetroFindingRig) retroClaim() supervise.Claim {
	r.t.Helper()
	c, found, err := r.st.ClaimOfProject(r.t.Context(), r.project, r.token(r.issue))
	if err != nil || !found {
		r.t.Fatalf("read the generated retro claim: found %t, %v", found, err)
	}
	return c
}

func (r *nativeRetroFindingRig) processStarts() map[string]int {
	r.agents.mu.Lock()
	defer r.agents.mu.Unlock()
	starts := make(map[string]int, len(r.agents.roles))
	for role, observations := range r.agents.roles {
		if n := len(observations.Registrations); n != 0 {
			starts[role] = n
		}
	}
	return starts
}

func (r *nativeRetroFindingRig) wantProcessStarts(architect int) map[string]int {
	starts := maps.Clone(r.initialStarts)
	starts[idleRigKey(r.architect.key, string(r.architect.role))] = architect
	return starts
}

func (r *nativeRetroFindingRig) requireProcessStarts(architect int) {
	r.t.Helper()
	if got, want := r.processStarts(), r.wantProcessStarts(architect); !maps.Equal(got, want) {
		r.t.Fatalf("role process starts = %v, want %v", got, want)
	}
}

func (r *nativeRetroFindingRig) awaitProcessGone(role string, locator runtime.Locator) runtime.Observation {
	r.t.Helper()
	if locator.Sandbox == nil {
		r.t.Fatalf("cannot observe the launcher exit of the %s without its recorded Sandbox locator", role)
	}
	witness := fmt.Sprintf("reports generation %d exited", locator.Sandbox.Generation)
	var observed runtime.Observation
	testwait.WithinPolling(r.t, 15*time.Second, testwait.Poll, "the runtime to confirm the "+role+" process exited", func() bool {
		var err error
		observed, err = r.runtime.Load().Probe(r.t.Context(), locator)
		if err != nil {
			r.t.Fatalf("probe the %s process: %v", role, err)
		}
		return observed.Kind == runtime.Gone && !observed.Displaced && strings.Contains(observed.Detail, witness)
	})
	r.t.Logf("runtime confirmed exit of %s: %s", role, observed.Detail)
	return observed
}

func (r *nativeRetroFindingRig) architectStopped() bool {
	c := r.api.claim(r.token(r.architect))
	return claimHeldIn(c, supervise.StateQueued, nil) && c.Session == r.original.Session && c.Locator == nil
}

func (r *nativeRetroFindingRig) beforeClose() nativeRetroFinding {
	r.t.Helper()
	r.stopArchitect()
	finding := r.keepFinding("Before Close, the retro found that an example is missing.", "retro-before-verified-close")
	r.awaitWakeAck(finding, finding.wake.Sequence)
	r.awaitFinding(finding)
	r.requireProcessStarts(2)
	return finding
}

func (r *nativeRetroFindingRig) stopArchitect() api.OperatorClaim {
	r.t.Helper()
	token := r.token(r.architect)
	held := r.api.claim(token)
	if held.Locator == nil || held.Session != r.original.Session {
		r.t.Fatalf("the original architect must be running before it exits: %+v", held)
	}
	registered := r.agents.role(r.architect.key, string(r.architect.role))
	exit := claim.ExitRequest{ClaimToken: token, SessionID: r.original.Session, Secret: registered.Secret,
		Generation: held.Generation, Reason: "the agent ended its session"}
	if status, body := r.api.request(http.MethodPost, "/legion/v1/claims/exit", exit, false); status != http.StatusNoContent {
		r.t.Fatalf("the architect's exit answered %d %s, want HTTP 204", status, body)
	}
	idleRigEventually(r.t, "the original architect stopped while the issue is open", r.architectStopped)
	return held
}

func (r *nativeRetroFindingRig) closeIssue(endedAt *time.Time) {
	r.t.Helper()
	ctx, key := r.t.Context(), r.issue.key
	start := r.retro.Pending.TaskLaunch
	var snapshot dispatch.WorkflowSnapshot
	testwait.WithinPolling(r.t, 15*time.Second, testwait.Poll, "Dispatch to show the original retrospective at Close", func() bool {
		var err error
		snapshot, err = r.client.WorkflowSnapshot(ctx, key)
		if err != nil {
			r.t.Fatal(err)
		}
		if !snapshot.Open || len(snapshot.Tasks) != 1 || len(snapshot.Attempts) != 1 || snapshot.Tasks[0].Key != nativeRetroTask ||
			snapshot.Attempts[0].ID != start.Attempt {
			r.t.Fatalf("before Close, Dispatch must hold the open issue and original retro attempt: %+v", snapshot)
		}
		attempt := snapshot.Attempts[0]
		launches := attempt.Launches
		if len(launches) != 1 || launches[0].Number != start.Launch || launches[0].Session != r.retro.Session {
			r.t.Fatalf("before Close, Dispatch must hold the single original retro launch in session %s; launches %+v", r.retro.Session, launches)
		}
		if endedAt == nil {
			if attempt.Report != nil || launches[0].EndedAt != nil || launches[0].Retired {
				r.t.Fatalf("before Close, the original retro must still be live and unreported: %+v", attempt)
			}
			return true
		}
		if attempt.Report == nil || attempt.Report.Status != report.Accepted ||
			!attempt.Report.ForLaunch(key, start.Attempt, start.Launch, r.retro.Session) {
			r.t.Fatalf("before Close, the original retro's accepted report must stand: %+v", attempt.Report)
		}
		launch := r.readRetroLaunch()
		return launch.ExecutionEndedAt != nil && launches[0].EndedAt != nil && launches[0].EndedAt.Equal(*launch.ExecutionEndedAt)
	})
	if len(snapshot.PullRequests) != 1 {
		r.t.Fatalf("the original deferred Close needs one pull request, got %+v", snapshot.PullRequests)
	}
	pull := &snapshot.PullRequests[0]
	pull.State, pull.Base, pull.Protected = "merged", "main", true
	pull.Merge = idleRigHead("merge of " + key)
	r.closedPull = *pull
	snapshot.Tasks[0].Role, snapshot.Tasks[0].Serves = string(claim.RoleRetro), new("default/build")
	r.closedAt = time.Now().UTC().Truncate(time.Microsecond)
	if endedAt != nil {
		if !endedAt.Before(r.closedAt) || !r.architectStopped() {
			r.t.Fatalf("the retro must have ended and the architect must be absent before verified Close: end %s, Close %s, architect stopped %t",
				endedAt, r.closedAt, r.architectStopped())
		}
	}
	revision, event, id := r.board.storeNextOf(key, func(seq int64) map[string]any {
		return map[string]any{
			"issue_key": key, "project": r.cfg.Project, "seq": seq, "type": "issue.closed", "notify": true, "created_at": r.closedAt,
			"actor": map[string]string{"kind": "session", "id": dispatch.DaemonSession(r.cfg.Project)},
			"payload": map[string]any{"key": key, "status": record.DoneStatus, "title": "An idle pod", "rank": "U",
				"labels": []string{"legion"}, "resolved_repo": liveRepo, "closed_at": r.closedAt,
				"close": map[string]string{"disposition": "verified", "request_id": uuid.NewString()}},
		}
	})
	snapshot.Status, snapshot.Open, snapshot.Revision = record.DoneStatus, false, revision
	r.board.showWorkflow(key, snapshot)
	r.board.show(key, record.DoneStatus)
	r.publish("notifications.dispatch.issue."+key+".issue.closed", "dispatch", id, string(event))
	testwait.WithinPolling(r.t, 30*time.Second, testwait.Poll, "verified Close to stop the architect", func() bool {
		root, err := store.ReadOnly(ctx, r.pool, "verified Close of the retro's issue", func(ctx context.Context, tx pgx.Tx) (*record.Issue, error) {
			return r.records.Issue(ctx, tx, key)
		})
		if err != nil {
			r.t.Fatal(err)
		}
		return root != nil && root.VerifiedClosedRoot() && root.ClosedOnChecksAt.Equal(r.closedAt) && r.architectStopped()
	})
	if endedAt == nil {
		r.requireLiveRetro()
	}
	r.t.Logf("daemon applied verified Close at %s while the original architect was absent", r.closedAt)
	r.closeRequests = len(r.board.closeRequestsOf(key))
}

func (r *nativeRetroFindingRig) requireLiveRetro() {
	r.t.Helper()
	survivor := r.retroClaim()
	if held, err := r.st.TaskProcessHeld(r.t.Context(), survivor); err != nil || !held || survivor.State != supervise.StateWorking ||
		survivor.Session != r.retro.Session || survivor.Generation != r.retro.Generation ||
		survivor.Pending == nil || survivor.Pending.ID != r.retro.Pending.ID {
		r.t.Fatalf("verified Close did not keep the retro's original bound turn: state %s, session %s, held %t, error %v",
			survivor.State, survivor.Session, held, err)
	}
}

func (r *nativeRetroFindingRig) exitRetro() {
	r.t.Helper()
	retro := r.retro
	process := r.agents.role(r.issue.key, string(r.issue.role))
	const reason = "the retro ended its session"
	exit := claim.ExitRequest{ClaimToken: r.token(r.issue), SessionID: retro.Session, Secret: process.Secret,
		Generation: retro.Generation, Reason: reason}
	if status, body := r.api.request(http.MethodPost, "/legion/v1/claims/exit", exit, false); status != http.StatusNoContent {
		r.t.Fatalf("the retro's exit answered %d %s, want HTTP 204", status, body)
	}
	idleRigEventually(r.t, "the retro's exit to be recorded on its claim", func() bool {
		ended := r.retroClaim()
		return ended.State == supervise.StateQueued && ended.Locator == nil && ended.Session == retro.Session &&
			ended.EndCause.Kind == supervise.EndVoluntaryExit && ended.EndCause.Generation == retro.Generation && ended.EndCause.Reason == reason
	})
}

func (r *nativeRetroFindingRig) reportAndExitRetro() time.Time {
	r.t.Helper()
	ctx := r.t.Context()
	launch := r.readRetroLaunch()
	if launch.ProcessLocator == nil || launch.EndedAt != nil {
		r.t.Fatalf("the report must name the original running retro launch: %+v", launch)
	}
	if r.protected != nil {
		r.protected.report(r, r.retro, report.Facts{Summary: "Recorded the retrospective's finding."})
	} else if _, none := r.tasks.reportTask(r.issue.key, claim.Role(nativeRetroTask)); none != "" {
		r.t.Fatal(none)
	}
	snapshot, err := r.client.WorkflowSnapshot(ctx, r.issue.key)
	attempt, found := taskAttemptOf(snapshot, launch.Attempt)
	if err != nil || !found || attempt.Report == nil || attempt.Report.Status != report.Accepted ||
		!attempt.Report.ForLaunch(r.issue.key, launch.Attempt, launch.Launch, r.retro.Session) {
		r.t.Fatalf("Dispatch must show the accepted report of the original retrospective launch: %+v, %t, %v", attempt.Report, found, err)
	}
	r.exitRetro()
	obs := r.awaitProcessGone("bound retrospective", *launch.ProcessLocator)
	if r.protected != nil && r.protected.legacyExit {
		idleRigEventually(r.t, "the old launcher to record the process's end without an exact reap time", func() bool {
			var observed bool
			err := r.pool.QueryRow(ctx, `select retro_exit_observed_at is not null and retro_exited_at is null
				from task_agent_launches where binding_id = $1`, launch.BindingID).Scan(&observed)
			if err != nil {
				r.t.Fatal(err)
			}
			return observed
		})
		return time.Time{}
	}
	if obs.ExitedAt.IsZero() {
		r.t.Fatal("the launcher supplied no exact exit time for the bound retrospective")
	}
	ended := r.awaitRetroLaunchEnd()
	if want := obs.ExitedAt.Truncate(time.Microsecond); !ended.Equal(want) {
		r.t.Fatalf("stored retrospective exit = %s; want launcher reap at %s, not observation at %s", ended, want, obs.At)
	}
	return ended
}

func (r *nativeRetroFindingRig) awaitRetroLaunchEnd() time.Time {
	r.t.Helper()
	var endedAt time.Time
	testwait.WithinPolling(r.t, 30*time.Second, testwait.Poll, "the original retro launch to record its end", func() bool {
		launch := r.readRetroLaunch()
		var exact *time.Time
		if err := r.pool.QueryRow(r.t.Context(), `select retro_exited_at from task_agent_launches
			where binding_id = $1 and process_generation = $2`, launch.BindingID, launch.ProcessGeneration).Scan(&exact); err != nil {
			r.t.Fatal(err)
		}
		if exact == nil || launch.ExecutionEndedAt == nil {
			return false
		}
		endedAt = *exact
		return true
	})
	r.t.Logf("the original retro launch %d for session %s recorded its exit at %s",
		r.retro.Pending.TaskLaunch.Launch, r.retro.Session, endedAt)
	return endedAt
}

func (r *nativeRetroFindingRig) readRetroLaunch() store.SavedTaskLaunch {
	r.t.Helper()
	retro := r.retro
	launch, err := r.st.ReadTaskLaunch(r.t.Context(), *retro.Pending.TaskLaunch, retro.Pending.TaskLaunchProof.TeamRun)
	if err != nil {
		r.t.Fatalf("read the original retro launch: %v", err)
	}
	if launch.TaskLaunchProof != retro.Pending.TaskLaunchProof || launch.Session != retro.Session ||
		launch.ProcessGeneration != retro.Generation {
		r.t.Fatalf("the original retro launch changed identity: %+v", launch)
	}
	return launch
}

func (r *nativeRetroFindingRig) keepFinding(text, key string) nativeRetroFinding {
	r.t.Helper()
	role := string(r.token(r.architect))
	r.awaitNoLiveRoleHolder(role)
	return r.captureFinding(text, role, func() string {
		status, body := r.listener.publish(map[string]any{
			"topic": notify.RoleTopicPrefix + role, "message": text, "source": "agent",
			"source_session": r.retro.Session, "idempotency_key": key,
		})
		var answer listenerwire.PublishResponse
		if err := json.Unmarshal([]byte(body), &answer); err != nil || status != http.StatusAccepted || !answer.Kept || answer.Duplicate || answer.EventID == "" {
			r.t.Fatalf("publish finding %q answered %d %s (%v), want a new kept message and its event ID", text, status, body, err)
		}
		return answer.EventID
	})
}

func (r *nativeRetroFindingRig) captureFinding(text, role string, publish func() string) nativeRetroFinding {
	r.t.Helper()
	ctx := r.t.Context()
	info, err := r.stream.Info(ctx)
	if err != nil {
		r.t.Fatal(err)
	}
	topic := notify.RoleTopicPrefix + role
	publishingAt := time.Now().UnixMilli()
	eventID := publish()
	answeredAt := time.Now().UnixMilli()
	finding := nativeRetroFinding{text: text, id: eventID}
	after := info.State.LastSeq + 1
	finding.kept = r.storedAfter(envoybustest.KeptRoleSubject(role), after, func(data []byte) bool {
		var item struct {
			idleRigEnvelope
			Topic         string `json:"topic"`
			Source        string `json:"source"`
			SourceSession string `json:"source_session"`
		}
		return json.Unmarshal(data, &item) == nil && item.EventID == eventID && item.Topic == topic &&
			item.Source == "agent" && item.SourceSession == r.retro.Session && item.text() == text
	})
	const wakeTopic = "notifications.legion.wake"
	finding.wake = r.storedAfter(wakeTopic, finding.kept.Sequence+1, func(data []byte) bool {
		var item struct {
			idleRigEnvelope
			Source string `json:"source"`
			Topic  string `json:"topic"`
		}
		var wake listenerwire.LegionWakeReport
		return json.Unmarshal(data, &item) == nil && item.EventID != "" && item.Source == "envoy" && item.Topic == wakeTopic &&
			json.Unmarshal([]byte(item.Payload), &wake) == nil && wake.Kept && wake.Kind == listenerwire.WakeKindRole &&
			wake.Role == role && wake.At >= publishingAt && wake.At <= answeredAt
	})
	r.t.Logf("listener kept finding %q, event %s, role notification %d, wake %d", text, finding.id, finding.kept.Sequence, finding.wake.Sequence)
	return finding
}

func (r *nativeRetroFindingRig) storedAfter(subject string, next uint64, match func([]byte) bool) *jetstream.RawStreamMsg {
	r.t.Helper()
	var found *jetstream.RawStreamMsg
	testwait.WithinPolling(r.t, 15*time.Second, testwait.Poll, "a matching stored message on "+subject, func() bool {
		message, err := r.stream.GetMsg(r.t.Context(), next, jetstream.WithGetMsgSubject(subject))
		if err != nil {
			return false
		}
		next = message.Sequence + 1
		if !match(message.Data) {
			return false
		}
		found = message
		return true
	})
	return found
}

func (r *nativeRetroFindingRig) awaitWakeAck(finding nativeRetroFinding, seq uint64) {
	r.t.Helper()
	testwait.WithinPolling(r.t, 15*time.Second, testwait.Poll, fmt.Sprintf("the daemon to acknowledge finding %s's wake at %d", finding.id, seq), func() bool {
		return wakeAcked(r.t.Context(), r.js, r.cfg.Project, seq)
	})
	r.t.Logf("daemon durable acknowledged finding %s's wake at %d", finding.id, seq)
}

func (r *nativeRetroFindingRig) awaitFinding(finding nativeRetroFinding) {
	r.t.Helper()
	if !testwait.Holds(15*time.Second, testwait.Poll, func() bool {
		return idleRigCount(r.agents.messages(r.architect.key, string(r.architect.role)), finding.text) > 0
	}) {
		r.failFindingStart(finding, 0)
	}
	r.requireFindingOnce(finding)
}

func (r *nativeRetroFindingRig) failFindingStart(finding nativeRetroFinding, id int64) {
	r.t.Helper()
	var rows []string
	err := r.pool.QueryRow(r.t.Context(), `select coalesce(array_agg(
		format('%s %s due=%s lease=%s', id, kind, next_at, lease_until) order by id), '{}')
		from outbox where issue = $1 and ((kind = 'supervise' and payload->>'wakeKind' = 'role_message')
			or (kind = any($2) and lease_until > now()))`, r.issue.key, record.LaneKinds(record.LaneLifecycle)).Scan(&rows)
	c, _, claimErr := r.st.ClaimOfProject(r.t.Context(), r.project, r.token(r.architect))
	r.t.Fatalf("architect %s did not receive event %s after its wake was acknowledged; expected start %d, recorded start %d, generation %d, state %s, rows %v (reads %v, %v)",
		r.original.Session, finding.id, id, c.LastStartRow, c.Generation, c.State, rows, err, claimErr)
}

func (r *nativeRetroFindingRig) requireFindingOnce(finding nativeRetroFinding) {
	r.t.Helper()
	messages := r.agents.messages(r.architect.key, string(r.architect.role))
	var receipts []idleRigMessage
	for _, message := range messages {
		if message.ID == finding.id || message.Text == finding.text {
			receipts = append(receipts, message)
		}
	}
	if len(receipts) != 1 || receipts[0].ID != finding.id || receipts[0].Text != finding.text || receipts[0].Session != r.original.Session {
		r.t.Fatalf("finding %s (%q) has receipts %+v, want exactly one with that event ID and text in original architect session %s",
			finding.id, finding.text, receipts, r.original.Session)
	}
	r.t.Logf("architect receipt event %s, session %s, count %d", finding.id, receipts[0].Session, len(receipts))
}

func (r *nativeRetroFindingRig) replayFindings(before, after nativeRetroFinding) {
	r.t.Helper()
	r.requireProcessStarts(3)
	if before.id == after.id || before.text == after.text {
		r.t.Fatalf("the pre-Close control and late finding have the same identity: %s %q, %s %q", before.id, before.text, after.id, after.text)
	}
	var lastReplay uint64
	for _, finding := range []nativeRetroFinding{before, after} {
		lastReplay = r.replay(finding.kept)
		r.awaitListenerAck(lastReplay)
		r.awaitWakeAck(finding, r.replay(finding.wake))
	}
	r.requireProcessStarts(3)
	role := string(r.token(r.architect))
	lookup := notify.New(r.listener.url, "")
	holder, err := lookup.RoleHolder(r.t.Context(), role)
	if err != nil || holder.Session != r.original.Session || holder.State != notify.StateLive {
		r.t.Fatalf("listener holder of %s after replay = %+v, %v, want live original architect %s", role, holder, err, r.original.Session)
	}
	status, body := r.listener.call("/v1/roles/set", map[string]any{"role": role, "session_id": r.original.Session})
	if status != http.StatusOK {
		r.t.Fatalf("refresh the live architect's existing role claim: %d %s", status, body)
	}
	testwait.WithinPolling(r.t, 15*time.Second, testwait.Poll, "the listener to finish the replayed kept role notifications", func() bool {
		message, err := r.stream.GetLastMsgForSubject(r.t.Context(), envoybustest.KeptRoleCursorSubject(role))
		var cursor envoybustest.KeptRoleCursor
		return err == nil && json.Unmarshal(message.Data, &cursor) == nil && cursor.Kept >= lastReplay &&
			cursor.Claiming == 0 && cursor.ForwardUnconfirmed == 0 && len(cursor.Gaps) == 0
	})
	r.t.Logf("listener persisted the kept-role cursor through replay %d", lastReplay)
	fence := fmt.Sprintf("direct message after finding replay at %d", lastReplay)
	status, body = r.listener.send(map[string]any{
		"target_session": r.original.Session, "message": fence, "source": "agent",
		"source_session": idleRigSender, "idempotency_key": fence,
	})
	var answer listenerwire.SendResponse
	if err := json.Unmarshal([]byte(body), &answer); err != nil || status != http.StatusOK || answer.EventID == "" {
		r.t.Fatalf("send the later direct message to architect %s: %d %s (%v)", r.original.Session, status, body, err)
	}
	marker := nativeRetroFinding{text: fence, id: answer.EventID}
	r.awaitFinding(marker)
	r.requireFindingOnce(before)
	r.requireFindingOnce(after)
	for _, message := range r.agents.messages(r.issue.key, string(r.issue.role)) {
		if message.ID == before.id || message.Text == before.text || message.ID == after.id || message.Text == after.text {
			r.t.Fatalf("the retrospective received a finding it sent to the architect: %+v", message)
		}
	}
	r.requireOneCloseAndRetro()
}

func (r *nativeRetroFindingRig) requireOneCloseAndRetro() {
	r.t.Helper()
	ctx, key := r.t.Context(), r.issue.key
	root, err := store.ReadOnly(ctx, r.pool, "read the original verified close after finding replay", func(ctx context.Context, tx pgx.Tx) (*record.Issue, error) {
		return r.records.Issue(ctx, tx, key)
	})
	if err != nil || root == nil || !root.VerifiedClosedRoot() || !root.ClosedOnChecksAt.Equal(r.closedAt) {
		r.t.Fatalf("finding delivery and replay did not leave the original verified close at %s: %+v, %v", r.closedAt, root, err)
	}
	if n := len(r.board.closeRequestsOf(key)); n != r.closeRequests {
		r.t.Fatalf("finding delivery or replay requested another close: %d requests, %d on initial close", n, r.closeRequests)
	}
	start := r.retro.Pending.TaskLaunch
	launches, err := r.st.TaskLaunches(ctx, key, start.Task)
	if err != nil || len(launches) != 1 || launches[0].TaskLaunch != *start || launches[0].Session != r.retro.Session {
		r.t.Fatalf("finding delivery or replay changed the original retrospective launch: %+v, %v", launches, err)
	}
	snapshot, err := r.client.WorkflowSnapshot(ctx, key)
	if err != nil || len(snapshot.PullRequests) != 1 || !reflect.DeepEqual(snapshot.PullRequests[0], r.closedPull) {
		r.t.Fatalf("finding delivery or replay changed the single protected merge: %+v, %v", snapshot.PullRequests, err)
	}
	r.requireProcessStarts(3)
}

func (r *nativeRetroFindingRig) holdFindingStarts() {
	r.t.Helper()
	r.queuedStart.row.Store(0)
	r.queuedStart.held.Store(true)
}

const findingStartRows = ` where issue = $1 and kind = 'supervise' and payload->>'op' = 'start'
	and payload->>'wakeKind' = 'role_message' and payload->>'role' = 'architect'`

func (r *nativeRetroFindingRig) requireQueuedFindingStarts(want int) {
	r.t.Helper()
	var got int
	if err := r.pool.QueryRow(r.t.Context(), `select count(*) from outbox`+findingStartRows, r.issue.key).Scan(&got); err != nil || got != want {
		r.t.Fatalf("after acknowledging a role wake, the architect has %d finding starts queued, want %d: %v", got, want, err)
	}
}

func (r *nativeRetroFindingRig) releaseFindingStarts() int64 {
	r.t.Helper()
	testwait.WithinPolling(r.t, 15*time.Second, testwait.Poll, "the lifecycle lane to see the held finding start", func() bool {
		return r.queuedStart.row.Load() != 0
	})
	id := r.queuedStart.row.Load()
	r.queuedStart.held.Store(false)
	r.t.Logf("released finding start row %d from the outbox test hold", id)
	return id
}

func (r *nativeRetroFindingRig) requireStopWinsOverLateFinding() {
	r.t.Helper()
	r.stopRole(r.architect)
	held, found, err := r.st.ClaimOfProject(r.t.Context(), r.project, r.token(r.architect))
	if err != nil || !found || !held.StopHolds() {
		r.t.Fatalf("the operator's stop did not persist: %+v, %t, %v", held, found, err)
	}
	r.holdFindingStarts()
	finding := r.keepFinding("The retrospective found this while the operator's stop held.", "retro-after-operator-stop")
	r.awaitWakeAck(finding, finding.wake.Sequence)
	r.requireQueuedFindingStarts(0)
	r.requireProcessStarts(3)
	r.requireLiveRetro()
}

func (r *nativeRetroFindingRig) requireExpiryEndsArchitect(endedAt time.Time) {
	r.t.Helper()
	architect := r.api.claim(r.token(r.architect))
	if architect.Locator == nil || architect.Session != r.original.Session {
		r.t.Fatalf("the receipt window's architect must be live before expiry: %+v", architect)
	}
	testwait.WithinPolling(r.t, 15*time.Second, testwait.Poll, "the architect-only expiry to be scheduled for the observed exit", func() bool {
		var due time.Time
		err := r.pool.QueryRow(r.t.Context(), `select min(next_at) from outbox where issue = $1
			and kind = 'linger_close' and payload ? 'retroCloseAt' having count(*) > 0`, r.issue.key).Scan(&due)
		if err == pgx.ErrNoRows {
			return false
		}
		if err != nil || !due.Equal(endedAt.Add(time.Hour)) {
			r.t.Fatalf("the retro expiry is due at %s, want one hour after the observed end %s: %v", due, endedAt, err)
		}
		return true
	})
	r.clock.(*nativeRetroFindingClock).advance.Store(int64(time.Hour))
	r.awaitProcessGone("original architect after the finding window", *architect.Locator)
	idleRigEventually(r.t, "the architect expiry to leave the original session stopped", r.architectStopped)
}

func (r *nativeRetroFindingRig) requireIdleViewHoldsOnlyItsRetro() {
	r.t.Helper()
	ctx := r.t.Context()
	other := strings.ToUpper(r.project) + "-999"
	if _, err := r.pool.Exec(ctx, `insert into issues
		(key, tree, project, title, phase, generation, status, dispatch_status, rank, last_dispatch_seq, closed_on_checks_at)
		values ($1, $1, $2, 'Another verified close', 'done', 1, 'done', 'done', 'U', 2, $3)`,
		other, r.project, r.closedAt); err != nil {
		r.t.Fatalf("make an independent closed root without a retrospective: %v", err)
	}
	for _, arm := range []struct {
		issue string
		holds bool
	}{{r.issue.key, true}, {other, false}} {
		read := false
		_, err := r.st.ReleaseIdleIssue(ctx, r.project, arm.issue, time.Now(), func(view pods.IdleView) (store.IdleReleaseMark, error) {
			read = true
			if !view.Found || view.Issue != arm.issue || view.Tree != arm.issue || view.RetroHolds != arm.holds {
				return store.IdleReleaseMark{}, fmt.Errorf("idle view for %s = %+v, want its own root with retro hold %t", arm.issue, view, arm.holds)
			}
			return store.IdleReleaseMark{}, nil
		}, nil)
		if err != nil || !read {
			r.t.Fatalf("read the idle release inputs of %s: %v (got view: %t)", arm.issue, err, read)
		}
	}
}

func (r *nativeRetroFindingRig) requireWakeWindow(endedAt time.Time) {
	r.t.Helper()
	ctx := r.t.Context()
	for _, arm := range []struct {
		at   time.Time
		want bool
	}{
		{endedAt.Add(time.Hour - time.Microsecond), true},
		{endedAt.Add(time.Hour), false},
	} {
		got, err := store.ReadOnly(ctx, r.pool, "read the retained retro's wake window", func(ctx context.Context, tx pgx.Tx) (bool, error) {
			binding, pending, err := record.NativeRetroWakeStatus(ctx, tx, r.issue.key, arm.at, r.closedAt, "", record.NativeRetroPublication{})
			return binding != "" && !pending, err
		})
		if err != nil || got != arm.want {
			r.t.Fatalf("root takes a retro wake %s after the launch ended: got %t, %v; want %t", arm.at.Sub(endedAt), got, err, arm.want)
		}
	}
}

func (r *nativeRetroFindingRig) replay(original *jetstream.RawStreamMsg) uint64 {
	r.t.Helper()
	ctx := r.t.Context()
	header := make(nats.Header, len(original.Header)+1)
	maps.Copy(header, original.Header)
	header.Set(jetstream.MsgIDHeader, uuid.NewString())
	ack, err := r.js.PublishMsg(ctx, &nats.Msg{Subject: original.Subject, Header: header, Data: original.Data})
	if err != nil || ack.Duplicate || ack.Sequence <= original.Sequence {
		r.t.Fatalf("replay %s sequence %d at a new JetStream sequence: %+v, %v", original.Subject, original.Sequence, ack, err)
	}
	stored, err := r.stream.GetMsg(ctx, ack.Sequence)
	if err != nil || stored.Subject != original.Subject || stored.Sequence != ack.Sequence ||
		!bytes.Equal(stored.Data, original.Data) || !reflect.DeepEqual(stored.Header, header) {
		r.t.Fatalf("replay at sequence %d differs from %s sequence %d in subject, message bytes or non-transport headers: %v",
			ack.Sequence, original.Subject, original.Sequence, err)
	}
	r.t.Logf("replayed %s at JetStream sequence %d from %d with identical envelope", stored.Subject, stored.Sequence, original.Sequence)
	return stored.Sequence
}

func (r *nativeRetroFindingRig) awaitListenerAck(seq uint64) {
	r.t.Helper()
	name := envoybustest.ListenerDurable("idlerig")
	consumer, err := r.stream.PushConsumer(r.t.Context(), name)
	if err != nil {
		r.t.Fatal(err)
	}
	testwait.WithinPolling(r.t, 15*time.Second, testwait.Poll, fmt.Sprintf("listener durable %s to acknowledge kept replay at %d", name, seq), func() bool {
		info, err := consumer.Info(r.t.Context())
		if err != nil || info.AckFloor.Stream < seq {
			return false
		}
		for line := range strings.SplitSeq(r.listener.log(), "\n") {
			var event struct {
				Event   string `json:"event"`
				Durable string `json:"durable"`
				Seq     uint64 `json:"stream_seq"`
				Outcome string `json:"outcome"`
			}
			if json.Unmarshal([]byte(line), &event) == nil && event.Event == "envoy.durable_ack" &&
				event.Durable == name && event.Seq == seq && event.Outcome == "ack" {
				return true
			}
		}
		return false
	})
	r.t.Logf("listener durable %s acknowledged kept replay at %d", name, seq)
}
