package api

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/platform/pg"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

// The drain is what a process on an older plugin contract is served while its automatic refresh
// is held for the work it reported (supervise.ReplacementHold): its activity report, through the
// claim's machine (supervise.RequestActivity), its ready, and its re-registration. Every other
// route keeps the stale-caller refusal it gives today.

// staleRefusalMessage is the message of the line every stale-caller refusal writes
// (logStaleRefusal).
const staleRefusalMessage = "api: refused a call from a process on another plugin contract"

// staleRefusalLine is that line's message as a JSON log writes it (newStaleHarness's log).
const staleRefusalLine = `"msg":"` + staleRefusalMessage + `"`

// newDrainHarness is newHarness whose machines read each launch's activity report from the store
// (supervise.Deps.ClaimActivity) and write a stale claim's report through it
// (supervise.Deps.PutClaimActivity), as the daemon wires both to its store. A machine takes its
// deps when it is made, so both are set before any claim is. Its server is newHarness's: it records
// a current claim's report in that store too (Options.ClaimActivity), can relaunch a stale claim
// (Options.PluginRelaunchable), and logs text into the harness's serverLog.
func newDrainHarness(t *testing.T) *harness {
	t.Helper()
	h := newHarness(t)
	h.supervisor.deps.ClaimActivity = h.store.ClaimActivity
	h.supervisor.deps.PutClaimActivity = h.store.PutClaimActivity
	return h
}

// staleIdleWorker is the implementer of the issue it seeds, as the drain meets it: registered on
// this daemon's contract, its task's turn run and ended (newLiveClaim, endTurn), and then found on
// the contract below this daemon's (makeStale), live, holding its capability, idle and in no
// update round.
func staleIdleWorker(t *testing.T, h *harness) liveClaim {
	t.Helper()
	seedIssueAt(t, h, "LEGION-208", phase.Implementing)
	worker := newLiveClaim(t, h, "LEGION-208", claim.RoleImplementer)
	endTurn(t, h, worker.token)
	h.makeStale(t, worker.token, worker.session, worker.secret, DaemonAPIVersion()-1)
	if c := h.stored(worker.token); c.State != supervise.StateIdle || c.UpdateRound != "" || c.PluginContract != DaemonAPIVersion()-1 {
		t.Fatalf("the stale worker is %s in round %q on contract %d, want it idle in no round on contract %d",
			c.State, c.UpdateRound, c.PluginContract, DaemonAPIVersion()-1)
	}
	return worker
}

// reportOver posts activity for c over the activity route with secret, as its plugin does.
func (c liveClaim) reportOver(secret string, activity claim.SessionActivity) *httptest.ResponseRecorder {
	return c.h.request(http.MethodPost, "/legion/v1/claims/activity", claim.ActivityRequest{
		ClaimToken: c.token, SessionID: c.session, Secret: secret, Activity: activity,
	}, nil)
}

// runningJob is a report that an async job of the session's own runs, read at the given time.
func runningJob(at time.Time) claim.SessionActivity {
	return claim.SessionActivity{At: at.UTC().Truncate(time.Microsecond),
		BackgroundWork: claim.BackgroundWork{Running: true, Kinds: []string{"async-job"}}}
}

// rowReads holds the report token's row holds at generation to want, as the store answers it.
func rowReads(t *testing.T, h *harness, token claim.Token, generation uint64, want claim.SessionActivity, when string) {
	t.Helper()
	report, held, err := h.store.ClaimActivity(context.Background(), token, generation)
	if err != nil || !held || !report.At.Equal(want.At) || report.Background != want.BackgroundWork.Running ||
		!slices.Equal(report.Kinds, want.BackgroundWork.KnownKinds()) {
		t.Errorf("%s the row of %s at generation %d holds %+v (held %t, %v), want the report read at %s, running %t, kinds %v",
			when, token, generation, report, held, err, want.At, want.BackgroundWork.Running, want.BackgroundWork.KnownKinds())
	}
}

