package api

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/notify"
	"github.com/sjawhar/legion/daemon/internal/platform/pg"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
)

const forgetRoute = "/legion/v1/claims/forget-session"

func (h *harness) forget(grant string, token claim.Token, expected string) *httptest.ResponseRecorder {
	h.t.Helper()
	return h.request(http.MethodPost, forgetRoute, ForgetSessionRequest{GrantID: grant, Claim: string(token), ExpectedSession: expected}, nil)
}

func (h *harness) wantForgetReceipt(recorder *httptest.ResponseRecorder, token claim.Token, session string) {
	h.t.Helper()
	if recorder.Code != http.StatusOK {
		h.t.Fatalf("the forget = %d, want 200; body %s", recorder.Code, recorder.Body)
	}
	want := map[string]any{"claim": string(token), "forgottenSession": session, "handoverSuppressed": true}
	if got := answerKeys(h.t, recorder.Body.Bytes()); !reflect.DeepEqual(got, want) {
		h.t.Fatalf("the forget answered %v, want exactly %v", got, want)
	}
}

func (h *harness) endedTester(session string) claim.Token {
	h.t.Helper()
	token, boot := h.launchIn("LEGION-208", "LEGION-209", claim.RoleTester)
	h.readyAt(token, session, h.registered(boot, session))
	h.end(token)
	h.wantRecords(token, supervise.StateQueued, session)
	return token
}

func (h *harness) startAgain(token claim.Token) string {
	h.t.Helper()
	m, release, found, err := h.supervisor.MachineOf(h.ctx, token)
	if err != nil || !found {
		h.t.Fatalf("read %s: found %v, %v", token, found, err)
	}
	defer release()
	if err := m.Handle(h.ctx, supervise.RequestSpawn{Claim: token}); err != nil {
		h.t.Fatalf("start %s: %v", token, err)
	}
	return h.bootToken(token)
}

func TestAfterAForgetTheNextRegistrationNamesNoSessionToTakeOverFrom(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name   string
		leave  func(*harness, string, claim.Token)
		reload bool
		want   string
	}{
		{name: "forgotten", leave: func(h *harness, grant string, token claim.Token) {
			h.wantForgetReceipt(h.forget(grant, token, "ses_old"), token, "ses_old")
		}},
		{name: "forgotten, then the daemon reads the claim again", reload: true, leave: func(h *harness, grant string, token claim.Token) {
			h.wantForgetReceipt(h.forget(grant, token, "ses_old"), token, "ses_old")
		}},
		{name: "control: left behind by an ordinary retry in a new session", want: "ses_old", leave: func(h *harness, _ string, token claim.Token) {
			m, _ := h.supervisor.Machine(token)
			if _, err := m.PrepareAskedRetry(h.ctx, supervise.AskedByController, true); err != nil {
				h.t.Fatal(err)
			}
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			h := freshSessionHarness(t, &phaseRestarter{})
			token := h.endedTester("ses_old")
			grant := controllerGrant(t, h).GrantID
			calls := len(h.runtime.Calls())

			tc.leave(h, grant, token)
			if got := len(h.runtime.Calls()); got != calls {
				t.Fatalf("leaving the session behind made the runtime calls %v, want none", h.runtime.Methods()[calls:])
			}
			h.wantRecords(token, supervise.StateQueued, "")
			if tc.reload {
				h.supervisor.restart(t, token)
			}

			resumes := len(h.runtime.CallsOf("Resume"))
			boot := h.startAgain(token)
			if got := len(h.runtime.CallsOf("Resume")); got != resumes {
				t.Fatalf("the next start resumed a session, want a new one")
			}
			_, keys := h.registeredRole(boot, "ses_new", 0)
			wantReplaces(t, "the next registration", keys, tc.want)
			h.wantRecords(token, supervise.StateRegistered, "ses_new")

			if tc.want == "" {
				h.wantForgetReceipt(h.forget(grant, token, "ses_old"), token, "ses_old")
				h.wantRecords(token, supervise.StateRegistered, "ses_new")
			}
		})
	}
}

