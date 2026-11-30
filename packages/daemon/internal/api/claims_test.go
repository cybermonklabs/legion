package api

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/capabilities"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
)

func secretHash(secret string) []byte {
	sum := sha256.Sum256([]byte(secret))
	return sum[:]
}

// The registration answers who the agent is, a secret for its later calls, and the task agents
// its role's prompts dispatch (Options.PromptAgents), and the secret's hash is on the claim row
// before the answer is written: a daemon that restarts one instruction later still recognises
// the agent.
func TestRegisterIssuesASecretWhoseHashIsStoredBeforeTheResponse(t *testing.T) {
	h := newHarness(t)
	token, boot := h.launch("LEGION-208", claim.RoleArchitect)

	got := h.registered(boot, "ses_architect")

	want := claim.RegisterResponse{
		ClaimToken: token, Tree: "LEGION-208", Issue: "LEGION-208", Role: claim.RoleArchitect, Generation: 1,
		Secret: got.Secret, PromptAgents: testPromptAgents,
	}
	if !reflect.DeepEqual(got, want) || got.Secret == "" {
		t.Fatalf("register answered %+v, want %+v with a secret", got, want)
	}
	stored := h.stored(token)
	if !bytes.Equal(stored.CapabilityHash, secretHash(got.Secret)) {
		t.Errorf("stored capability hash %x, want the hash of the secret the response carried", stored.CapabilityHash)
	}
	if stored.State != supervise.StateRegistered || stored.Session != "ses_architect" ||
		stored.SessionFile != "/sessions/ses_architect.jsonl" {
		t.Errorf("stored %+v, want the registration's session and transcript recorded", stored)
	}
	if bytes.Contains([]byte(stored.Session+stored.SessionFile), []byte(got.Secret)) {
		t.Error("the secret itself reached the claim row")
	}
}

// A claim's registration records the plugin contract it declared, shows it on the claim row, and
// the operator's claim list shows it too; a claim never registered shows pluginContract 0.
func TestRegisterRecordsThePluginContractAndTheOperatorViewShowsIt(t *testing.T) {
	h := newHarnessUnrelaunchable(t)
	token, boot := h.launch("LEGION-208", claim.RoleArchitect)

	if stored := h.stored(token); stored.PluginContract != 0 {
		t.Fatalf("an unregistered claim's pluginContract = %d, want 0", stored.PluginContract)
	}

	var registered claim.RegisterResponse
	recorder := h.request(http.MethodPost, "/legion/v1/claims/register", claim.RegisterRequest{
		BootToken: boot, SessionID: "ses_architect", OmpSessionFile: "/sessions/ses_architect.jsonl",
		AgentID: "agent-ses_architect", PluginContract: 7,
	}, nil)
	if recorder.Code != http.StatusOK {
		t.Fatalf("register = %d; body %s", recorder.Code, recorder.Body)
	}
	if err := json.Unmarshal(recorder.Body.Bytes(), &registered); err != nil {
		t.Fatalf("decode the registration: %v", err)
	}

	if stored := h.stored(token); stored.PluginContract != 7 {
		t.Fatalf("stored pluginContract = %d, want 7", stored.PluginContract)
	}

	list := h.operator(http.MethodGet, "/legion/v1/operator/claims", nil)
	if list.Code != http.StatusOK {
		t.Fatalf("list = %d; body %s", list.Code, list.Body)
	}
	var claims OperatorClaims
	if err := json.Unmarshal(list.Body.Bytes(), &claims); err != nil {
		t.Fatalf("decode the operator claims: %v", err)
	}
	found := false
	for _, c := range claims.Claims {
		if c.Token != token {
			continue
		}
		found = true
		if c.PluginContract != 7 {
			t.Errorf("operator claim pluginContract = %d, want 7", c.PluginContract)
		}
	}
	if !found {
		t.Fatalf("the operator claim list does not carry %s", token)
	}
}