// An old plugin whose refresh is held for the work its process reported keeps every call it makes
// between turns: its activity report is answered 204 and recorded on the claim's row, its ready
// is answered 204, its re-registration through the registration route is answered 200 with a
// secret, and the boot ready that follows that registration is answered 204. A 4xx answer to the
// boot's registration or ready stops the plugin's process (pi-shared's bootLegionClaim), and
// with it the work the hold keeps, so no answer here is the stale refusal or a 409, and the daemon
// writes no stale refusal line. The re-registration relaunches nothing: the work still runs.
//
// The report of running work raises nothing, since that work holds the refresh. A later report
// that nothing runs any more raises exactly one refresh of the claim, with the trigger
// `activity`, before its 204, so the owed refresh is raised now rather than at the next sweep.
func TestAStaleClaimsReadyActivityAndReregistrationAreServedWhileItsRefreshIsHeld(t *testing.T) {
	h := newDrainHarness(t)
	worker := staleIdleWorker(t, h)
	stale := DaemonAPIVersion() - 1
	refusal := claim.StalePluginContract(stale, DaemonAPIVersion()).Message
	generation := h.stored(worker.token).Generation
	resumes := len(h.runtime.CallsOf("Resume"))
	served := func(what string, recorder *httptest.ResponseRecorder, status int) bool {
		t.Helper()
		if recorder.Code != status || strings.Contains(recorder.Body.String(), refusal) {
			t.Errorf("%s = %d %s, want %d and no stale refusal: the refresh of this claim is held for the work its process reported, so the call is served",
				what, recorder.Code, recorder.Body, status)
			return false
		}
		return true
	}

	running := runningJob(time.Now().Add(-time.Minute))
	if served("the activity report naming a running async job", worker.reportOver(worker.secret, running), http.StatusNoContent) {
		rowReads(t, h, worker.token, generation, running, "after the report of the running job")
	}
	if raises := *h.raised; len(raises) != 0 {
		t.Errorf("the report of running work raised %+v, want nothing: that work holds the refresh", raises)
	}

	served("the ready", h.request(http.MethodPost, "/legion/v1/claims/ready", claim.ReadyRequest{
		ClaimToken: worker.token, SessionID: worker.session, Secret: worker.secret, Generation: generation,
	}, nil), http.StatusNoContent)

	registration := h.request(http.MethodPost, "/legion/v1/claims/register", claim.RegisterRequest{
		BootToken: h.bootToken(worker.token), SessionID: worker.session, OmpSessionFile: "/sessions/" + worker.session + ".jsonl",
		AgentID: "agent-" + worker.session, PluginContract: stale,
	}, nil)
	if served("the re-registration", registration, http.StatusOK) {
		var registered claim.RegisterResponse
		decodeInto(t, registration, &registered)
		if registered.Secret == "" || registered.Generation != generation {
			t.Errorf("the re-registration answered %+v, want a secret for generation %d", registered, generation)
		}
		served("the boot ready after the accepted re-registration", h.request(http.MethodPost, "/legion/v1/claims/ready", claim.ReadyRequest{
			ClaimToken: worker.token, SessionID: worker.session, Secret: registered.Secret, Generation: generation,
		}, nil), http.StatusNoContent)

		settled := claim.SessionActivity{At: time.Now().UTC().Truncate(time.Microsecond)}
		if served("the report that nothing runs any more", worker.reportOver(registered.Secret, settled), http.StatusNoContent) {
			rowReads(t, h, worker.token, generation, settled, "after the report that nothing runs")
		}
		raises := *h.raised
		if want := []raisedRefresh{{token: worker.token, trigger: "activity"}}; !slices.Equal(raises, want) {
			t.Errorf("the settled report of an idle stale claim raised %+v, want exactly %+v", raises, want)
		}
	}

	if c := h.stored(worker.token); c.Generation != generation {
		t.Errorf("the claim moved to generation %d, want %d: no call of the drain relaunches the process its work runs in", c.Generation, generation)
	}
	if got := len(h.runtime.CallsOf("Resume")); got != resumes {
		t.Errorf("the runtime was asked for %d resumes, want %d: no call of the drain relaunches the process", got, resumes)
	}
	if lines := h.serverLog.lines(`msg="` + staleRefusalMessage + `"`); len(lines) != 0 {
		t.Errorf("the daemon wrote the stale refusal line %d times, want none: %q", len(lines), lines)
	}
}

// The settled report of a stale claim in a turn raises its refresh too, as the one in no turn
// does: the route reads nothing of the claim's turn after the machine's decision, and the machine
// holds the refresh it is posted for that turn's end (supervise's holdStaleRelaunch). The report
// of running work in the same turn raises nothing. Neither report takes the claim out of its turn
// or relaunches its process.
func TestASettledReportOfAStaleClaimInATurnRaisesItsRefreshToo(t *testing.T) {
	h := newDrainHarness(t)
	seedIssueAt(t, h, "LEGION-208", phase.Implementing)
	// newLiveClaim delivers the run's task and starts its turn through the machine.
	worker := newLiveClaim(t, h, "LEGION-208", claim.RoleImplementer)
	h.makeStale(t, worker.token, worker.session, worker.secret, DaemonAPIVersion()-1)
	c := h.stored(worker.token)
	if c.State != supervise.StateWorking || c.UpdateRound != "" || c.PluginContract != DaemonAPIVersion()-1 {
		t.Fatalf("the stale worker is %s in round %q on contract %d, want it in a turn in no round on contract %d",
			c.State, c.UpdateRound, c.PluginContract, DaemonAPIVersion()-1)
	}
	resumes := len(h.runtime.CallsOf("Resume"))

	running := runningJob(time.Now().Add(-time.Minute))
	if recorder := worker.reportOver(worker.secret, running); recorder.Code != http.StatusNoContent {
		t.Fatalf("the report of a running job in the turn = %d %s, want 204", recorder.Code, recorder.Body)
	}
	if raises := *h.raised; len(raises) != 0 {
		t.Errorf("the report of running work in the turn raised %+v, want nothing: that work holds the refresh", raises)
	}

	settled := claim.SessionActivity{At: time.Now().UTC().Truncate(time.Microsecond)}
	if recorder := worker.reportOver(worker.secret, settled); recorder.Code != http.StatusNoContent {
		t.Fatalf("the report that nothing runs, sent in the turn = %d %s, want 204", recorder.Code, recorder.Body)
	}
	rowReads(t, h, worker.token, c.Generation, settled, "after the report that nothing runs, sent in the turn")
	if raises, want := *h.raised, []raisedRefresh{{token: worker.token, trigger: "activity"}}; !slices.Equal(raises, want) {
		t.Errorf("the settled report of a stale claim in a turn raised %+v, want exactly %+v", raises, want)
	}
	if after := h.stored(worker.token); after.State != supervise.StateWorking || after.Generation != c.Generation {
		t.Errorf("the claim is %s at generation %d after the reports, want it still in its turn at generation %d",
			after.State, after.Generation, c.Generation)
	}
	if got := len(h.runtime.CallsOf("Resume")); got != resumes {
		t.Errorf("the runtime was asked for %d resumes, want %d: a report relaunches nothing", got, resumes)
	}
}

