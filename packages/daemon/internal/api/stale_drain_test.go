package api

import (
	"context"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"reflect"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/platform/pg"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

const staleRefusalMessage = "api: refused a call from a process on another plugin contract"

const staleRefusalLine = `"msg":"` + staleRefusalMessage + `"`

func newDrainHarness(t *testing.T) *harness {
	t.Helper()
	h := newHarness(t)
	h.supervisor.deps.ClaimActivity = h.store.ClaimActivity
	h.supervisor.deps.PutClaimActivity = h.store.PutClaimActivity
	return h
}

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

func (c liveClaim) reportOver(secret string, activity claim.SessionActivity) *httptest.ResponseRecorder {
	return c.h.request(http.MethodPost, "/legion/v1/claims/activity", claim.ActivityRequest{
		ClaimToken: c.token, SessionID: c.session, Secret: secret, Activity: activity,
	}, nil)
}

func runningJob(at time.Time) claim.SessionActivity {
	return claim.SessionActivity{At: at.UTC().Truncate(time.Microsecond),
		BackgroundWork: claim.BackgroundWork{Running: true, Kinds: []string{"async-job"}}}
}

func rowReads(t *testing.T, h *harness, token claim.Token, generation uint64, want claim.SessionActivity, when string) {
	t.Helper()
	report, held, err := h.store.ClaimActivity(context.Background(), token, generation)
	if err != nil || !held || !report.At.Equal(want.At) || report.Background != want.BackgroundWork.Running ||
		!slices.Equal(report.Kinds, want.BackgroundWork.KnownKinds()) {
		t.Errorf("%s the row of %s at generation %d holds %+v (held %t, %v), want the report read at %s, running %t, kinds %v",
			when, token, generation, report, held, err, want.At, want.BackgroundWork.Running, want.BackgroundWork.KnownKinds())
	}
}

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
		if status == http.StatusNoContent && recorder.Body.Len() != 0 {
			t.Errorf("%s answered 204 with body %q, want an empty body", what, recorder.Body.String())
			return false
		}
		return true
	}

	running := runningJob(time.Now().Add(-time.Minute))
	if served("the activity report naming a running async job", worker.reportOver(worker.secret, running), http.StatusNoContent) {
		rowReads(t, h, worker.token, generation, running, "after the report of the running job")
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

func TestASettledReportOfAStaleClaimInATurnStoresItsActivityWithoutRefreshing(t *testing.T) {
	h := newDrainHarness(t)
	seedIssueAt(t, h, "LEGION-208", phase.Implementing)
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

	settled := claim.SessionActivity{At: time.Now().UTC().Truncate(time.Microsecond)}
	if recorder := worker.reportOver(worker.secret, settled); recorder.Code != http.StatusNoContent {
		t.Fatalf("the report that nothing runs, sent in the turn = %d %s, want 204", recorder.Code, recorder.Body)
	}
	rowReads(t, h, worker.token, c.Generation, settled, "after the report that nothing runs, sent in the turn")
	if after := h.stored(worker.token); after.State != supervise.StateWorking || after.Generation != c.Generation {
		t.Errorf("the claim is %s at generation %d after the reports, want it still in its turn at generation %d",
			after.State, after.Generation, c.Generation)
	}
	if got := len(h.runtime.CallsOf("Resume")); got != resumes {
		t.Errorf("the runtime was asked for %d resumes, want %d: a report relaunches nothing", got, resumes)
	}
}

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

type staleCredentialRow struct {
	skip  string
	body  any
	coded bool
}

func TestEveryRouteButTheDrainRefusesAnIdleStaleClaim(t *testing.T) {
	h := newHarness(t)
	seedIssueAt(t, h, "LEGION-208", phase.Implementing)
	worker := newLiveClaim(t, h, "LEGION-208", claim.RoleImplementer)
	grantID := worker.grant(t)
	endTurn(t, h, worker.token)
	stale := DaemonAPIVersion() - 1
	h.makeStale(t, worker.token, worker.session, worker.secret, stale)
	c := h.stored(worker.token)
	if c.State != supervise.StateIdle || c.UpdateRound != "" || c.RecordedSessionBackend() != runtime.BackendOmp {
		t.Fatalf("the stale worker is %s in round %q on %q, want it idle in no round on Oh My Pi", c.State, c.UpdateRound, c.RecordedSessionBackend())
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
		"POST /legion/v1/claims/task": refusedClaimRoute(ClaimTaskRequest{
			ClaimToken: worker.token, SessionID: worker.session, Secret: worker.secret}),
		"POST /legion/v1/claims/release-records": {skip: "a removed route: it answers 410 to every caller (removedReleaseRecordsRoute)"},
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
		"POST /legion/v1/agents/suspend":       {skip: "a removed route: it answers 410 to every caller (removedSuspensionRoute)"},
		"POST /legion/v1/agents/resume":        {skip: "a removed route: it answers 410 to every caller (removedSuspensionRoute)"},
		"POST /legion/v1/gates/register": refusedCoded(GateRegisterRequest{
			GrantID: grantID, Issue: issue, ArtifactID: artifact, Version: 1}),
		"POST /legion/v1/plans/register": refusedCoded(PlanRegisterRequest{
			GrantID: grantID, Issue: issue, ArtifactID: artifact, Version: 1}),
		"POST /legion/v1/tasks/stop":     refusedCoded(TaskStopRequest{GrantID: grantID, Issue: issue, Task: "the task"}),
		"POST /legion/v1/waves/release":  refusedCoded(WaveReleaseRequest{GrantID: grantID}),
		"POST /legion/v1/phase/backward": refusedCoded(PhaseBackwardRequest{GrantID: grantID, To: phase.Implementing, Reason: "the tests fail"}),
		"POST /legion/v1/phase/retry":    {skip: "a removed route: it answers 410 to every caller (removedRetryRoute)"},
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

func TestAStaleClaimsReportBehindADecisionIsRecorded(t *testing.T) {
	for _, tc := range []struct {
		name   string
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

type machineActivityWrite struct {
	deciding supervise.Event
	released bool
}

type machineActivityWrites struct {
	mu       sync.Mutex
	machine  *supervise.Machine
	released bool
	writes   []machineActivityWrite
}

func recordMachineActivityWrites(h *harness) *machineActivityWrites {
	recorded := &machineActivityWrites{}
	put := h.supervisor.deps.PutClaimActivity
	h.supervisor.deps.PutClaimActivity = func(ctx context.Context, token claim.Token, generation uint64, activity claim.SessionActivity) (bool, error) {
		recorded.note()
		return put(ctx, token, generation, activity)
	}
	return recorded
}

func (r *machineActivityWrites) watch(machine *supervise.Machine) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.machine, r.writes = machine, nil
}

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

func (r *machineActivityWrites) taken() []machineActivityWrite {
	r.mu.Lock()
	defer r.mu.Unlock()
	return slices.Clone(r.writes)
}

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

func TestStaleCodexOutcomesAreRecordedWithoutSettlingBackgroundWork(t *testing.T) {
	for _, markHold := range []bool{false, true} {
		t.Run(fmt.Sprintf("hold marked %t", markHold), func(t *testing.T) {
			h := newDrainHarness(t)
			worker := staleIdleWorker(t, h)
			seedCompactionBackend(t, h, worker.token, runtime.BackendCodex, h.stored(worker.token).SessionFile)
			m, _ := h.supervisor.Machine(worker.token)
			if markHold {
				if err := m.Handle(h.ctx, supervise.StalePlugin{Claim: worker.token}); err != nil {
					t.Fatal(err)
				}
			}
			before := h.stored(worker.token)
			report := claim.TurnOutcomeRequest{
				AgentCaller: claim.AgentCaller{ClaimToken: worker.token, SessionID: worker.session, Secret: worker.secret},
				Generation:  before.Generation, Sequence: 1, Outcome: claim.TurnRefused,
				HTTPStatus: 429, Unprompted: true, Message: "rate limited",
			}
			for range 2 {
				response, answer := h.turnOutcome(report)
				if response.Code != http.StatusOK || answer != (claim.TurnOutcomeResponse{RefusedRun: 1}) {
					t.Fatalf("native outcome = %d %s (%+v), want 200 with one refusal and no failure", response.Code, response.Body, answer)
				}
			}
			after := h.stored(worker.token)
			if len(after.TurnOutcomes) != 1 || after.TurnOutcomes[0].Generation != before.Generation ||
				after.TurnOutcomes[0].Sequence != 1 || !after.TurnOutcomes[0].Refused ||
				after.ProviderErrorRun != 1 || after.Generation != before.Generation || after.State != before.State {
				t.Fatalf("after the native outcome and replay: %+v", after)
			}
			report.Outcome, report.Sequence, report.HTTPStatus = claim.TurnClean, 2, 0
			if response, answer := h.turnOutcome(report); response.Code != http.StatusOK || answer != (claim.TurnOutcomeResponse{}) {
				t.Fatalf("clean outcome = %d %s (%+v), want ordinary 200", response.Code, response.Body, answer)
			}
			after = h.stored(worker.token)
			activity, _, err := h.store.ClaimActivity(h.ctx, worker.token, before.Generation)
			if err != nil || supervise.ReplacementHold(after, activity, nil) != supervise.HoldUnreported {
				t.Fatalf("outcome changed the missing-activity hold: %+v, %v", activity, err)
			}
			report.Outcome, report.Sequence, report.HTTPStatus = claim.TurnRefused, 3, 400
			if response, answer := h.turnOutcome(report); response.Code != http.StatusOK ||
				answer != (claim.TurnOutcomeResponse{RefusedRun: 1, Failed: true}) {
				t.Fatalf("fatal provider outcome = %d %s (%+v), want ordinary 200 with failure", response.Code, response.Body, answer)
			}
			if after := h.stored(worker.token); after.State != supervise.StateFailed || after.FailureCause != supervise.CauseProviderError {
				t.Fatalf("native admission deferred a genuine provider failure: %+v", after)
			}
		})
	}
}

func TestStaleCodexOutcomeRejectsOtherIdentitiesAndMalformedBodies(t *testing.T) {
	h := newDrainHarness(t)
	worker := staleIdleWorker(t, h)
	seedCompactionBackend(t, h, worker.token, runtime.BackendCodex, h.stored(worker.token).SessionFile)
	before := h.stored(worker.token)
	good := claim.TurnOutcomeRequest{
		AgentCaller: claim.AgentCaller{ClaimToken: worker.token, SessionID: worker.session, Secret: worker.secret},
		Generation:  before.Generation, Sequence: 1, Outcome: claim.TurnRefused,
		HTTPStatus: 400, Unprompted: true, Carried: "outbox:" + string(worker.token),
	}
	for _, row := range []struct {
		name   string
		change func(*claim.TurnOutcomeRequest)
		status int
	}{
		{"wrong secret", func(r *claim.TurnOutcomeRequest) { r.Secret = "another secret" }, http.StatusForbidden},
		{"wrong session", func(r *claim.TurnOutcomeRequest) { r.SessionID = "ses_another" }, http.StatusForbidden},
		{"another generation", func(r *claim.TurnOutcomeRequest) { r.Generation++ }, http.StatusConflict},
	} {
		t.Run(row.name, func(t *testing.T) {
			report := good
			row.change(&report)
			response, _ := h.turnOutcome(report)
			if response.Code != row.status {
				t.Fatalf("refused report = %d %s, want %d", response.Code, response.Body, row.status)
			}
		})
	}
	for _, row := range []struct{ name, body string }{
		{"a field the route does not read", fmt.Sprintf(`{"claimToken":%q,"sessionId":%q,"secret":%q,"generation":%d,"sequence":1,"outcome":"clean","unread":true}`,
			worker.token, worker.session, worker.secret, before.Generation)},
		{"a session that is no string", fmt.Sprintf(`{"claimToken":%q,"sessionId":7,"secret":%q,"generation":%d,"sequence":1,"outcome":"clean"}`,
			worker.token, worker.secret, before.Generation)},
	} {
		t.Run(row.name, func(t *testing.T) {
			response := h.request(http.MethodPost, "/legion/v1/claims/turn-outcome", row.body, nil)
			if response.Code != http.StatusBadRequest || !strings.Contains(response.Body.String(), "invalid request body") {
				t.Fatalf("the malformed report = %d %s, want 400 for its body", response.Code, response.Body)
			}
		})
	}
	after := h.stored(worker.token)
	if len(after.TurnOutcomes) != 0 || after.ProviderErrorRun != before.ProviderErrorRun ||
		after.State != before.State || after.Generation != before.Generation || after.Pending != nil {
		t.Fatalf("rejected reports changed the claim or task custody: %+v", after)
	}
}

func TestAStaleCodexOutcomeWhoseClaimMovesAfterAuthenticationIsRefused(t *testing.T) {
	stale := DaemonAPIVersion() - 1
	for _, row := range []struct {
		name string
		move func(*testing.T, *harness, *supervise.Machine)
	}{
		{"a re-registration issues another secret", func(t *testing.T, h *harness, m *supervise.Machine) {
			c := m.Claim()
			if err := m.Handle(h.ctx, supervise.RequestRegister{Claim: c.Token, Generation: c.Generation, Session: c.Session,
				SessionFile: c.SessionFile, CapabilityHash: secretHash("the next secret"), PluginContract: stale}); err != nil {
				t.Fatalf("re-register %s: %v", c.Token, err)
			}
		}},
		{"the process is lost and launched again", func(t *testing.T, h *harness, m *supervise.Machine) {
			before := m.Claim()
			h.relaunch(before.Token)
			if after := m.Claim(); after.Generation == before.Generation {
				t.Fatalf("the relaunch left the claim at generation %d", after.Generation)
			}
		}},
	} {
		t.Run(row.name, func(t *testing.T) {
			h := newDrainHarness(t)
			worker := staleIdleWorker(t, h)
			seedCompactionBackend(t, h, worker.token, runtime.BackendCodex, h.stored(worker.token).SessionFile)
			m, _ := h.supervisor.Machine(worker.token)
			var moved *supervise.Claim
			log := slog.New(outcomeRetireLog{Handler: slog.NewTextHandler(io.Discard, nil), retire: func() {
				row.move(t, h, m)
				c := h.stored(worker.token)
				moved = &c
			}})
			h.serveWith(Options{Supervisor: h.supervisor, BootTokens: h.tokens, Project: testProject, PluginRelaunchable: true, Log: log})
			report := claim.TurnOutcomeRequest{
				AgentCaller: claim.AgentCaller{ClaimToken: worker.token, SessionID: worker.session, Secret: worker.secret},
				Generation:  m.Claim().Generation, Sequence: 1, Outcome: claim.TurnRefused, HTTPStatus: 1400, Unprompted: true,
			}
			response, _ := h.turnOutcome(report)
			if moved == nil {
				t.Fatal("the claim did not move between authentication and the decision")
			}
			wantRefusal(t, response, claim.InvalidSecret.Status, claim.InvalidSecret.Message)
			after := h.stored(worker.token)
			if len(after.TurnOutcomes) != 0 || after.ProviderErrorRun != moved.ProviderErrorRun ||
				after.State != moved.State || after.Generation != moved.Generation || !reflect.DeepEqual(after.Pending, moved.Pending) {
				t.Fatalf("the refused report changed the moved claim to %+v, want %+v", after, *moved)
			}
		})
	}
}

func TestStaleCodexBootOutcomeKeepsItsExistingAdmission(t *testing.T) {
	h := newDrainHarness(t)
	worker := staleIdleWorker(t, h)
	seedCompactionBackend(t, h, worker.token, runtime.BackendCodex, h.stored(worker.token).SessionFile)
	response, answer := h.turnOutcome(claim.TurnOutcomeRequest{
		BootCaller: claim.BootCaller{BootToken: h.bootToken(worker.token)},
		Generation: h.stored(worker.token).Generation, Sequence: 1, Outcome: claim.TurnClean,
	})
	if response.Code != http.StatusOK || answer != (claim.TurnOutcomeResponse{}) {
		t.Fatalf("boot outcome = %d %s (%+v), want ordinary 200", response.Code, response.Body, answer)
	}
}

func TestAlreadyServedStaleCodexClaimsEnforceExactIdentityOnTurnOutcome(t *testing.T) {
	t.Parallel()
	stale := DaemonAPIVersion() - 1
	for _, tc := range []struct {
		name  string
		setup func(*testing.T) (*harness, liveClaim)
	}{
		{
			name: "in a turn",
			setup: func(t *testing.T) (*harness, liveClaim) {
				h := newDrainHarness(t)
				seedIssueAt(t, h, "LEGION-208", phase.Implementing)
				worker := newLiveClaim(t, h, "LEGION-208", claim.RoleImplementer)
				h.makeStale(t, worker.token, worker.session, worker.secret, stale)
				seedCompactionBackend(t, h, worker.token, runtime.BackendCodex, h.stored(worker.token).SessionFile)
				if c := h.stored(worker.token); c.State != supervise.StateWorking || c.UpdateRound != "" || c.PluginContract != stale {
					t.Fatalf("in-turn Codex claim = %s round %q contract %d, want working in no round on %d",
						c.State, c.UpdateRound, c.PluginContract, stale)
				}
				return h, worker
			},
		},
		{
			name: "in an update round",
			setup: func(t *testing.T) (*harness, liveClaim) {
				h := newDrainHarness(t)
				worker := staleIdleWorker(t, h)
				seedCompactionBackend(t, h, worker.token, runtime.BackendCodex, h.stored(worker.token).SessionFile)
				m, ok := h.supervisor.Machine(worker.token)
				if !ok {
					t.Fatalf("no machine for %s", worker.token)
				}
				if err := m.Handle(h.ctx, supervise.PodUpdateOpen{Claim: worker.token, Round: testUpdateRound, Reasons: "image"}); err != nil {
					t.Fatalf("open the update round: %v", err)
				}
				if c := h.stored(worker.token); c.State != supervise.StateIdle || c.UpdateRound != testUpdateRound || c.PluginContract != stale {
					t.Fatalf("update-round Codex claim = %s round %q contract %d, want idle in %q on %d",
						c.State, c.UpdateRound, c.PluginContract, testUpdateRound, stale)
				}
				return h, worker
			},
		},
		{
			name: "no plugin install",
			setup: func(t *testing.T) (*harness, liveClaim) {
				h := newNoInstallHarness(t, func(c supervise.Claim) bool { return c.Role == claim.RoleImplementer })
				worker := staleIdleWorker(t, h)
				seedCompactionBackend(t, h, worker.token, runtime.BackendCodex, h.stored(worker.token).SessionFile)
				if c := h.stored(worker.token); c.State != supervise.StateIdle || c.UpdateRound != "" || c.PluginContract != stale {
					t.Fatalf("no-install Codex claim = %s round %q contract %d, want idle in no round on %d",
						c.State, c.UpdateRound, c.PluginContract, stale)
				}
				return h, worker
			},
		},
		{
			name: "non-relaunchable daemon",
			setup: func(t *testing.T) (*harness, liveClaim) {
				h := newHarnessUnrelaunchable(t)
				worker := staleIdleWorker(t, h)
				seedCompactionBackend(t, h, worker.token, runtime.BackendCodex, h.stored(worker.token).SessionFile)
				if c := h.stored(worker.token); c.State != supervise.StateIdle || c.UpdateRound != "" || c.PluginContract != stale {
					t.Fatalf("non-relaunchable Codex claim = %s round %q contract %d, want idle in no round on %d",
						c.State, c.UpdateRound, c.PluginContract, stale)
				}
				return h, worker
			},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			h, worker := tc.setup(t)
			before := h.stored(worker.token)
			if before.RecordedSessionBackend() != runtime.BackendCodex {
				t.Fatalf("recorded backend = %q, want %q", before.RecordedSessionBackend(), runtime.BackendCodex)
			}
			good := claim.TurnOutcomeRequest{
				AgentCaller: claim.AgentCaller{ClaimToken: worker.token, SessionID: worker.session, Secret: worker.secret},
				Generation:  before.Generation, Sequence: 1, Outcome: claim.TurnRefused,
				HTTPStatus: 429, Unprompted: true, Message: "rate limited",
			}

			wrongSession := good
			wrongSession.SessionID = "ses_another"
			response, _ := h.turnOutcome(wrongSession)
			wantRefusal(t, response, claim.InvalidSecret.Status, claim.InvalidSecret.Message)
			if after := h.stored(worker.token); len(after.TurnOutcomes) != 0 || after.ProviderErrorRun != before.ProviderErrorRun ||
				after.State != before.State || after.Generation != before.Generation {
				t.Fatalf("wrong session mutated claim: %+v", after)
			}

			wrongGen := good
			wrongGen.Generation = before.Generation + 1
			response, _ = h.turnOutcome(wrongGen)
			wantRefusal(t, response, claim.StaleGeneration.Status, claim.StaleGeneration.Message)
			if after := h.stored(worker.token); len(after.TurnOutcomes) != 0 || after.ProviderErrorRun != before.ProviderErrorRun ||
				after.State != before.State || after.Generation != before.Generation {
				t.Fatalf("another generation mutated claim: %+v", after)
			}

			response, answer := h.turnOutcome(good)
			if response.Code != http.StatusOK || answer != (claim.TurnOutcomeResponse{RefusedRun: 1}) {
				t.Fatalf("valid outcome = %d %s (%+v), want 200 with one refusal", response.Code, response.Body, answer)
			}
			if after := h.stored(worker.token); len(after.TurnOutcomes) != 1 ||
				after.TurnOutcomes[0].Generation != before.Generation ||
				after.TurnOutcomes[0].Sequence != 1 || !after.TurnOutcomes[0].Refused ||
				after.ProviderErrorRun != 1 || after.Generation != before.Generation || after.State != before.State {
				t.Fatalf("after valid outcome: %+v", after)
			}
		})
	}
}
