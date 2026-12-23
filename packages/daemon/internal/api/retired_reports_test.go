package api

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/supervise"
)

// retire closes the claim's issue through its machine, which retires the claim.
func (h *harness) retire(token claim.Token) {
	h.t.Helper()
	machine, ok := h.supervisor.Machine(token)
	if !ok {
		h.t.Fatal("claim has no machine")
	}
	if err := machine.Handle(h.ctx, supervise.RequestIssueClose{Claim: token}); err != nil {
		h.t.Fatalf("retire claim: %v", err)
	}
}

// evict removes the claim's machine from the supervisor's memory and leaves the stored claim, as
// a daemon that evicts claims from memory will.
func (h *harness) evict(token claim.Token) {
	h.supervisor.mu.Lock()
	defer h.supervisor.mu.Unlock()
	delete(h.supervisor.machines, token)
}

func secretClaimReport(h *harness, route string, token claim.Token, session, secret string, generation uint64) *httptest.ResponseRecorder {
	h.t.Helper()
	return h.request(http.MethodPost, "/legion/v1/claims/"+route,
		secretClaimReportBody(h.t, route, token, session, secret, generation), nil)
}

func secretClaimReportBody(t *testing.T, route string, token claim.Token, session, secret string, generation uint64) any {
	t.Helper()
	switch route {
	case "activity":
		return claim.ActivityRequest{ClaimToken: token, SessionID: session, Secret: secret,
			Activity: claim.SessionActivity{At: time.Unix(1, 0).UTC()}}
	case "turn-outcome":
		return claim.TurnOutcomeRequest{ClaimToken: token, SessionID: session, Secret: secret,
			Generation: generation, Sequence: 1, Outcome: claim.TurnClean}
	case "owed":
		return OwedRequest{ClaimToken: token, SessionID: session, Secret: secret}
	default:
		t.Fatalf("unknown report route %q", route)
		return nil
	}
}

func TestSuspendedClaimRetainsLastLaunchSecretOnRetirement(t *testing.T) {
	h := newHarness(t)
	const session = "ses_report"
	token, boot := h.launch("LEGION-208", claim.RoleImplementer)
	registered := h.registered(boot, session)
	h.suspend(token)
	if got := h.stored(token); got.State != supervise.StateSuspended || len(got.CapabilityHash) != 0 {
		t.Fatal("suspension did not clear the live capability")
	}
	wantRefusal(t, secretClaimReport(h, "owed", token, session, registered.Secret, registered.Generation),
		claim.InvalidSecret.Status, claim.InvalidSecret.Message)
	h.retire(token)
	h.evict(token)
	for _, route := range []string{"activity", "turn-outcome", "owed"} {
		t.Run(route, func(t *testing.T) {
			got := secretClaimReport(h, route, token, session, registered.Secret, registered.Generation)
			if route == "owed" {
				if got.Code != http.StatusOK || strings.TrimSpace(got.Body.String()) != `{"owes":false,"work":""}` {
					t.Fatalf("owed = %d %s, want 200 with nothing owed", got.Code, got.Body)
				}
			} else {
				refused(t, got, http.StatusConflict, claim.RetiredClaimCode)
			}
		})
	}
}

func TestTerminalClaimRejectsTheRetainedSecretOfAnEarlierGeneration(t *testing.T) {
	h := newHarness(t)
	const session = "ses_report"
	token, boot := h.launch("LEGION-208", claim.RoleImplementer)
	registered := h.registered(boot, session)
	h.retire(token)
	h.evict(token)
	refused(t, secretClaimReport(h, "activity", token, session, registered.Secret, registered.Generation),
		http.StatusConflict, claim.RetiredClaimCode)
	// An older daemon updates the generation without writing the retained credential columns.
	if _, err := h.store.Pool().Exec(h.ctx, `update claims set generation = generation + 1 where token = $1`, string(token)); err != nil {
		t.Fatal(err)
	}
	for _, route := range []string{"activity", "turn-outcome", "owed"} {
		t.Run(route, func(t *testing.T) {
			wantRefusal(t, secretClaimReport(h, route, token, session, registered.Secret, registered.Generation+1),
				claim.InvalidSecret.Status, claim.InvalidSecret.Message)
		})
	}
}