// A daemon given no task agents answers an empty `promptAgents` list, never null: the plugin's
// reader takes an array, and a role whose prompts dispatch no agent measures none.
func TestRegisterAnswersAnEmptyPromptAgentsListWhenTheDaemonHasNone(t *testing.T) {
	h := newHarness(t)
	h.handler = NewServer("127.0.0.1", 8437, Options{
		Steps:      config.DesignGateRootIssues.Steps(),
		Supervisor: h.supervisor, BootTokens: h.tokens, Project: testProject, Controller: h.store,
	}).Handler
	_, boot := h.launch("LEGION-208", claim.RoleArchitect)

	recorder := h.register(boot, "ses_architect")

	if recorder.Code != http.StatusOK {
		t.Fatalf("register = %d, want 200; body %s", recorder.Code, recorder.Body)
	}
	if !bytes.Contains(recorder.Body.Bytes(), []byte(`"promptAgents":[]`)) {
		t.Fatalf("register answered %s, want an empty promptAgents array", recorder.Body)
	}
}

func TestRegisterRefusesABootTokenNoLaunchMinted(t *testing.T) {
	h := newHarness(t)
	h.launch("LEGION-208", claim.RoleArchitect)

	wantRefusal(t, h.register("a token nothing minted", "ses_architect"), http.StatusForbidden, "Invalid boot token")
}

// A pane the daemon has already replaced registering with its own launch's token answers for a
// generation the claim has left: the agent of that pane is not the one the claim runs now.
func TestRegisterRefusesTheBootTokenOfALaunchTheClaimHasReplaced(t *testing.T) {
	h := newHarness(t)
	token, first := h.launch("LEGION-208", claim.RoleImplementer)
	h.relaunch(token)

	wantRefusal(t, h.register(first, "ses_implementer"), http.StatusConflict, "Stale generation")
	if stored := h.stored(token); stored.Session != "" || stored.CapabilityHash != nil {
		t.Errorf("the refused registration was recorded: %+v", stored)
	}
}

// A claim resumes the agent it recorded or none: another session arriving on its launch — on a
// relaunch, or with the token a first registration already spent — is refused with the shipped
// sentence the plugin exits on.
func TestRegisterRefusesAnotherSessionOnAClaimThatRecordedOne(t *testing.T) {
	h := newHarness(t)
	token, first := h.launch("LEGION-208", claim.RoleImplementer)
	h.registered(first, "ses_implementer")

	t.Run("the same launch's token", func(t *testing.T) {
		wantRefusal(t, h.register(first, "ses_intruder"), http.StatusConflict, claim.SameAgentRefusal.Message)
	})
	t.Run("a resumed launch", func(t *testing.T) {
		resumed := h.relaunch(token)
		if calls := h.runtime.CallsOf("Resume"); len(calls) != 1 {
			t.Fatalf("the relaunch made %d resumes, want the recorded session resumed", len(calls))
		}
		wantRefusal(t, h.register(resumed, "ses_fresh_agent"), http.StatusConflict, claim.SameAgentRefusal.Message)
	})
	if stored := h.stored(token); stored.Session != "ses_implementer" {
		t.Errorf("stored session %q, want the recorded one kept", stored.Session)
	}
}

// The recorded session registering again — its plugin restarted inside the same pane, or the
// resumed agent — is issued a new secret, and the old one stops working.
func TestTheRecordedSessionRegisteringAgainIsReissuedASecret(t *testing.T) {
	h := newHarness(t)
	token, boot := h.launch("LEGION-208", claim.RoleTester)
	first := h.registered(boot, "ses_tester")

	second := h.registered(boot, "ses_tester")

	if second.Secret == "" || second.Secret == first.Secret {
		t.Fatalf("re-registration issued %q after %q, want a new secret", second.Secret, first.Secret)
	}
	if !bytes.Equal(h.stored(token).CapabilityHash, secretHash(second.Secret)) {
		t.Error("the stored hash is not the reissued secret's")
	}
	stale := claim.ReadyRequest{ClaimToken: token, SessionID: "ses_tester", Secret: first.Secret, Generation: 1}
	wantRefusal(t, h.request(http.MethodPost, "/legion/v1/claims/ready", stale, nil), http.StatusForbidden, "Invalid session secret")
	current := stale
	current.Secret = second.Secret
	if recorder := h.request(http.MethodPost, "/legion/v1/claims/ready", current, nil); recorder.Code != http.StatusNoContent {
		t.Fatalf("ready with the reissued secret = %d, want 204; body %s", recorder.Code, recorder.Body)
	}
}