func TestAForgetIsTheControllersAloneAndNamesItsClaimAndSession(t *testing.T) {
	t.Parallel()
	h := freshSessionHarness(t, &phaseRestarter{})
	token := h.endedTester("ses_tester")
	running, boot := h.launchIn("LEGION-208", "LEGION-209", claim.RoleImplementer)
	registered := h.registered(boot, "ses_implementer")
	h.readyAt(running, "ses_implementer", registered)
	var worker GrantResponse
	decodeInto(t, h.request(http.MethodPost, "/legion/v1/grants", GrantRequest{
		SessionID: "ses_implementer", Secret: registered.Secret, Tree: "LEGION-208", Issue: "LEGION-209"}, nil), &worker)
	controllerClaim, _ := h.launchController()
	grant := controllerGrant(t, h).GrantID
	before, live := h.stored(token), h.stored(running)

	refused(t, h.forget(worker.GrantID, token, "ses_tester"), http.StatusForbidden, "CONTROLLER_REQUIRED")
	refused(t, h.forget(grant, "legion-legion-legion-777-tester", "ses_tester"), http.StatusNotFound, "NO_CLAIM")
	refused(t, h.forget(grant, "other-other-other-209-tester", "ses_tester"), http.StatusNotFound, "NO_CLAIM")
	refused(t, h.forget(grant, controllerClaim, "ses_controller"), http.StatusNotFound, "NO_CLAIM")
	refused(t, h.forget(grant, running, "ses_implementer"), http.StatusConflict, forgetRefused)
	if said := refused(t, h.forget(grant, token, "ses_other"), http.StatusConflict, forgetRefused); strings.Contains(said, "ses_tester") {
		t.Errorf("the refusal of another session says %q, which names the session the claim records", said)
	}
	for name, body := range map[string]map[string]any{
		"no grant":             {"claim": token, "expectedSession": "ses_tester"},
		"no claim":             {"grantId": grant, "expectedSession": "ses_tester"},
		"no expected session":  {"grantId": grant, "claim": token},
		"an empty session":     {"grantId": grant, "claim": token, "expectedSession": ""},
		"an issue and a role":  {"grantId": grant, "claim": token, "expectedSession": "ses_tester", "issue": "LEGION-209", "role": "tester"},
		"a member it does not": {"grantId": grant, "claim": token, "expectedSession": "ses_tester", "launch": false},
	} {
		if recorder := h.request(http.MethodPost, forgetRoute, body, nil); recorder.Code != http.StatusBadRequest {
			t.Errorf("a forget with %s = %d, want 400; body %s", name, recorder.Code, recorder.Body)
		}
	}

	if after := h.stored(token); !reflect.DeepEqual(after, before) {
		t.Fatalf("the refused forgets changed the claim:\nbefore %+v\nafter  %+v", before, after)
	}
	if after := h.stored(running); !reflect.DeepEqual(after, live) {
		t.Fatalf("the refused forgets changed the running claim:\nbefore %+v\nafter  %+v", live, after)
	}
}

func TestAForgetOfASessionAnotherClaimHoldsSaysNoMoreThanItsCallerNeeds(t *testing.T) {
	t.Parallel()
	const private = "/sessions/private-transcript.jsonl"
	for name, tc := range map[string]struct {
		holder string
		err    error
		status int
		code   string
	}{
		"the listener names it as the role's holder": {holder: "ses_old", status: http.StatusConflict, code: claimUnsettled},
		"the listener does not answer":               {err: errors.New("read " + private), status: http.StatusConflict, code: claimUnsettled},
		"the listener refuses the lookup": {err: &notify.RoleLookupRefused{Status: http.StatusForbidden, Reason: private},
			status: http.StatusConflict, code: forgetRefused},
		"control: the listener names another session": {holder: "ses_other", status: http.StatusOK},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			h := freshSessionHarness(t, &phaseRestarter{})
			token := h.endedTester("ses_old")
			if err := store.Transact(h.ctx, h.store.Pool(), func(ctx context.Context, tx pgx.Tx) error {
				_, err := tx.Exec(ctx, `update claim_sessions set claim = 'legion-legion-legion-999-tester' where claim = $1`, string(token))
				return err
			}); err != nil {
				t.Fatal(err)
			}
			h.supervisor.deps.RoleHolder = func(context.Context, string) (string, string, error) { return tc.holder, "live", tc.err }
			h.supervisor.restart(t, token)
			before := h.stored(token)

			recorder := h.forget(controllerGrant(t, h).GrantID, token, "ses_old")
			if tc.status == http.StatusOK {
				h.wantForgetReceipt(recorder, token, "ses_old")
				return
			}
			said := refused(t, recorder, tc.status, tc.code)
			for _, hidden := range []string{"ses_old", "ses_other", private, ".jsonl", "legion-999"} {
				if strings.Contains(said, hidden) {
					t.Errorf("the refusal says %q, which names %q", said, hidden)
				}
			}
			if after := h.stored(token); !reflect.DeepEqual(after, before) {
				t.Fatalf("the refused forget changed the claim:\nbefore %+v\nafter  %+v", before, after)
			}
		})
	}
}

type failingPuts struct {
	supervise.Store
	err error
}

func (s *failingPuts) PutClaim(ctx context.Context, c supervise.Claim) (bool, error) {
	if s.err != nil {
		return false, s.err
	}
	return s.Store.PutClaim(ctx, c)
}

func TestAForgetAnswersItsReceiptOnlyOnceTheChangeIsStored(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		err  error
		code string
	}{
		"the store does not say whether it took the write": {fmt.Errorf("put claim: %w", pg.ErrCommitOutcomeUnknown), forgetUnconfirmed},
		"the store took no write":                          {errors.New("put claim: no connection to /private/socket"), forgetFailed},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			h := freshSessionHarness(t, &phaseRestarter{})
			token := h.endedTester("ses_old")
			grant := controllerGrant(t, h).GrantID
			puts := &failingPuts{Store: h.supervisor.deps.Store, err: tc.err}
			h.supervisor.deps.Store = puts
			h.supervisor.restart(t, token)

			for range 2 {
				if said := refused(t, h.forget(grant, token, "ses_old"), http.StatusInternalServerError, tc.code); strings.Contains(said, "/private/") {
					t.Errorf("the failure says %q, which carries the store's own words", said)
				}
				h.wantRecords(token, supervise.StateQueued, "ses_old")
			}
			puts.err = nil
			h.wantForgetReceipt(h.forget(grant, token, "ses_old"), token, "ses_old")
			h.wantRecords(token, supervise.StateQueued, "")
		})
	}
}