// A stale claim's activity report keeps the fences every report has, and one it gains: a wrong
// secret and a session other than the claim's are refused 403 claim.InvalidSecret and write
// nothing; a body the route cannot decode is refused 400 naming the field, as anyone's is, and
// not the stale refusal; a report dated ahead of the daemon is written at its receipt; a report
// older than the one the row holds is answered 204 and changes nothing; a report of the same
// instant as the one the row holds is written, the last arrival winning as it does for any
// claim; and a report sent with the secret of the launch the claim has left is refused 403 and
// writes nothing onto the launch that replaced it. That old secret fails the route's own secret
// check first (authenticated), since the claim holds the new launch's capability by then; the
// machine's fence of a report by its generation and its session, which the route's check cannot
// reach, has its own test (supervise's
// TestTheMachineFencesAnActivityReportByItsLaunchAndItsSession).
func TestAStaleClaimsActivityKeepsItsFences(t *testing.T) {
	ctx := context.Background()
	h := newDrainHarness(t)
	worker := staleIdleWorker(t, h)
	stale := DaemonAPIVersion() - 1
	generation := h.stored(worker.token).Generation
	running := runningJob(time.Now().Add(-time.Hour))
	if known, err := h.store.PutClaimActivity(ctx, worker.token, generation, running); err != nil || !known {
		t.Fatalf("record the running job of the stale worker = %t, %v", known, err)
	}
	settledAt := func(at time.Time) claim.SessionActivity {
		return claim.SessionActivity{At: at.UTC().Truncate(time.Microsecond)}
	}

	t.Run("a wrong secret", func(t *testing.T) {
		wantRefusal(t, worker.reportOver("not-the-secret", settledAt(time.Now())), http.StatusForbidden, claim.InvalidSecret.Message)
		rowReads(t, h, worker.token, generation, running, "after the report with a wrong secret")
	})
	t.Run("another session", func(t *testing.T) {
		recorder := h.request(http.MethodPost, "/legion/v1/claims/activity", claim.ActivityRequest{
			ClaimToken: worker.token, SessionID: "ses_another", Secret: worker.secret, Activity: settledAt(time.Now()),
		}, nil)
		wantRefusal(t, recorder, http.StatusForbidden, claim.InvalidSecret.Message)
		rowReads(t, h, worker.token, generation, running, "after the report of another session")
	})
	t.Run("a malformed body", func(t *testing.T) {
		body := fmt.Sprintf(`{"claimToken":%q,"sessionId":%q,"secret":%q,"activity":{"at":%q},"unread":true}`,
			worker.token, worker.session, worker.secret, time.Now().UTC().Format(time.RFC3339Nano))
		wantRefusal(t, h.request(http.MethodPost, "/legion/v1/claims/activity", body, nil), http.StatusBadRequest,
			`invalid request body: json: unknown field "unread"`)
		rowReads(t, h, worker.token, generation, running, "after the malformed report")
	})
	t.Run("an older report", func(t *testing.T) {
		recorder := worker.reportOver(worker.secret, settledAt(running.At.Add(-time.Minute)))
		if recorder.Code != http.StatusNoContent {
			t.Fatalf("a report older than the row's = %d %s, want 204", recorder.Code, recorder.Body)
		}
		rowReads(t, h, worker.token, generation, running, "after the older report")
	})
	t.Run("a report of the same instant", func(t *testing.T) {
		same := settledAt(running.At)
		recorder := worker.reportOver(worker.secret, same)
		if recorder.Code != http.StatusNoContent {
			t.Fatalf("a report of the row's own instant = %d %s, want 204", recorder.Code, recorder.Body)
		}
		rowReads(t, h, worker.token, generation, same, "after the report of the same instant")
	})
	t.Run("a report dated ahead of the daemon", func(t *testing.T) {
		before := time.Now().UTC()
		ahead := runningJob(before.Add(2 * time.Hour))
		recorder := worker.reportOver(worker.secret, ahead)
		after := time.Now().UTC()
		if recorder.Code != http.StatusNoContent {
			t.Fatalf("a report dated ahead of the daemon = %d %s, want 204", recorder.Code, recorder.Body)
		}
		report, held, err := h.store.ClaimActivity(ctx, worker.token, generation)
		if err != nil || !held || report.At.Before(before.Truncate(time.Microsecond)) || report.At.After(after) || !report.Background {
			t.Fatalf("a report dated %s was stored as %+v (held %t, %v), want it written at its receipt, between %s and %s",
				ahead.At, report, held, err, before, after)
		}
	})
	t.Run("a secret of the launch the claim has left", func(t *testing.T) {
		left := worker.secret
		boot := h.relaunch(worker.token)
		next := h.registerContract(boot, worker.session, DaemonAPIVersion(), true)
		h.makeStale(t, worker.token, worker.session, next.Secret, stale)
		current := h.stored(worker.token).Generation
		if current == generation {
			t.Fatalf("the claim is still at generation %d after its relaunch", generation)
		}
		job := runningJob(time.Now().Add(-time.Minute))
		if known, err := h.store.PutClaimActivity(ctx, worker.token, current, job); err != nil || !known {
			t.Fatalf("record the running job of the replacing launch = %t, %v", known, err)
		}
		wantRefusal(t, worker.reportOver(left, settledAt(time.Now())), http.StatusForbidden, claim.InvalidSecret.Message)
		rowReads(t, h, worker.token, current, job, "after the report sent with the left launch's secret")
	})
}