// The hash is persisted before the response or there is no response: a registration the store
// would not take is a 500 that carries no secret, so no agent holds a secret the daemon forgot.
func TestRegisterAnswers500AndNoSecretWhenTheStoreRefusesTheWrite(t *testing.T) {
	h := newHarness(t)
	token, boot := h.launch("LEGION-208", claim.RoleArchitect)
	err := store.Transact(h.ctx, h.store.Pool(), func(ctx context.Context, tx pgx.Tx) error {
		_, err := tx.Exec(h.ctx, `create function refuse_capability() returns trigger language plpgsql as
			$$ begin raise exception 'the capability write is refused'; end $$;
			create trigger refuse_capability before update on claims for each row
			when (new.capability_hash is distinct from old.capability_hash) execute function refuse_capability();`)
		return err
	})
	if err != nil {
		t.Fatalf("install the refusing trigger: %v", err)
	}

	recorder := h.register(boot, "ses_architect")

	if recorder.Code != http.StatusInternalServerError {
		t.Fatalf("status = %d, want 500; body %s", recorder.Code, recorder.Body)
	}
	if strings.Contains(recorder.Body.String(), "secret") {
		t.Fatalf("the failed registration answered %s, which names a secret", recorder.Body)
	}
	if stored := h.stored(token); stored.CapabilityHash != nil || stored.State != supervise.StateLaunching {
		t.Errorf("stored %+v, want the refused registration absent from the row", stored)
	}
}

// A request the claim's state does not allow is refused with the machine's reason: a retired
// claim — here a root its tree's close retired — registers nothing.
func TestRegisterOnARetiredClaimIsRefusedWithTheMachinesReason(t *testing.T) {
	h := newHarness(t)
	token, boot := h.launch("LEGION-208", claim.RoleArchitect)
	m, _ := h.supervisor.Machine(token)
	if err := m.Handle(h.ctx, supervise.RequestTreeClose{Claim: token}); err != nil {
		t.Fatalf("stop: %v", err)
	}

	wantRefusal(t, h.register(boot, "ses_architect"), http.StatusConflict,
		"register refused: the claim is retired (the claim is retired)")
}

func TestClaimRoutesRefuseABodyTheyDoNotRead(t *testing.T) {
	h := newHarness(t)
	for _, testCase := range []struct {
		name, route, body, wantFragment string
	}{
		{"not JSON", "register", `{"bootToken":`, "invalid request body"},
		{"an unknown member", "ready", `{"claimToken":"c","sessionId":"s","secret":"x","generation":1,"workerSecret":"y"}`, "workerSecret"},
		{"no session", "register", `{"bootToken":"b","ompSessionFile":"f","agentId":"a","pluginContract":1}`, "sessionId is required"},
		{"no transcript", "register", `{"bootToken":"b","sessionId":"s","agentId":"a","pluginContract":1}`, "ompSessionFile is required"},
		{"no secret", "ready", `{"claimToken":"c","sessionId":"s","generation":1}`, "secret is required"},
		{"no reason", "exit", `{"claimToken":"c","sessionId":"s","secret":"x","generation":1}`, "reason is required"},
		{"two bodies", "ready", `{"claimToken":"c","sessionId":"s","secret":"x","generation":1}{}`, "invalid request body"},
	} {
		t.Run(testCase.name, func(t *testing.T) {
			recorder := h.request(http.MethodPost, "/legion/v1/claims/"+testCase.route, testCase.body, nil)
			if recorder.Code != http.StatusBadRequest {
				t.Fatalf("status = %d, want 400; body %s", recorder.Code, recorder.Body)
			}
			if !strings.Contains(recorder.Body.String(), testCase.wantFragment) {
				t.Errorf("body %s does not name %q", recorder.Body, testCase.wantFragment)
			}
		})
	}
}

func TestReadyMakesTheRegisteredClaimReady(t *testing.T) {
	h := newHarness(t)
	token, boot := h.launch("LEGION-208", claim.RoleArchitect)
	registered := h.registered(boot, "ses_architect")

	recorder := h.request(http.MethodPost, "/legion/v1/claims/ready", claim.ReadyRequest{
		ClaimToken: token, SessionID: "ses_architect", Secret: registered.Secret, Generation: registered.Generation,
	}, nil)

	if recorder.Code != http.StatusNoContent || recorder.Body.Len() != 0 {
		t.Fatalf("ready = %d %q, want 204 and no body", recorder.Code, recorder.Body)
	}
	if stored := h.stored(token); stored.State != supervise.StateReady {
		t.Fatalf("stored state %s, want ready", stored.State)
	}
}