func TestUnauthenticatedClaimReportsGiveTheSameStoreFailure(t *testing.T) {
	h := newHarness(t)
	const session = "ses_report"
	live, liveBoot := h.launch("LEGION-208", claim.RoleImplementer)
	registered := h.registered(liveBoot, session)
	retired, retiredBoot := h.launch("LEGION-209", claim.RoleImplementer)
	h.registered(retiredBoot, "ses_retired")
	h.retire(retired)
	unheld, unheldBoot := h.launch("LEGION-210", claim.RoleImplementer)
	h.registered(unheldBoot, "ses_unheld")
	h.retire(unheld)
	h.evict(unheld)
	unknown, err := claim.NewToken(testProject, "LEGION-999", claim.RoleImplementer)
	if err != nil {
		t.Fatal(err)
	}
	for _, route := range []string{"activity", "turn-outcome", "owed"} {
		t.Run(route, func(t *testing.T) {
			request := func(token claim.Token, recipient string) *httptest.ResponseRecorder {
				t.Helper()
				body, err := json.Marshal(secretClaimReportBody(t, route, token, recipient, "wrong secret", registered.Generation))
				if err != nil {
					t.Fatal(err)
				}
				ctx, cancel := context.WithCancel(context.Background())
				defer cancel()
				h.supervisor.beforeMachine = cancel
				req := httptest.NewRequest(http.MethodPost, "/legion/v1/claims/"+route, bytes.NewReader(body)).WithContext(ctx)
				recorder := httptest.NewRecorder()
				h.handler.ServeHTTP(recorder, req)
				return recorder
			}
			want := request(unknown, session)
			if want.Code != http.StatusInternalServerError {
				t.Fatalf("unknown claim returned %d %s during store failure, want 500", want.Code, want.Body)
			}
			for _, tc := range []struct {
				name, session string
				token         claim.Token
			}{
				{"held live", session, live}, {"held retired", "ses_retired", retired}, {"unheld retired", "ses_unheld", unheld},
			} {
				got := request(tc.token, tc.session)
				if got.Code != want.Code || !bytes.Equal(got.Body.Bytes(), want.Body.Bytes()) {
					t.Errorf("%s = %d %s, want %d %s (unknown claim during store failure)",
						tc.name, got.Code, got.Body, want.Code, want.Body)
				}
			}
		})
	}
}

func TestClaimReportsHideTerminalStateWithoutSecret(t *testing.T) {
	h := newHarness(t)
	live, liveBoot := h.launch("LEGION-208", claim.RoleImplementer)
	liveRegistration := h.registered(liveBoot, "ses_live")
	retired, retiredBoot := h.launch("LEGION-209", claim.RoleImplementer)
	retiredRegistration := h.registered(retiredBoot, "ses_retired")
	h.retire(retired)
	failed, failedBoot := h.launch("LEGION-210", claim.RoleImplementer)
	failedRegistration := h.registered(failedBoot, "ses_failed")
	report, answer := h.turnOutcome(claim.TurnOutcomeRequest{
		ClaimToken: failed, SessionID: "ses_failed", Secret: failedRegistration.Secret,
		Generation: failedRegistration.Generation, Sequence: 1, Outcome: claim.TurnRefused,
		Message: "400 the provider refused the turn", HTTPStatus: http.StatusBadRequest, Unprompted: true,
	})
	if report.Code != http.StatusOK || !answer.Failed {
		t.Fatalf("could not fail the claim: %d %s", report.Code, report.Body)
	}
	unknown, err := claim.NewToken(testProject, "LEGION-999", claim.RoleImplementer)
	if err != nil {
		t.Fatal(err)
	}
	check := func(t *testing.T, token claim.Token, session string, generation uint64) {
		t.Helper()
		for _, route := range []string{"activity", "turn-outcome", "owed"} {
			for _, credential := range []struct {
				name, secret string
				status       int
				message      string
			}{
				{"missing", "", http.StatusBadRequest, "secret is required"},
				{"wrong", "wrong secret", claim.InvalidSecret.Status, claim.InvalidSecret.Message},
			} {
				want := secretClaimReport(h, route, unknown, session, credential.secret, generation)
				wantRefusal(t, want, credential.status, credential.message)
				got := secretClaimReport(h, route, token, session, credential.secret, generation)
				if got.Code != want.Code || !bytes.Equal(got.Body.Bytes(), want.Body.Bytes()) {
					t.Errorf("%s with %s secret = %d %s, want %d %s (unknown claim)",
						route, credential.name, got.Code, got.Body, want.Code, want.Body)
				}
			}
		}
	}
	t.Run("live", func(t *testing.T) { check(t, live, "ses_live", liveRegistration.Generation) })
	t.Run("failed", func(t *testing.T) { check(t, failed, "ses_failed", failedRegistration.Generation) })
	t.Run("retired in memory", func(t *testing.T) { check(t, retired, "ses_retired", retiredRegistration.Generation) })
	h.evict(retired)
	t.Run("retired in store", func(t *testing.T) { check(t, retired, "ses_retired", retiredRegistration.Generation) })
}