// A failed read of whether a stale claim's launch installs a plugin sends its report to the
// claim's machine all the same, so the report keeps the machine's session fence: a report from
// another session is refused and leaves the running work as it was. The claim's own report that
// nothing runs is written, and raises no refresh, since a read that failed decides nothing.
func TestAFailedInstallReadKeepsActivityFencedAndRaisesNothing(t *testing.T) {
	h := newDrainHarness(t)
	worker := staleIdleWorker(t, h)
	generation := h.stored(worker.token).Generation
	running := runningJob(time.Now().Add(-time.Hour))
	if known, err := h.store.PutClaimActivity(t.Context(), worker.token, generation, running); err != nil || !known {
		t.Fatalf("record the stale worker's running work = %t, %v", known, err)
	}
	var raised []claim.Token
	h.handler = NewServer("127.0.0.1", 8437, Options{
		Steps:      config.DesignGateRootIssues.Steps(),
		Supervisor: h.supervisor, BootTokens: h.tokens, Project: testProject, OperatorToken: testOperatorToken,
		Controller: h.store, Pool: h.store.Pool(), Record: record.NewStore(), Releaser: h.runtime, Trees: h.store,
		PromptAgents: testPromptAgents, PluginRelaunchable: true, ClaimActivity: h.store,
		NoPluginInstall: func(context.Context, supervise.Claim) (bool, error) {
			return false, errors.New("the issue's plan could not be read")
		},
		RaiseStaleRefresh: func(_ context.Context, token claim.Token, _ string) { raised = append(raised, token) },
		State:             fakeSource{}, StateTransactions: &fakeStateTransactions{tx: &fakeTx{}},
		Log: slog.New(slog.NewTextHandler(io.Discard, nil)),
	}).Handler

	settled := claim.SessionActivity{At: time.Now().UTC().Truncate(time.Microsecond)}
	answer := h.request(http.MethodPost, "/legion/v1/claims/activity", claim.ActivityRequest{
		ClaimToken: worker.token, SessionID: "ses_another", Secret: worker.secret, Activity: settled,
	}, nil)
	wantRefusal(t, answer, http.StatusForbidden, claim.InvalidSecret.Message)
	rowReads(t, h, worker.token, generation, running, "after another session's report while the plan read fails")

	answer = worker.reportOver(worker.secret, settled)
	if answer.Code != http.StatusNoContent {
		t.Fatalf("the claim's own report while the plan read fails = %d %s, want 204", answer.Code, answer.Body)
	}
	rowReads(t, h, worker.token, generation, settled, "after the claim's own report while the plan read fails")
	if len(raised) != 0 {
		t.Fatalf("the settled report raised the refresh of %v while the plan read failed, want nothing raised", raised)
	}
}

// staleCredentialRow is one route of the table, as the walk below sends it an idle stale claim's
// request: why the walk sends it nothing, or the authenticated request it sends and the shape of
// the stale refusal the route gives today.
type staleCredentialRow struct {
	// skip is why the route is not walked; "" walks it.
	skip string
	// body is the request, authenticated by the stale claim's secret or by a grant minted while
	// the claim was current, and otherwise valid, so the stale check is what answers it.
	body any
	// coded is a refusal of the credential and workflow routes' shape, Failure{Code:
	// STALE_PLUGIN_CONTRACT}; false is the claim routes' sentence alone (refuseIfStaleClaim).
	coded bool
}