// A ready the claim takes tells the route's hook the claim's agent has booted and can be prompted
// (Options.ClaimReady), once per ready, which the daemon gives its controller's keeper, so a ready
// controller is handed its start message; a ready it refuses, naming another session, tells it
// nothing.
func TestReadyOfTheClaimsSessionTellsTheReadyHook(t *testing.T) {
	h := newHarness(t)
	token, boot := h.launch("LEGION-208", claim.RoleArchitect)
	registered := h.registered(boot, "ses_architect")
	ready := func(session string) {
		t.Helper()
		h.request(http.MethodPost, "/legion/v1/claims/ready", claim.ReadyRequest{
			ClaimToken: token, SessionID: session, Secret: registered.Secret, Generation: registered.Generation,
		}, nil)
	}

	ready("ses_other")
	ready("ses_architect")
	ready("ses_architect")

	if got := *h.readied; len(got) != 2 || got[0].Token != token || got[0].Session != "ses_architect" || got[1].Session != "ses_architect" {
		t.Fatalf("told of %+v, want the claim's session twice and never ses_other", got)
	}
}

// A ready that carries the session's capability report (LEGION-663) hands it to the daemon
// (Options.CapabilityReported) once, normalised: a row the table has no live row for is dropped,
// a live row the session did not report is open as "not reported by this session", a chatty
// detail is cut at capabilities.MaxReportDetail, the rows are in the table's order, and the
// report names the claim's process and the generation the ready ran at. Nothing in the report is
// a reason to refuse the ready — the daemon runs the session and reports what it lacks — so the
// route still answers 204.
func TestReadyWithACapabilityReportTellsTheDaemonTheNormalisedReport(t *testing.T) {
	h := newHarness(t)
	token, boot := h.launch("LEGION-208", claim.RoleImplementer)
	registered := h.registered(boot, "ses_implementer")
	measured := time.Date(2026, 10, 10, 2, 18, 59, 0, time.UTC)
	long := strings.Repeat("x", 2000)

	recorder := h.request(http.MethodPost, "/legion/v1/claims/ready", claim.ReadyRequest{
		ClaimToken: token, SessionID: "ses_implementer", Secret: registered.Secret, Generation: registered.Generation,
		Capabilities: &claim.CapabilityReport{
			MeasuredAt: measured, ElapsedMs: 1200,
			Rows: []claim.CapabilityRow{
				{Name: "github", OK: false, Detail: long},
				{Name: "eval-js", OK: true, Detail: "an image row, not a live one"},
				{Name: "subagents", OK: true, Detail: "3 task agents discovered"},
				{Name: "web-search", OK: true, Detail: "web_search is active"},
				{Name: "mcp", OK: true, Detail: "no MCP server is configured"},
				{Name: "repository-extensions", OK: true, Detail: "2 extension paths discovered"},
			},
		},
	}, nil)

	if recorder.Code != http.StatusNoContent || recorder.Body.Len() != 0 {
		t.Fatalf("ready = %d %q, want 204 and no body", recorder.Code, recorder.Body)
	}
	stored := h.stored(token)
	if stored.State != supervise.StateReady || stored.Locator == nil {
		t.Fatalf("stored %+v, want the claim ready with its process", stored)
	}
	before := time.Now().Add(-time.Minute)
	if len(*h.reported) != 1 {
		t.Fatalf("told of %d reports, want one", len(*h.reported))
	}
	got := (*h.reported)[0]
	if got.ReportedAt.Before(before) || got.ReportedAt.Location() != time.UTC {
		t.Errorf("reportedAt = %v, want now in UTC", got.ReportedAt)
	}
	got.ReportedAt = time.Time{}
	want := capabilities.Report{
		Claim: token, Generation: registered.Generation, Locator: *stored.Locator,
		MeasuredAt: measured, ElapsedMs: 1200,
		Rows: []capabilities.Row{
			{Name: capabilities.Subagents, OK: true, Detail: "3 task agents discovered"},
			{Name: capabilities.WebSearch, OK: true, Detail: "web_search is active"},
			{Name: capabilities.MCP, OK: true, Detail: "no MCP server is configured"},
			{Name: capabilities.RepositoryExtensions, OK: true, Detail: "2 extension paths discovered"},
			{Name: capabilities.DispatchEnvoyTools, OK: false, Detail: "not reported by this session"},
			{Name: capabilities.GitHub, OK: false, Detail: long[:capabilities.MaxReportDetail]},
		},
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("told of %+v, want %+v", got, want)
	}
}