func TestRetiredClaimReportsRequireTheLaunchSecret(t *testing.T) {
	h := newHarness(t)
	const session = "ses_report"
	token, boot := h.launch("LEGION-208", claim.RoleImplementer)
	first := h.registered(boot, session)
	current := h.registered(boot, session)
	h.retire(token)
	check := func(t *testing.T) {
		for _, route := range []string{"activity", "turn-outcome"} {
			refused(t, secretClaimReport(h, route, token, session, current.Secret, current.Generation),
				http.StatusConflict, claim.RetiredClaimCode)
			wantRefusal(t, secretClaimReport(h, route, token, session, first.Secret, current.Generation),
				claim.InvalidSecret.Status, claim.InvalidSecret.Message)
		}
	}
	t.Run("held", check)
	h.evict(token)
	t.Run("stored", check)
	t.Run("retired before the upgrade", func(t *testing.T) {
		legacy, registration := retiredBeforeTerminalHash(t, h)
		for _, route := range []string{"activity", "turn-outcome"} {
			wantRefusal(t, secretClaimReport(h, route, legacy, "ses_legacy", registration.Secret, registration.Generation),
				claim.InvalidSecret.Status, claim.InvalidSecret.Message)
		}
	})
}

func retiredBeforeTerminalHash(t *testing.T, h *harness) (claim.Token, claim.RegisterResponse) {
	t.Helper()
	token, boot := h.launch("LEGION-209", claim.RoleImplementer)
	registration := h.registered(boot, "ses_legacy")
	c := h.stored(token)
	h.evict(token)
	c.State, c.Locator, c.CapabilityHash = supervise.StateRetired, nil, nil
	if err := h.store.PutClaim(h.ctx, c); err != nil {
		t.Fatalf("store a pre-upgrade retired claim: %v", err)
	}
	return token, registration
}

func TestTerminalClaimOwedRequiresSecretAndRecordedSession(t *testing.T) {
	t.Run("retired", retiredClaimOwesNothingToItsSession)
	t.Run("failed", failedClaimOwesNothingToItsSession)
	t.Run("retired before the upgrade", func(t *testing.T) {
		h := newHarness(t)
		token, registration := retiredBeforeTerminalHash(t, h)
		req := OwedRequest{ClaimToken: token, SessionID: "ses_legacy", Secret: registration.Secret}
		got := askOwed(h, req)
		unknown, err := claim.NewToken(testProject, "LEGION-999", claim.RoleImplementer)
		if err != nil {
			t.Fatal(err)
		}
		req.ClaimToken = unknown
		want := askOwed(h, req)
		wantRefusal(t, want, claim.InvalidSecret.Status, claim.InvalidSecret.Message)
		if got.Code != want.Code || !bytes.Equal(got.Body.Bytes(), want.Body.Bytes()) {
			t.Errorf("pre-upgrade owed = %d %s, want %d %s (unknown claim)", got.Code, got.Body, want.Code, want.Body)
		}
	})
}