// Every route of the API's table refuses an idle stale claim's call, but for
// the routes skipped by name here: the drain (claims/register, claims/ready and claims/activity),
// claims/ready-for-update, which no stale refusal guards by design (api/update.go: the update
// round serves a stale claim), children/park, which answers 410 to every caller
// (removedChildRoute), the state reads, which admit a claim's credential with no stale rule
// (stateReader), and the routes no claim credential authenticates. A route that is neither
// skipped nor refusing fails by name, and so does a route added to the table later that has no
// row here. The secret form of claims/turn-outcome is the one walked; its boot-token form names a
// launch's boot token, which no stale claim's secret is.
func TestEveryRouteButTheDrainRefusesAnIdleStaleClaim(t *testing.T) {
	h := newHarness(t)
	seedIssueAt(t, h, "LEGION-208", phase.Implementing)
	worker := newLiveClaim(t, h, "LEGION-208", claim.RoleImplementer)
	grantID := worker.grant(t)
	endTurn(t, h, worker.token)
	stale := DaemonAPIVersion() - 1
	h.makeStale(t, worker.token, worker.session, worker.secret, stale)
	c := h.stored(worker.token)
	if c.State != supervise.StateIdle || c.UpdateRound != "" {
		t.Fatalf("the stale worker is %s in round %q, want it idle in no round", c.State, c.UpdateRound)
	}
	sentence := claim.StalePluginContract(stale, DaemonAPIVersion()).Message
	issue := worker.issue
	artifact := "d2f1c6b4-8e07-4a53-9c1d-6b8f2e5a7093"
	const (
		drain          = "the drain: served to a stale claim while its refresh is held (TestAStaleClaimsReadyActivityAndReregistrationAreServedWhileItsRefreshIsHeld)"
		noCredential   = "no credential authenticates this route, so no claim's is refused"
		stateRead      = "a claim's credential reads it, and stateReader applies no stale rule (TestStateRouteUntouchedForAStaleClaim)"
		operatorBearer = "the operator's bearer authenticates this route, and no claim credential does"
	)
	refusedClaimRoute := func(body any) staleCredentialRow { return staleCredentialRow{body: body} }
	refusedCoded := func(body any) staleCredentialRow { return staleCredentialRow{body: body, coded: true} }
	agentDoor := refusedCoded(ClaimRequest{GrantID: grantID, Issue: issue, Role: string(claim.RoleImplementer)})
	rows := map[string]staleCredentialRow{
		"GET /legion/v1/state":               {skip: stateRead},
		"GET /legion/v1/issues/{key}/record": {skip: stateRead},
		"GET /healthz":                       {skip: noCredential},
		"GET /readyz":                        {skip: noCredential},

		"POST /legion/v1/claims/register":         {skip: drain},
		"POST /legion/v1/claims/ready":            {skip: drain},
		"POST /legion/v1/claims/activity":         {skip: drain},
		"POST /legion/v1/claims/ready-for-update": {skip: "no stale refusal guards it by design: the update round serves a stale claim (api/update.go)"},
		"POST /legion/v1/claims/exit": refusedClaimRoute(claim.ExitRequest{
			ClaimToken: worker.token, SessionID: worker.session, Secret: worker.secret, Generation: c.Generation, Reason: "done"}),
		"POST /legion/v1/claims/turn-outcome": refusedClaimRoute(claim.TurnOutcomeRequest{
			AgentCaller: claim.AgentCaller{ClaimToken: worker.token, SessionID: worker.session, Secret: worker.secret},
			Generation:  c.Generation, Sequence: 1, Outcome: claim.TurnClean}),
		"POST /legion/v1/claims/owed": refusedClaimRoute(OwedRequest{
			ClaimToken: worker.token, SessionID: worker.session, Secret: worker.secret}),
		"POST /legion/v1/claims/release-records": refusedClaimRoute(ReleaseRecordsRequest{
			ClaimToken: worker.token, Secret: worker.secret, Since: time.Now().UTC().Add(-time.Hour).Format(time.RFC3339)}),
		"POST /legion/v1/claims/wait": refusedClaimRoute(WaitRequest{
			ClaimToken: worker.token, SessionID: worker.session, Secret: worker.secret, WakeAt: time.Now().UTC().Add(time.Hour).Format(time.RFC3339)}),
		"POST /legion/v1/claims/wait-news": refusedClaimRoute(WaitNewsRequest{
			ClaimToken: worker.token, SessionID: worker.session, Secret: worker.secret, WaitID: "d2f1c6b4-8e07-4a53-9c1d-6b8f2e5a7093"}),
		"POST /legion/v1/grants": refusedCoded(GrantRequest{
			SessionID: worker.session, Secret: worker.secret, Tree: worker.tree, Issue: issue}),
		"POST /legion/v1/controller/secret":            {skip: operatorBearer},
		"POST /legion/v1/controller/github-credential": {skip: "the controller capability `legion controller start` fetched authenticates this route, and no claim credential does"},
		"POST /legion/v1/repositories/visibility":      {skip: "a launch's boot token authenticates this route, and no claim credential does"},
		"POST /legion/v1/controller/notice":            refusedCoded(ControllerNoticeRequest{GrantID: grantID, Key: record.OutboxKey(1)}),
		"POST /legion/v1/handoff/complete":             refusedCoded(HandoffCompleteRequest{GrantID: grantID, Summary: "implemented"}),
		"POST /legion/v1/issues/status": refusedCoded(IssueStatusRequest{
			GrantID: grantID, Issue: issue, Status: "todo", ExpectedSequence: 1}),
		"POST /legion/v1/issues/pod-update": refusedCoded(PodUpdateRequest{GrantID: grantID, Issue: issue}),
		"POST /legion/v1/reviews/assign": refusedCoded(ReviewAssignRequest{
			GrantID: grantID, Issue: issue, Repo: "cybermonklabs/legion", PullRequest: 1, Head: strings.Repeat("a", 40)}),
		"POST /legion/v1/claims/fresh-session": agentDoor,
		"POST /legion/v1/claims/compact":       agentDoor,
		"POST /legion/v1/agents/stop":          agentDoor,
		"POST /legion/v1/agents/retry":         agentDoor,
		"POST /legion/v1/agents/suspend":       agentDoor,
		"POST /legion/v1/agents/resume":        agentDoor,
		"POST /legion/v1/gates/register": refusedCoded(GateRegisterRequest{
			GrantID: grantID, Issue: issue, ArtifactID: artifact, Version: 1}),
		"POST /legion/v1/plans/register": refusedCoded(PlanRegisterRequest{
			GrantID: grantID, Issue: issue, ArtifactID: artifact, Version: 1}),
		"POST /legion/v1/tasks/stop":     refusedCoded(TaskStopRequest{GrantID: grantID, Issue: issue, Task: "the task"}),
		"POST /legion/v1/waves/release":  refusedCoded(WaveReleaseRequest{GrantID: grantID}),
		"POST /legion/v1/phase/backward": refusedCoded(PhaseBackwardRequest{GrantID: grantID, To: phase.Implementing, Reason: "the tests fail"}),
		"POST /legion/v1/phase/retry": refusedCoded(PhaseRetryRequest{
			GrantID: grantID, Issue: issue, Decision: intake.RetryDecision}),
		"POST /legion/v1/escalations": refusedCoded(EscalateRequest{
			GrantID: grantID, RequestID: "d2f1c6b4-8e07-4a53-9c1d-6b8f2e5a7093", Reason: "a stuck worker"}),
		"POST /legion/v1/stall/stopped": refusedCoded(StallStoppedRequest{
			GrantID: grantID, ToolCallID: "toolu_01", Tool: "bash", Stop: "evidence-unwritten"}),
		"POST /legion/v1/signoff":        refusedCoded(SignOffRequest{GrantID: grantID, Issue: issue}),
		"POST /legion/v1/reviews/submit": refusedCoded(ReviewSubmitRequest{GrantID: grantID, Event: record.ReviewApprove}),
		"POST /legion/v1/roots/close":    refusedCoded(RootCloseRequest{GrantID: grantID, Issue: issue, Reason: "nothing is left to do"}),
		"POST /legion/v1/defects/report": refusedCoded(DefectReportRequest{
			GrantID: grantID, Issue: issue, Defect: "the change breaks the build", Head: strings.Repeat("a", 40)}),
		"POST /legion/v1/defects/withdraw": refusedCoded(DefectWithdrawRequest{
			GrantID: grantID, Issue: issue, Defect: "1", Reason: "the build passes"}),
		"POST /legion/v1/children/park":          {skip: "a removed route: it answers 410 to every caller (removedChildRoute)"},
		"POST /legion/v1/children/rerun":         refusedCoded(ChildRequest{GrantID: grantID, Issue: issue}),
		"POST /legion/v1/intake/replay":          refusedCoded(IntakeReplayRequest{GrantID: grantID}),
		"POST /legion/v1/intake/discard":         refusedCoded(IntakeDiscardRequest{GrantID: grantID, Reason: "a duplicate"}),
		"POST /legion/v1/project/pause":          refusedCoded(ProjectPauseRequest{GrantID: grantID, Reason: "a deploy"}),
		"POST /legion/v1/project/resume":         refusedCoded(ProjectResumeRequest{GrantID: grantID}),
		"POST /legion/v1/project/p0-bound":       refusedCoded(ProjectP0BoundRequest{GrantID: grantID, Reason: "a deploy"}),
		"POST /legion/v1/project/p0-bound/clear": refusedCoded(ProjectP0BoundClearRequest{GrantID: grantID, Reason: "a deploy"}),
		"POST /legion/v1/issues/pod-release-confirmation": refusedCoded(PodReleaseConfirmationRequest{
			GrantID: grantID, Issue: issue, PodUID: "pod-a",
			Reason: "The person lets the workspace go.", ConfirmedBy: "a person", Source: "dispatch://ACME-1115/ask/7"}),
		"GET /legion/v1/issues/pod-release-records":                {skip: stateRead},
		"POST /legion/v1/operator/claims":                          {skip: operatorBearer},
		"GET /legion/v1/operator/claims":                           {skip: operatorBearer},
		"POST /legion/v1/operator/claims/{token}/deliver":          {skip: operatorBearer},
		"POST /legion/v1/operator/claims/{token}/suspend":          {skip: operatorBearer},
		"POST /legion/v1/operator/claims/{token}/resume":           {skip: operatorBearer},
		"POST /legion/v1/operator/claims/{token}/stop":             {skip: operatorBearer},
		"POST /legion/v1/operator/claims/{token}/retry":            {skip: operatorBearer},
		"POST /legion/v1/operator/claims/{token}/compact":          {skip: operatorBearer},
		"POST /legion/v1/operator/claims/{token}/forget-session":   {skip: operatorBearer},
		"POST /legion/v1/operator/claims/{token}/release-names":    {skip: operatorBearer},
		"POST /legion/v1/operator/claims/{token}/close":            {skip: operatorBearer},
		"POST /legion/v1/operator/intake/replay":                   {skip: operatorBearer},
		"POST /legion/v1/operator/intake/discard":                  {skip: operatorBearer},
		"POST /legion/v1/operator/project/pause":                   {skip: operatorBearer},
		"POST /legion/v1/operator/project/resume":                  {skip: operatorBearer},
		"POST /legion/v1/operator/project/p0-bound":                {skip: operatorBearer},
		"POST /legion/v1/operator/project/p0-bound/clear":          {skip: operatorBearer},
		"POST /legion/v1/operator/project/release":                 {skip: operatorBearer},
		"GET /legion/v1/operator/project/release":                  {skip: operatorBearer},
		"POST /legion/v1/operator/issues/pod-release-confirmation": {skip: operatorBearer},
		"GET /legion/v1/operator/issues/pod-release-records":       {skip: operatorBearer},
		"/": {skip: "the catch-all: it answers every unrouted request 404 and authenticates nobody"},
	}

	walked := map[string]bool{}
	for _, pattern := range registeredPatterns(t) {
		walked[pattern] = true
		row, ok := rows[pattern]
		if !ok {
			t.Errorf("%s has no row: send it an idle stale claim's request and require the stale refusal, or say why the walk skips it", pattern)
			continue
		}
		if row.skip != "" {
			continue
		}
		t.Run(pattern, func(t *testing.T) {
			method, target, _ := strings.Cut(pattern, " ")
			recorder := h.request(method, target, row.body, nil)
			if row.coded {
				refusedSaying(t, recorder, http.StatusConflict, "STALE_PLUGIN_CONTRACT", sentence)
				return
			}
			wantRefusal(t, recorder, http.StatusConflict, sentence)
		})
	}
	for pattern := range rows {
		if !walked[pattern] {
			t.Errorf("the row %s names no route of the table", pattern)
		}
	}
}