// The report is handed to the daemon on the handler's decision context, which outlives the agent's
// connection (server.go, decision), never on the request's: a ready whose client hung up before
// the route answered — the plugin's retry after a timeout, a pod dying mid-boot — still has its
// report kept and persisted, where a request-scoped context would cancel the store write and
// leave the session unreported after a restart (LEGION-663, review round 1).
func TestReadyHandsTheCapabilityReportAContextTheAgentsDisconnectDoesNotCancel(t *testing.T) {
	h := newHarness(t)
	token, boot := h.launch("LEGION-208", claim.RoleImplementer)
	registered := h.registered(boot, "ses_implementer")
	encoded, err := json.Marshal(claim.ReadyRequest{
		ClaimToken: token, SessionID: "ses_implementer", Secret: registered.Secret, Generation: registered.Generation,
		Capabilities: &claim.CapabilityReport{
			MeasuredAt: time.Date(2026, 10, 10, 9, 0, 0, 0, time.UTC), ElapsedMs: 700,
			Rows: []claim.CapabilityRow{{Name: "github", OK: true, Detail: "gh viewer login: legion-implementer[bot]"}},
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	req := httptest.NewRequest(http.MethodPost, "/legion/v1/claims/ready", bytes.NewReader(encoded))
	// The agent's connection is gone before the handler runs: its request context is already done.
	hungUp, hangUp := context.WithCancel(context.Background())
	hangUp()
	recorder := httptest.NewRecorder()
	h.handler.ServeHTTP(recorder, req.WithContext(hungUp))

	if recorder.Code != http.StatusNoContent {
		t.Fatalf("ready = %d %q, want 204", recorder.Code, recorder.Body)
	}
	if got := *h.reported; len(got) != 1 || got[0].Claim != token {
		t.Fatalf("told of %+v, want the one report of %s", got, token)
	}
	if got := (*h.reportedContextErr)[0]; got != nil {
		t.Fatalf("the report was handed over on a context that is already done (%v); it must outlive the agent's connection", got)
	}
}

// A ready without a report — the controller's, or a plugin that measured nothing — tells the
// daemon no report, while the ready itself is taken as before.
func TestReadyWithoutACapabilityReportTellsTheDaemonNothing(t *testing.T) {
	h := newHarness(t)
	token, boot := h.launch("LEGION-208", claim.RoleArchitect)
	registered := h.registered(boot, "ses_architect")

	recorder := h.request(http.MethodPost, "/legion/v1/claims/ready", claim.ReadyRequest{
		ClaimToken: token, SessionID: "ses_architect", Secret: registered.Secret, Generation: registered.Generation,
	}, nil)

	if recorder.Code != http.StatusNoContent {
		t.Fatalf("ready = %d %q, want 204", recorder.Code, recorder.Body)
	}
	if got := *h.reported; len(got) != 0 {
		t.Fatalf("told of %+v, want no report", got)
	}
	if got := *h.readied; len(got) != 1 {
		t.Fatalf("ClaimReady told of %+v, want the one ready", got)
	}
}

// A boot's ready carries no capability report, and it is what sends the claim its first task
// (supervise's sendPending, which the machine runs when it takes the ready). So the route queues
// the publication of the issue's role sessions (Options.RoleHoldersChanged) before the machine
// takes the ready: the hook is told of the claim once, while the claim is still registered, with
// its issue and its role, and the ready is then taken as before.
func TestABootReadyQueuesTheRolePublicationBeforeTheMachineTakesIt(t *testing.T) {
	h := newHarness(t)
	token, boot := h.launch("LEGION-208", claim.RoleTester)
	registered := h.registered(boot, "ses_tester")

	recorder := h.request(http.MethodPost, "/legion/v1/claims/ready", claim.ReadyRequest{
		ClaimToken: token, SessionID: "ses_tester", Secret: registered.Secret, Generation: registered.Generation,
	}, nil)

	if recorder.Code != http.StatusNoContent {
		t.Fatalf("ready = %d %q, want 204", recorder.Code, recorder.Body)
	}
	got := *h.roleHolders
	if len(got) != 1 {
		t.Fatalf("RoleHoldersChanged was told of %d claims, want the one ready", len(got))
	}
	if c := got[0]; c.Token != token || c.Issue != "LEGION-208" || c.Role != claim.RoleTester || c.State != supervise.StateRegistered {
		t.Fatalf("RoleHoldersChanged was told of %s on %q as %s in state %s, want %s on LEGION-208 as the tester while it was still registered",
			c.Token, c.Issue, c.Role, c.State, token)
	}
	if stored := h.stored(token); stored.State != supervise.StateReady {
		t.Fatalf("stored state %s, want ready", stored.State)
	}
}

// A ready that carries a capability report is a live session's report at an idle tick, not a boot
// and not a role-regain, so it queues no publication: the boot's ready already did.
func TestAReadyWithACapabilityReportQueuesNothing(t *testing.T) {
	h := newHarness(t)
	token, boot := h.launch("LEGION-208", claim.RoleImplementer)
	registered := h.registered(boot, "ses_implementer")

	recorder := h.request(http.MethodPost, "/legion/v1/claims/ready", claim.ReadyRequest{
		ClaimToken: token, SessionID: "ses_implementer", Secret: registered.Secret, Generation: registered.Generation,
		Capabilities: &claim.CapabilityReport{
			MeasuredAt: time.Date(2026, 10, 10, 9, 0, 0, 0, time.UTC), ElapsedMs: 700,
			Rows: []claim.CapabilityRow{{Name: "github", OK: true, Detail: "gh viewer login: legion-implementer[bot]"}},
		},
	}, nil)

	if recorder.Code != http.StatusNoContent {
		t.Fatalf("ready = %d %q, want 204", recorder.Code, recorder.Body)
	}
	if got := *h.roleHolders; len(got) != 0 {
		t.Fatalf("RoleHoldersChanged was told of %+v, want nothing", got)
	}
}

// A ready whose publication the daemon could not queue is refused with 503, before the machine
// takes it: the claim stays registered and the task it holds is not sent, so no worker starts
// before its role is on its way to Dispatch. The plugin tries the ready again, and the ready
// after the store takes the queue is taken and sends the task.
func TestAReadyWhoseQueueFailsIsRefusedAndTakesNoTask(t *testing.T) {
	h := newHarness(t)
	token, boot := h.launch("LEGION-208", claim.RoleTester)
	registered := h.registered(boot, "ses_tester")
	conn := connected(h, token)
	machine, _ := h.supervisor.Machine(token)
	if err := machine.Handle(h.ctx, supervise.RequestDeliver{Claim: token, Task: "test LEGION-208", ID: "outbox:7", Generation: 1}); err != nil {
		t.Fatalf("deliver the tester's task: %v", err)
	}
	*h.roleHoldersErr = errors.New("the store refused the outbox write")
	ready := claim.ReadyRequest{
		ClaimToken: token, SessionID: "ses_tester", Secret: registered.Secret, Generation: registered.Generation,
	}

	recorder := h.request(http.MethodPost, "/legion/v1/claims/ready", ready, nil)

	if recorder.Code != http.StatusServiceUnavailable || !strings.Contains(recorder.Body.String(), "try the ready again") {
		t.Fatalf("ready = %d %q, want 503 that says to try the ready again", recorder.Code, recorder.Body)
	}
	settled(h, token)
	if stored := h.stored(token); stored.State != supervise.StateRegistered {
		t.Fatalf("stored state %s, want the claim still registered", stored.State)
	}
	if prompts := conn.Prompts(); len(prompts) != 0 {
		t.Fatalf("the connection was sent %#v, want nothing: the refused ready takes no task", prompts)
	}

	*h.roleHoldersErr = nil
	if recorder := h.request(http.MethodPost, "/legion/v1/claims/ready", ready, nil); recorder.Code != http.StatusNoContent {
		t.Fatalf("the ready tried again = %d %q, want 204", recorder.Code, recorder.Body)
	}
	settled(h, token)
	if prompts := conn.Prompts(); len(prompts) != 1 || prompts[0].DeliveryID != "outbox:7" {
		t.Fatalf("the connection was sent %#v, want the tester's one task", prompts)
	}
	if got := *h.roleHolders; len(got) != 2 {
		t.Fatalf("RoleHoldersChanged was told of %d readies, want both", len(got))
	}
}

// A ready and the agent's plugin's retries of it are one chain, counted once (supervise's
// countReady), and the route takes part in that chain twice. Its own 503, for a role publication
// the daemon could not queue, is one of the chain's failed answers
// (supervise.Machine.ReadyFailedAtRoute), so the plugin's retry of the 503 is read against it;
// and it dates each ready where it accepts it, before its own work
// (supervise.RequestReady.Arrived), so a retry it accepted inside the plugin's bound is the
// plugin's retry however late that work hands it to the machine.
//
// The chain is the claim's first ready, whose own write fails for a passing fault, so the route
// answers it 500, and which a probe's decision then lands and counts. 35 s after that 500 the
// route answers the plugin's first retry 503; 30 s after the 503 it accepts the second retry,
// whose queue of the role publication then takes a minute. The plugin waits at most 40 s after a
// failed answer (supervise's readyRetryBound), so the route accepts the second retry past the
// bound of the 500 and inside the 503's, and the machine takes it past both: it counts nothing
// only where the route recorded its 503 and dated the ready where it accepted it.
func TestAReadyRetryTheRouteAcceptedInsideTheBoundOfItsOwn503CountsNothing(t *testing.T) {
	h, clock := newSteppedHarness(t)
	writes := failingClaimWrites(h)
	token, boot := h.launch("LEGION-208", claim.RoleImplementer)
	registered := h.registered(boot, "ses_implementer")
	machine, _ := h.supervisor.Machine(token)
	ready := func() *httptest.ResponseRecorder {
		t.Helper()
		return h.request(http.MethodPost, "/legion/v1/claims/ready", claim.ReadyRequest{
			ClaimToken: token, SessionID: "ses_implementer", Secret: registered.Secret, Generation: registered.Generation,
		}, nil)
	}

	// Attempt 1: the ready's own write fails, the route answers 500, and a probe's decision then
	// lands the write the ready owed, which counts the chain's ready.
	writes.refusing(func(c supervise.Claim) bool { return c.State == supervise.StateReady })
	if recorder := ready(); recorder.Code != http.StatusInternalServerError {
		t.Fatalf("the ready whose write failed = %d %q, want 500, which the plugin retries", recorder.Code, recorder.Body)
	}
	failed := clock.Now()
	writes.refusing(func(supervise.Claim) bool { return false })
	loc := machine.Claim().Locator
	if loc == nil {
		t.Fatal("the registered claim records no process to probe")
	}
	if err := machine.Handle(h.ctx, supervise.RuntimeObservation{Observation: runtime.Observation{Locator: *loc, Kind: runtime.Alive, At: failed}}); err != nil {
		t.Fatalf("probe the process: %v", err)
	}
	if stored := h.stored(token); stored.State != supervise.StateReady {
		t.Fatalf("the row holds %s after the probe's decision, want %s: its repair lands the owed write", stored.State, supervise.StateReady)
	}
	if got := machine.View().Readies; got != 1 {
		t.Fatalf("the view counts %d readies once the owed write landed, want 1, or this proves nothing", got)
	}

	// Attempt 2, 35 s after the 500: the route answers 503 itself.
	clock.set(failed.Add(35 * time.Second))
	*h.roleHoldersErr = errors.New("the store refused the outbox write")
	if recorder := ready(); recorder.Code != http.StatusServiceUnavailable {
		t.Fatalf("the ready whose queue failed = %d %q, want 503", recorder.Code, recorder.Body)
	}
	*h.roleHoldersErr = nil

	// Attempt 3, 30 s after the 503, whose queue takes a minute before the machine takes it.
	clock.set(failed.Add(65 * time.Second))
	*h.roleHoldersQueuing = func() { clock.set(clock.Now().Add(time.Minute)) }
	if recorder := ready(); recorder.Code != http.StatusNoContent {
		t.Fatalf("the plugin's last retry = %d %q, want 204", recorder.Code, recorder.Body)
	}
	if got := len(*h.roleHolders); got != 3 {
		t.Fatalf("RoleHoldersChanged was told of %d readies, want the 3 attempts, or this proves nothing", got)
	}
	if got := machine.View().Readies; got != 1 {
		t.Fatalf("the view counts %d readies after the plugin's last retry, want the chain's 1: the route accepted that retry inside the bound of its own 503", got)
	}
}

// ready and exit are the agent's own requests: each carries the secret its registration issued,
// the generation it runs at, and the session it is — and each refusal is the one that failed.
func TestReadyAndExitRefuseWhatTheyCannotAuthenticateOrFence(t *testing.T) {
	for _, route := range []string{"ready", "exit"} {
		t.Run(route, func(t *testing.T) {
			h := newHarness(t)
			token, boot := h.launch("LEGION-208", claim.RoleImplementer)
			registered := h.registered(boot, "ses_implementer")
			send := func(token claim.Token, session, secret string, generation uint64) *httptest.ResponseRecorder {
				body := map[string]any{"claimToken": token, "sessionId": session, "secret": secret, "generation": generation}
				if route == "exit" {
					body["reason"] = "phase complete"
				}
				return h.request(http.MethodPost, "/legion/v1/claims/"+route, body, nil)
			}

			wantRefusal(t, send(token, "ses_implementer", "not the secret", 1), http.StatusForbidden, "Invalid session secret")
			wantRefusal(t, send("legion-legion-legion-999-tester", "ses_implementer", registered.Secret, 1),
				http.StatusForbidden, "Invalid session secret")
			wantRefusal(t, send(token, "ses_other", registered.Secret, 1), http.StatusConflict, claim.SameAgentRefusal.Message)

			// The death revoked the first launch's secret: before the relaunch registers, the old
			// process's secret authenticates nothing.
			boot = h.relaunch(token)
			wantRefusal(t, send(token, "ses_implementer", registered.Secret, 1), http.StatusForbidden, "Invalid session secret")
			if stored := h.stored(token); stored.State != supervise.StateLaunching || stored.Generation != 2 {
				t.Errorf("stored %s at generation %d, want the relaunch untouched by the refused %s", stored.State, stored.Generation, route)
			}
			// Once the relaunch registers, its secret with the first launch's generation is fenced.
			relaunched := h.registered(boot, "ses_implementer")
			wantRefusal(t, send(token, "ses_implementer", relaunched.Secret, 1), http.StatusConflict, "Stale generation")
		})
	}
}

// A worker's exit ends its claim, and the process with it: the claim is released at the process it
// records.
func TestAWorkerExitReleasesAndRetiresTheClaim(t *testing.T) {
	h := newHarness(t)
	token, boot := h.launch("LEGION-208", claim.RoleReviewer)
	registered := h.registered(boot, "ses_reviewer")
	launched := h.stored(token).Locator
	if launched == nil {
		t.Fatal("the launched claim records no process")
	}

	recorder := h.request(http.MethodPost, "/legion/v1/claims/exit", claim.ExitRequest{
		ClaimToken: token, SessionID: "ses_reviewer", Secret: registered.Secret, Generation: 1, Reason: "phase complete",
	}, nil)

	if recorder.Code != http.StatusNoContent {
		t.Fatalf("exit = %d, want 204; body %s", recorder.Code, recorder.Body)
	}
	if stored := h.stored(token); stored.State != supervise.StateRetired || stored.Locator != nil {
		t.Fatalf("stored %+v, want the claim retired with no process", stored)
	}
	if releases := h.runtime.CallsOf("Release"); len(releases) != 1 || releases[0].Released.Claim != token ||
		!reflect.DeepEqual(releases[0].Released.Locator, launched) {
		t.Errorf("the worker's exit released %+v, want %s released once at %+v", releases, token, *launched)
	}
}

// Nothing in the register flow depends on the shim's hello: an agent whose registration
// overtakes its shim's hello still registers.
func TestRegisterBeforeTheHelloRegisters(t *testing.T) {
	h := newHarness(t)
	token, boot := h.launch("LEGION-208", claim.RoleArchitect)
	if state := h.stored(token).State; state != supervise.StateLaunching {
		t.Fatalf("precondition: stored state %s, want launching", state)
	}
	h.registered(boot, "ses_architect")
	if loc := h.stored(token).Locator; loc == nil || loc.Runtime != runtime.RuntimeTmux {
		t.Fatalf("stored locator %+v, want the launch's", loc)
	}
}