func retiredClaimOwesNothingToItsSession(t *testing.T) {
	h := newHarness(t)
	token, boot := h.launch("LEGION-208", claim.RoleImplementer)
	registered := h.registered(boot, "ses_implementer")
	request := OwedRequest{ClaimToken: token, SessionID: "ses_implementer", Secret: registered.Secret}
	wrong := request
	wrong.Secret = "wrong secret"
	wantRefusal(t, h.request(http.MethodPost, "/legion/v1/claims/owed", wrong, nil), claim.InvalidSecret.Status, claim.InvalidSecret.Message)
	h.retire(token)
	if got := h.stored(token); got.State != supervise.StateRetired || got.Session != request.SessionID {
		t.Fatalf("claim after close = %+v, want retired with its session", got)
	}
	check := func(report OwedRequest) {
		t.Helper()
		recorder := h.request(http.MethodPost, "/legion/v1/claims/owed", report, nil)
		if recorder.Code != http.StatusOK {
			t.Fatalf("owed = %d %s, want 200", recorder.Code, recorder.Body)
		}
		var answer OwedResponse
		decodeInto(t, recorder, &answer)
		if answer.Owes || answer.Work != "" || answer.Architect != "" {
			t.Fatalf("owed = %+v, want nothing owed", answer)
		}
	}
	check(request)
	wantRefusal(t, askOwed(h, wrong), claim.InvalidSecret.Status, claim.InvalidSecret.Message)
	otherSession := request
	otherSession.SessionID = "ses_other"
	wantRefusal(t, h.request(http.MethodPost, "/legion/v1/claims/owed", otherSession, nil), claim.InvalidSecret.Status, claim.InvalidSecret.Message)
	h.evict(token)
	check(request)
	wantRefusal(t, askOwed(h, wrong), claim.InvalidSecret.Status, claim.InvalidSecret.Message)
	wantRefusal(t, h.request(http.MethodPost, "/legion/v1/claims/owed", otherSession, nil), claim.InvalidSecret.Status, claim.InvalidSecret.Message)
	unknown := request
	unknown.ClaimToken = "legion-legion-legion-999-implementer"
	wantRefusal(t, h.request(http.MethodPost, "/legion/v1/claims/owed", unknown, nil), claim.InvalidSecret.Status, claim.InvalidSecret.Message)

	foreign, err := claim.NewToken("outside", "LEGION-999", claim.RoleImplementer)
	if err != nil {
		t.Fatal(err)
	}
	if err := h.store.PutClaim(h.ctx, supervise.Claim{
		Token: foreign, Project: "outside", Tree: "LEGION-999", Issue: "LEGION-999",
		Role: claim.RoleImplementer, State: supervise.StateRetired, Session: request.SessionID,
		Generation: registered.Generation, TerminalCapabilityGeneration: registered.Generation,
		TerminalCapabilityHash: capabilityHash(request.Secret),
	}); err != nil {
		t.Fatalf("store another project's retired claim: %v", err)
	}
	otherProject := request
	otherProject.ClaimToken = foreign
	wantRefusal(t, h.request(http.MethodPost, "/legion/v1/claims/owed", otherProject, nil), claim.InvalidSecret.Status, claim.InvalidSecret.Message)
}

// The boot-token outcome of a retired claim the daemon still holds is
// TestBootOutcomeOfAnInMemoryRetiredClaimNamesTheRetirement; this is the claim after its machine
// has left memory.
func TestRetiredBootOutcomeNamesRetirementAfterItsMachineLeavesMemory(t *testing.T) {
	h := newHarness(t)
	token, boot := h.launch("LEGION-208", claim.RoleImplementer)
	h.registered(boot, "ses_implementer")
	h.retire(token)
	h.evict(token)
	request := claim.TurnOutcomeRequest{BootToken: boot, Generation: 1, Sequence: 1, Outcome: claim.TurnClean}
	recorder, _ := h.turnOutcome(request)
	refused(t, recorder, http.StatusConflict, "CLAIM_RETIRED")
	// A report for another generation is not the current launch's, so the retirement is not named:
	// it is refused as a stale generation, as it is while the machine is held.
	other := request
	other.Generation = 2
	recorder, _ = h.turnOutcome(other)
	wantRefusal(t, recorder, claim.StaleGeneration.Status, claim.StaleGeneration.Message)
	request.BootToken = "not a boot token"
	recorder, _ = h.turnOutcome(request)
	wantRefusal(t, recorder, claim.InvalidBootToken.Status, claim.InvalidBootToken.Message)
	foreign, err := claim.NewToken("outside", "LEGION-999", claim.RoleImplementer)
	if err != nil {
		t.Fatal(err)
	}
	const foreignBoot = "foreign boot token"
	if err := h.store.PutClaim(h.ctx, supervise.Claim{
		Token: foreign, Project: "outside", Tree: "LEGION-999", Issue: "LEGION-999",
		Role: claim.RoleImplementer, State: supervise.StateRetired, Generation: 1,
		BootTokenHash: supervise.HashBootToken(foreignBoot), Session: "ses_other",
	}); err != nil {
		t.Fatalf("store another project's retired claim: %v", err)
	}
	request.BootToken = foreignBoot
	recorder, _ = h.turnOutcome(request)
	wantRefusal(t, recorder, claim.InvalidBootToken.Status, claim.InvalidBootToken.Message)
	if got := h.stored(token).TurnOutcomes; len(got) != 0 {
		t.Fatalf("retired claim recorded outcomes: %+v", got)
	}
}