// A stale claim's activity report that reaches the daemon while the claim's machine is in the
// middle of a decision waits for that decision and is recorded once it ends: the report goes
// through the machine (supervise.RequestActivity), so it is decided after the decision the
// machine is in, never beside it. A client that gave up while it waited sends the report again,
// and that report is recorded.
//
// The decision is a closed stream's (supervise.StreamClosed), held inside the probe it makes of
// the claim's process (fake.Runtime.HoldProbe) until the test lets it go; the probe finds the
// process running, so the claim stays at its launch. The test lets it go only once the route has
// asked for the claim's machine (testSupervisor.beforeMachine), past which every step it takes
// waits for that machine: its authentication reads the claim (supervise.Machine.Claim), which waits
// out the decision in flight, before the report is handed to the machine. Each write the claim's
// machine makes of the report is recorded with the event the machine was deciding at that moment
// (machineActivityWrites): a write beside the held decision, one outside any decision of the
// machine's, or one the route makes without the machine, fails here.
func TestAStaleClaimsReportBehindADecisionIsRecorded(t *testing.T) {
	for _, tc := range []struct {
		name string
		// gaveUp is a client that gives up on the report while the decision holds it, and sends
		// it again once the decision has ended.
		gaveUp bool
	}{
		{name: "a client that waits"},
		{name: "a client that gave up sends it again", gaveUp: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := newDrainHarness(t)
			writes := recordMachineActivityWrites(h)
			worker := staleIdleWorker(t, h)
			generation := h.stored(worker.token).Generation
			machine, ok := h.supervisor.Machine(worker.token)
			if !ok {
				t.Fatalf("no machine for %s", worker.token)
			}
			writes.watch(machine)
			release := holdInDecision(t, h, machine, worker.token)

			report := runningJob(time.Now())
			ctx, giveUp := context.WithCancel(context.Background())
			defer giveUp()
			answered, arrived := make(chan *httptest.ResponseRecorder, 1), make(chan struct{})
			h.supervisor.beforeMachine = func() { close(arrived) }
			go func() {
				request := httptest.NewRequest(http.MethodPost, "/legion/v1/claims/activity", strings.NewReader(fmt.Sprintf(
					`{"claimToken":%q,"sessionId":%q,"secret":%q,"activity":{"at":%q,"backgroundWork":{"running":true,"kinds":["async-job"]}}}`,
					worker.token, worker.session, worker.secret, report.At.Format(time.RFC3339Nano)))).WithContext(ctx)
				recorder := httptest.NewRecorder()
				h.handler.ServeHTTP(recorder, request)
				answered <- recorder
			}()
			testwait.Receive(t, "the report's route to ask for the machine of "+string(worker.token), arrived)
			if tc.gaveUp {
				giveUp()
			}
			writes.release()
			release()
			first := testwait.Receive(t, "the answer to the report sent while the machine decided", answered)

			want := 1
			if tc.gaveUp {
				// The client is gone; it sends the same report again.
				first = worker.reportOver(worker.secret, report)
				want = 2
			}
			if first.Code != http.StatusNoContent {
				t.Fatalf("the report = %d %s, want 204 once the decision it waited behind ended", first.Code, first.Body)
			}
			taken := writes.taken()
			if len(taken) != want {
				t.Fatalf("the claim's machine wrote the report %d times, want %d: a stale claim's report is written by the machine's own decision", len(taken), want)
			}
			for i, w := range taken {
				if !w.released {
					t.Errorf("write %d of the report was made while the closed stream's decision still held the machine", i+1)
				}
				if decided, ok := w.deciding.(supervise.RequestActivity); !ok || !decided.Activity.At.Equal(report.At) {
					t.Errorf("write %d of the report was made while the machine decided %#v, want the report's own RequestActivity", i+1, w.deciding)
				}
			}
			rowReads(t, h, worker.token, generation, report, "after the decision ended")
		})
	}
}

