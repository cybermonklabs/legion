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

	"github.com/cybermonklabs/legion/packages/daemon/internal/capabilities"
	"github.com/cybermonklabs/legion/packages/daemon/internal/claim"
	"github.com/cybermonklabs/legion/packages/daemon/internal/config"
	"github.com/cybermonklabs/legion/packages/daemon/internal/runtime"
	"github.com/cybermonklabs/legion/packages/daemon/internal/store"
	"github.com/cybermonklabs/legion/packages/daemon/internal/supervise"
)

func secretHash(secret string) []byte {
	sum := sha256.Sum256([]byte(secret))
	return sum[:]
}

func TestRegisterIssuesASecretWhoseHashIsStoredBeforeTheResponse(t *testing.T) {
	t.Parallel()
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

func TestAnAgentRunRegistersItsConversationWithoutATranscript(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	token, boot := h.launch("LEGION-208", claim.RoleImplementer)
	h.handler = NewServer("127.0.0.1", 8437, Options{
		Steps: config.DesignGateRootIssues.Steps(), Supervisor: h.supervisor, BootTokens: h.tokens,
		Project: testProject, Controller: h.store,
		AgentRun: func(got claim.Token, generation uint64) bool { return got == token && generation == 1 },
	}).Handler
	recorder := h.request(http.MethodPost, "/legion/v1/claims/register", claim.RegisterRequest{
		BootToken: boot, SessionID: "9f1c2d3e-4a5b-4c6d-8e7f-0a1b2c3d4e5f", AgentID: "agent-1",
		PluginContract: DaemonAPIVersion(),
	}, nil)
	if recorder.Code != http.StatusOK {
		t.Fatalf("register = %d, body %s; want the conversation saved without a transcript", recorder.Code, recorder.Body)
	}
	if got := h.stored(token); got.Session != "9f1c2d3e-4a5b-4c6d-8e7f-0a1b2c3d4e5f" || got.SessionFile != "" {
		t.Fatalf("stored session = %q, transcript = %q", got.Session, got.SessionFile)
	}
}

func TestRegisterRecordsThePluginContractAndTheOperatorViewShowsIt(t *testing.T) {
	t.Parallel()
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

func TestRegisterAnswersAnEmptyPromptAgentsListWhenTheDaemonHasNone(t *testing.T) {
	t.Parallel()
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
	t.Parallel()
	h := newHarness(t)
	h.launch("LEGION-208", claim.RoleArchitect)

	wantRefusal(t, h.register("a token nothing minted", "ses_architect"), http.StatusForbidden, "Invalid boot token")
}

func TestRegisterRefusesTheBootTokenOfALaunchTheClaimHasReplaced(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	token, first := h.launch("LEGION-208", claim.RoleImplementer)
	h.relaunch(token)

	wantRefusal(t, h.register(first, "ses_implementer"), http.StatusConflict, "Stale generation")
	if stored := h.stored(token); stored.Session != "" || stored.CapabilityHash != nil {
		t.Errorf("the refused registration was recorded: %+v", stored)
	}
}

func TestRegisterRefusesAnotherSessionOnAClaimThatRecordedOne(t *testing.T) {
	t.Parallel()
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

func TestTheRecordedSessionRegisteringAgainIsReissuedASecret(t *testing.T) {
	t.Parallel()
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

func TestRegisterAnswers500AndNoSecretWhenTheStoreRefusesTheWrite(t *testing.T) {
	t.Parallel()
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

func TestRegisterOnAClosedTreesClaimIsRefusedWithTheMachinesReason(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	token, boot := h.launch("LEGION-208", claim.RoleArchitect)
	m, _ := h.supervisor.Machine(token)
	if err := m.Handle(h.ctx, supervise.RequestTreeClose{Claim: token}); err != nil {
		t.Fatalf("close: %v", err)
	}
	if state := h.stored(token).State; state != supervise.StateQueued {
		t.Fatalf("the closed root is %s, want queued: the case's own premise", state)
	}

	wantRefusal(t, h.register(boot, "ses_architect"), http.StatusConflict,
		"register refused: the claim is queued (no launch has minted a boot token)")
}

func TestClaimRoutesRefuseABodyTheyDoNotRead(t *testing.T) {
	t.Parallel()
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
	t.Parallel()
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

func TestReadyOfTheClaimsSessionTellsTheWorkflow(t *testing.T) {
	t.Parallel()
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

func TestReadyWithACapabilityReportTellsTheDaemonTheNormalisedReport(t *testing.T) {
	t.Parallel()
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

func TestReadyHandsTheCapabilityReportAContextTheAgentsDisconnectDoesNotCancel(t *testing.T) {
	t.Parallel()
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

func TestReadyWithoutACapabilityReportTellsTheDaemonNothing(t *testing.T) {
	t.Parallel()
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

func TestABootReadyQueuesTheRolePublicationBeforeTheMachineTakesIt(t *testing.T) {
	t.Parallel()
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

func TestAReadyWithACapabilityReportQueuesNothing(t *testing.T) {
	t.Parallel()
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

func TestAReadyWhoseQueueFailsIsRefusedAndTakesNoTask(t *testing.T) {
	t.Parallel()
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

func TestReadyAndExitRefuseWhatTheyCannotAuthenticateOrFence(t *testing.T) {
	t.Parallel()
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

			boot = h.relaunch(token)
			wantRefusal(t, send(token, "ses_implementer", registered.Secret, 1), http.StatusForbidden, "Invalid session secret")
			if stored := h.stored(token); stored.State != supervise.StateLaunching || stored.Generation != 2 {
				t.Errorf("stored %s at generation %d, want the relaunch untouched by the refused %s", stored.State, stored.Generation, route)
			}
			relaunched := h.registered(boot, "ses_implementer")
			wantRefusal(t, send(token, "ses_implementer", relaunched.Secret, 1), http.StatusConflict, "Stale generation")
		})
	}
}

func TestAWorkerExitReleasesAndRetiresTheClaim(t *testing.T) {
	t.Parallel()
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
	if stored := h.stored(token); stored.State != supervise.StateQueued || stored.Locator != nil {
		t.Fatalf("stored %+v, want the claim retired with no process", stored)
	}
	if releases := h.runtime.CallsOf("Release"); len(releases) != 1 || releases[0].Released.Claim != token ||
		!reflect.DeepEqual(releases[0].Released.Locator, launched) {
		t.Errorf("the worker's exit released %+v, want %s released once at %+v", releases, token, *launched)
	}
}

func TestRegisterBeforeTheHelloRegisters(t *testing.T) {
	t.Parallel()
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