// The store branches of the owed read and of the boot-token outcome answer a retired claim alone. A
// live claim whose machine the daemon no longer holds keeps its refusals: the owed read from its
// recorded session with a wrong secret, and its current boot token for its own generation.
func TestALiveClaimWithNoMachineKeepsItsRefusals(t *testing.T) {
	h := newHarness(t)
	token, boot := h.launch("LEGION-208", claim.RoleImplementer)
	registered := h.registered(boot, "ses_implementer")
	h.evict(token)
	if got := h.stored(token); got.State == supervise.StateRetired || got.Session != "ses_implementer" || got.Generation != registered.Generation {
		t.Fatalf("stored claim = %+v, want a live claim with its session at generation %d", got, registered.Generation)
	}
	owed := OwedRequest{ClaimToken: token, SessionID: "ses_implementer", Secret: "wrong secret"}
	wantRefusal(t, h.request(http.MethodPost, "/legion/v1/claims/owed", owed, nil), claim.InvalidSecret.Status, claim.InvalidSecret.Message)
	recorder, _ := h.turnOutcome(claim.TurnOutcomeRequest{
		BootToken: boot, Generation: registered.Generation, Sequence: 1, Outcome: claim.TurnClean,
	})
	wantRefusal(t, recorder, claim.InvalidBootToken.Status, claim.InvalidBootToken.Message)
}

// A boot token can be replaced after it resolves but before the retired row is read.
func TestRetiredBootOutcomeDoesNotAcceptAReplacedLaunch(t *testing.T) {
	h := newHarness(t)
	token, boot := h.launch("LEGION-208", claim.RoleImplementer)
	h.registered(boot, "ses_implementer")
	h.retire(token)
	h.supervisor.beforeMachine = func() {
		h.evict(token)
		if _, err := h.store.Pool().Exec(h.ctx, `update claims set generation = 2, boot_token_hash = $2 where token = $1`,
			string(token), supervise.HashBootToken("new boot token")); err != nil {
			t.Fatalf("replace the launch: %v", err)
		}
	}
	recorder, _ := h.turnOutcome(claim.TurnOutcomeRequest{
		BootToken: boot, Generation: 1, Sequence: 1, Outcome: claim.TurnClean,
	})
	wantRefusal(t, recorder, claim.InvalidBootToken.Status, claim.InvalidBootToken.Message)
}

// A failed claim the daemon no longer holds is not answered from the store: the failed-claim
// answer stays a claim in memory's, as the owed route's doc says.
func TestAFailedClaimWithNoMachineIsRefusedItsOwedRead(t *testing.T) {
	h := newHarness(t)
	token, _ := h.launch("LEGION-208", claim.RoleImplementer)
	if _, err := h.store.Pool().Exec(h.ctx, `update claims set state = 'failed' where token = $1`, string(token)); err != nil {
		t.Fatalf("fail the stored claim: %v", err)
	}
	h.evict(token)
	if got := h.stored(token); got.State != supervise.StateFailed || got.Session != "" {
		t.Fatalf("stored = %s session %q, want failed with no session", got.State, got.Session)
	}
	wantRefusal(t, askOwed(h, OwedRequest{ClaimToken: token, SessionID: "ses_any", Secret: "s"}), claim.InvalidSecret.Status, claim.InvalidSecret.Message)
}