// machineActivityWrite is one activity write a claim's machine made through the store: the event
// that machine was deciding then, and whether the test had let the held decision go.
type machineActivityWrite struct {
	deciding supervise.Event
	released bool
}

// machineActivityWrites records each activity write the claims' machines make
// (Deps.PutClaimActivity) after watch, with what machineActivityWrite reads at that moment.
type machineActivityWrites struct {
	mu       sync.Mutex
	machine  *supervise.Machine
	released bool
	writes   []machineActivityWrite
}

// recordMachineActivityWrites wraps the machines' activity write; it must run before the claim's
// machine exists, since a machine keeps the Deps it was made with.
func recordMachineActivityWrites(h *harness) *machineActivityWrites {
	recorded := &machineActivityWrites{}
	put := h.supervisor.deps.PutClaimActivity
	h.supervisor.deps.PutClaimActivity = func(ctx context.Context, token claim.Token, generation uint64, activity claim.SessionActivity) (bool, error) {
		recorded.note()
		return put(ctx, token, generation, activity)
	}
	return recorded
}

// watch starts recording machine's writes, forgetting any of the setup's.
func (r *machineActivityWrites) watch(machine *supervise.Machine) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.machine, r.writes = machine, nil
}

// release marks that the test lets the held decision go; it runs before the release itself.
func (r *machineActivityWrites) release() {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.released = true
}