func failedClaimOwesNothingToItsSession(t *testing.T) {
	h := newHarness(t)
	token, boot := h.launch("LEGION-208", claim.RoleImplementer)
	first := h.registered(boot, "ses_implementer")
	registered := h.registered(boot, "ses_implementer")
	recorder, answer := h.turnOutcome(claim.TurnOutcomeRequest{
		ClaimToken: token, SessionID: "ses_implementer", Secret: registered.Secret,
		Generation: registered.Generation, Sequence: 1, Outcome: claim.TurnRefused,
		Message: "400 the provider refused the turn", HTTPStatus: http.StatusBadRequest, Unprompted: true,
	})
	if recorder.Code != http.StatusOK || !answer.Failed {
		t.Fatalf("refused turn = %d %+v, want 200 with the claim failed; body %s", recorder.Code, answer, recorder.Body)
	}
	own := askOwed(h, OwedRequest{ClaimToken: token, SessionID: "ses_implementer", Secret: registered.Secret})
	if own.Code != http.StatusOK || strings.TrimSpace(own.Body.String()) != `{"owes":false,"work":""}` {
		t.Fatalf("control: failed claim's own session = %d %s, want 200 with nothing", own.Code, own.Body)
	}
	wantRefusal(t, askOwed(h, OwedRequest{ClaimToken: token, SessionID: "ses_other", Secret: registered.Secret}), claim.InvalidSecret.Status, claim.InvalidSecret.Message)
	wantRefusal(t, askOwed(h, OwedRequest{ClaimToken: token, SessionID: "ses_implementer", Secret: "wrong"}), claim.InvalidSecret.Status, claim.InvalidSecret.Message)
	wantRefusal(t, askOwed(h, OwedRequest{ClaimToken: token, SessionID: "ses_implementer", Secret: first.Secret}), claim.InvalidSecret.Status, claim.InvalidSecret.Message)
	h.evict(token)
	wantRefusal(t, askOwed(h, OwedRequest{ClaimToken: token, SessionID: "ses_implementer", Secret: registered.Secret}), claim.InvalidSecret.Status, claim.InvalidSecret.Message)
}

// A store read that fails stops each route that reads a claim without its secret at one 500 with
// that route's words, and writes nothing after it. The request's context ends at the first machine
// lookup, after the boot token resolved, so the store read of claimWithoutSecret is the read that
// fails.
func TestAFailedStoreReadAnswersEachSecretlessRoute500Once(t *testing.T) {
	for _, tc := range []struct {
		name, path, logged, answered string
		body                         func(token claim.Token, boot string) any
	}{
		{"owed", "/legion/v1/claims/owed", "could not read the claim of an owed request", "could not read the claim of the owed request",
			func(token claim.Token, _ string) any {
				return OwedRequest{ClaimToken: token, SessionID: "ses_implementer", Secret: "wrong"}
			}},
		{"task", "/legion/v1/claims/task", "could not read the claim of a task request", "could not read the claim of the task request",
			func(token claim.Token, _ string) any {
				return ClaimTaskRequest{ClaimToken: token, SessionID: "ses_implementer", Secret: "wrong"}
			}},
		{"activity", "/legion/v1/claims/activity", "could not read the claim of a report", "could not read the claim of the report",
			func(token claim.Token, _ string) any {
				return claim.ActivityRequest{ClaimToken: token, SessionID: "ses_implementer", Secret: "wrong",
					Activity: claim.SessionActivity{At: time.Date(2026, 12, 14, 0, 0, 0, 0, time.UTC)}}
			}},
		{"boot turn outcome", "/legion/v1/claims/turn-outcome", "could not read the claim of a turn outcome", "could not read the claim of the turn outcome",
			func(_ claim.Token, boot string) any {
				return claim.TurnOutcomeRequest{BootToken: boot, Generation: 1, Sequence: 1, Outcome: claim.TurnClean}
			}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := newHarness(t)
			token, boot := h.launch("LEGION-208", claim.RoleImplementer)
			h.registered(boot, "ses_implementer")
			h.retire(token)
			h.evict(token)
			encoded, err := json.Marshal(tc.body(token, boot))
			if err != nil {
				t.Fatal(err)
			}
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			h.supervisor.beforeMachine = cancel
			req := httptest.NewRequest(http.MethodPost, tc.path, bytes.NewReader(encoded)).WithContext(ctx)
			recorder := httptest.NewRecorder()
			h.handler.ServeHTTP(recorder, req)
			if recorder.Code != http.StatusInternalServerError || !strings.Contains(recorder.Body.String(), tc.answered) ||
				strings.Count(recorder.Body.String(), "{") != 1 {
				t.Fatalf("%s with a failed store read = %d %q, want one 500 naming %q", tc.name, recorder.Code, recorder.Body, tc.answered)
			}
			if lines := h.serverLog.lines(tc.logged); len(lines) != 1 {
				t.Fatalf("log lines naming %q = %q, want one", tc.logged, lines)
			}
		})
	}
}