func (r *machineActivityWrites) note() {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.machine == nil {
		return
	}
	r.writes = append(r.writes, machineActivityWrite{deciding: r.machine.Deciding(), released: r.released})
}

// taken is every write recorded since watch.
func (r *machineActivityWrites) taken() []machineActivityWrite {
	r.mu.Lock()
	defer r.mu.Unlock()
	return slices.Clone(r.writes)
}

// holdInDecision has machine, the machine of token, decide a closed stream inside the probe of
// its process, held until the returned release, which lets the probe answer and waits for the
// decision to end. A test that ends before it releases is released at its cleanup.
func holdInDecision(t *testing.T, h *harness, machine *supervise.Machine, token claim.Token) (release func()) {
	t.Helper()
	inside, held := make(chan struct{}), make(chan struct{})
	h.runtime.HoldProbe(func(loc runtime.Locator) {
		if loc.Claim != token {
			return
		}
		h.runtime.HoldProbe(nil)
		close(inside)
		<-held
	})
	decided := make(chan error, 1)
	var once bool
	release = func() {
		if once {
			return
		}
		once = true
		close(held)
		if err := testwait.Receive(t, "the held decision to end", decided); err != nil {
			t.Errorf("the held decision of %s ended with %v, want nil: the probe found the process running", token, err)
		}
	}
	t.Cleanup(release)
	go func() {
		decided <- machine.Handle(pg.Worker(context.Background(), pg.ClassSupervise), supervise.StreamClosed{Claim: token})
	}()
	testwait.Receive(t, "the probe of "+string(token)+" to wait inside the runtime", inside)
	if machine.Deciding() == nil {
		t.Fatalf("the machine of %s decides nothing while its probe waits, want the closed stream's decision", token)
	}
	return release
}
