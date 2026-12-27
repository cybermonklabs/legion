package api

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
)

const heldIssue = "LEGION-209"

func holdOf(t *testing.T, h *harness, token claim.Token, class store.HoldClass) {
	t.Helper()
	if _, err := h.store.Pool().Exec(h.ctx, `insert into claim_holds (conversion_id, token, class, project, tree, issue,
		role, tree_epoch, claim_generation, issue_generation, session, incarnation, held_at)
		select c.conversion_id, cl.token, $2, cl.project, cl.tree, cl.issue, cl.role, cl.tree_epoch, cl.generation,
			i.generation, cl.session, coalesce(cl.locator->>'incarnation', ''), now()
		from upgrade_cutover c, claims cl left join issues i on i.key = cl.issue
		where cl.token = $1 and c.state <> 'reversed'`, string(token), string(class)); err != nil {
		t.Fatalf("hold %s: %v", token, err)
	}
	if !heldNow(t, h, token) {
		t.Fatalf("no standing hold of %s was written: the claim or the cutover row is missing", token)
	}
}

func heldNow(t *testing.T, h *harness, token claim.Token) bool {
	t.Helper()
	var held bool
	if err := h.store.Pool().QueryRow(h.ctx, `select exists (select 1 from claim_holds
		where token = $1 and consumed_at is null)`, string(token)).Scan(&held); err != nil {
		t.Fatalf("read the hold of %s: %v", token, err)
	}
	return held
}

func consumptionOf(t *testing.T, h *harness, token claim.Token) (by, session, id string) {
	t.Helper()
	if err := h.store.Pool().QueryRow(h.ctx, `select coalesce(consumed_by, ''), coalesce(consumed_by_session, ''),
		coalesce(consumption_id, '') from claim_holds where token = $1 order by id desc limit 1`,
		string(token)).Scan(&by, &session, &id); err != nil {
		t.Fatalf("read the consumption of the hold of %s: %v", token, err)
	}
	return by, session, id
}

func stoppedPair(t *testing.T, h *harness) (held, control claim.Token) {
	t.Helper()
	seedIssueAt(t, h, heldIssue, phase.Implementing)
	held, _ = h.launchIn(heldIssue, heldIssue, claim.RoleImplementer)
	control, _ = h.launchIn(heldIssue, heldIssue, claim.RoleTester)
	for _, token := range []claim.Token{held, control} {
		if recorder := h.operator(http.MethodPost, "/legion/v1/operator/claims/"+string(token)+"/stop", nil); recorder.Code != http.StatusOK {
			t.Fatalf("stop %s = %d; body %s", token, recorder.Code, recorder.Body)
		}
	}
	return held, control
}

var heldDoors = []struct {
	name     string
	launches int
	ask      func(t *testing.T, h *harness, token claim.Token) *httptest.ResponseRecorder
}{
	{"the controller's retry", 1, func(t *testing.T, h *harness, token claim.Token) *httptest.ResponseRecorder {
		return h.request(http.MethodPost, "/legion/v1/agents/retry",
			ClaimRequest{GrantID: controllerGrant(t, h).GrantID, Claim: string(token)}, nil)
	}},
	{"the operator's retry", 1, func(_ *testing.T, h *harness, token claim.Token) *httptest.ResponseRecorder {
		return h.operator(http.MethodPost, "/legion/v1/operator/claims/"+string(token)+"/retry", nil)
	}},
	{"the operator's retry --fresh-session", 1, func(_ *testing.T, h *harness, token claim.Token) *httptest.ResponseRecorder {
		return h.operator(http.MethodPost, "/legion/v1/operator/claims/"+string(token)+"/retry", RetryRequest{FreshSession: true})
	}},
	{"the controller's fresh_session", 1, func(t *testing.T, h *harness, token claim.Token) *httptest.ResponseRecorder {
		return h.request(http.MethodPost, "/legion/v1/claims/fresh-session",
			ClaimRequest{GrantID: controllerGrant(t, h).GrantID, Claim: string(token)}, nil)
	}},
	{"the operator's deliver", 0, func(_ *testing.T, h *harness, token claim.Token) *httptest.ResponseRecorder {
		return h.operator(http.MethodPost, "/legion/v1/operator/claims/"+string(token)+"/deliver",
			DeliverRequest{Task: "Carry on."})
	}},
}

func wantHeldRefusal(t *testing.T, recorder *httptest.ResponseRecorder, token claim.Token, class store.HoldClass) {
	t.Helper()
	said := refused(t, recorder, http.StatusConflict, claimHeldCode)
	for _, want := range []string{string(token), "held by the " + string(class), "upgrade repair",
		"legion claims resume --claim " + string(token)} {
		if !strings.Contains(said, want) {
			t.Fatalf("the %s refusal says %q, want it to name %q", claimHeldCode, said, want)
		}
	}
}

func TestEachStartingRouteRefusesAHeldClaimAndStartsTheControl(t *testing.T) {
	t.Parallel()
	for _, door := range heldDoors {
		t.Run(door.name, func(t *testing.T) {
			t.Parallel()
			h := freshSessionHarness(t, &phaseRestarter{})
			held, control := stoppedPair(t, h)
			holdOf(t, h, held, store.HoldByOperator)
			spawns := len(h.runtime.CallsOf("Spawn"))

			wantHeldRefusal(t, door.ask(t, h, held), held, store.HoldByOperator)
			if got := len(h.runtime.CallsOf("Spawn")); got != spawns {
				t.Fatalf("the refused request made %d launches, want none", got-spawns)
			}
			if !heldNow(t, h, held) {
				t.Fatal("the refused request consumed the hold, which only a resume consumes")
			}

			if recorder := door.ask(t, h, control); recorder.Code != http.StatusOK && recorder.Code != http.StatusAccepted {
				t.Fatalf("the request to the claim with no hold = %d; body %s", recorder.Code, recorder.Body)
			}
			if got := len(h.runtime.CallsOf("Spawn")); got != spawns+door.launches {
				t.Fatalf("the request to the claim with no hold made %d launches, want %d", got-spawns, door.launches)
			}
		})
	}
}

func TestASpawnOfAHeldClaimIsRefusedAndTheControlIsSpawned(t *testing.T) {
	t.Parallel()
	h := freshSessionHarness(t, &phaseRestarter{})
	held, _ := stoppedPair(t, h)
	holdOf(t, h, held, store.HoldByController)
	spawns := len(h.runtime.CallsOf("Spawn"))

	refused(t, h.operator(http.MethodPost, "/legion/v1/operator/claims",
		SpawnRequest{Tree: heldIssue, Issue: heldIssue, Role: claim.RoleImplementer}), http.StatusConflict, claimHeldCode)
	if got := len(h.runtime.CallsOf("Spawn")); got != spawns {
		t.Fatalf("the refused spawn made %d launches, want none", got-spawns)
	}
	if !heldNow(t, h, held) {
		t.Fatal("the refused spawn consumed the hold, which only a resume consumes")
	}

	recorder := h.operator(http.MethodPost, "/legion/v1/operator/claims",
		SpawnRequest{Tree: heldIssue, Issue: heldIssue, Role: claim.RoleTester})
	if recorder.Code != http.StatusOK && recorder.Code != http.StatusCreated {
		t.Fatalf("the spawn of the claim with no hold = %d; body %s", recorder.Code, recorder.Body)
	}
	if got := len(h.runtime.CallsOf("Spawn")); got != spawns+1 {
		t.Fatalf("the spawn of the claim with no hold made %d launches, want one", got-spawns)
	}
}

func resumeByOperator(h *harness, token claim.Token) *httptest.ResponseRecorder {
	return h.operator(http.MethodPost, "/legion/v1/operator/claims/"+string(token)+"/resume", nil)
}

func resumeByController(t *testing.T, h *harness, token claim.Token) *httptest.ResponseRecorder {
	t.Helper()
	return h.request(http.MethodPost, "/legion/v1/agents/resume",
		ClaimRequest{GrantID: controllerGrant(t, h).GrantID, Claim: string(token)}, nil)
}

func TestAnOperatorResumesAHoldOfEitherClassAndTheControllerOnlyItsOwn(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name       string
		class      store.HoldClass
		byOperator bool
		consumed   bool
	}{
		{name: "the operator resumes an operator hold", class: store.HoldByOperator, byOperator: true, consumed: true},
		{name: "the operator resumes a controller hold", class: store.HoldByController, byOperator: true, consumed: true},
		{name: "the controller resumes a controller hold", class: store.HoldByController, consumed: true},
		{name: "the controller does not resume an operator hold", class: store.HoldByOperator},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			h := freshSessionHarness(t, &phaseRestarter{})
			held, _ := stoppedPair(t, h)
			holdOf(t, h, held, tc.class)

			var recorder *httptest.ResponseRecorder
			if tc.byOperator {
				recorder = resumeByOperator(h, held)
			} else {
				recorder = resumeByController(t, h, held)
			}
			if !tc.consumed {
				refused(t, recorder, http.StatusConflict, claimHeldCode)
				if !heldNow(t, h, held) {
					t.Fatal("the refused resume consumed the hold")
				}
				return
			}
			if recorder.Code != http.StatusOK && recorder.Code != http.StatusAccepted {
				t.Fatalf("the resume = %d; body %s", recorder.Code, recorder.Body)
			}
			if heldNow(t, h, held) {
				t.Fatal("the resume left the hold standing")
			}
			by, _, id := consumptionOf(t, h, held)
			want := string(store.HoldByController)
			if tc.byOperator {
				want = string(store.HoldByOperator)
			}
			if by != want || id == "" {
				t.Fatalf("the consumption = by %q under %q, want %s and a consumption id", by, id, want)
			}
		})
	}
}

func TestADuplicateResumeAnswersTheFirstConsumptionAndAStaleOneIsRefused(t *testing.T) {
	t.Parallel()
	t.Run("a duplicate resume launches nothing", func(t *testing.T) {
		t.Parallel()
		h := freshSessionHarness(t, &phaseRestarter{})
		held, _ := stoppedPair(t, h)
		holdOf(t, h, held, store.HoldByOperator)

		if recorder := resumeByOperator(h, held); recorder.Code != http.StatusOK && recorder.Code != http.StatusAccepted {
			t.Fatalf("the resume = %d; body %s", recorder.Code, recorder.Body)
		}
		_, _, first := consumptionOf(t, h, held)
		spawns := len(h.runtime.CallsOf("Spawn"))

		if recorder := resumeByOperator(h, held); recorder.Code != http.StatusOK {
			t.Fatalf("the second resume = %d; body %s", recorder.Code, recorder.Body)
		}
		if _, _, again := consumptionOf(t, h, held); again != first {
			t.Fatalf("the second resume recorded consumption %q, want the first, %q", again, first)
		}
		if got := len(h.runtime.CallsOf("Spawn")); got != spawns {
			t.Fatalf("the second resume made %d launches, want none", got-spawns)
		}
	})

	t.Run("a stale resume launches nothing", func(t *testing.T) {
		t.Parallel()
		h := freshSessionHarness(t, &phaseRestarter{})
		held, _ := stoppedPair(t, h)
		holdOf(t, h, held, store.HoldByOperator)
		if _, err := h.store.Pool().Exec(h.ctx, `update claim_holds set claim_generation = claim_generation + 7
			where token = $1 and consumed_at is null`, string(held)); err != nil {
			t.Fatal(err)
		}
		spawns := len(h.runtime.CallsOf("Spawn"))

		refused(t, resumeByOperator(h, held), http.StatusConflict, holdStaleCode)
		if !heldNow(t, h, held) {
			t.Fatal("the stale resume consumed the hold")
		}
		if got := len(h.runtime.CallsOf("Spawn")); got != spawns {
			t.Fatalf("the stale resume made %d launches, want none", got-spawns)
		}
	})

	t.Run("a resume of a claim no hold stands on", func(t *testing.T) {
		t.Parallel()
		h := freshSessionHarness(t, &phaseRestarter{})
		_, control := stoppedPair(t, h)
		spawns := len(h.runtime.CallsOf("Spawn"))

		refused(t, resumeByOperator(h, control), http.StatusConflict, claimNotHeldCode)
		if got := len(h.runtime.CallsOf("Spawn")); got != spawns {
			t.Fatalf("the resume of a claim with no hold made %d launches, want none", got-spawns)
		}
	})
}

func TestAResumeAfterAParkedLaunchOfAHeldClaimConsumesTheHoldAndLaunchesOnce(t *testing.T) {
	t.Parallel()
	for _, park := range []struct {
		name string
		ask  func(token claim.Token) supervise.Event
	}{
		{"a spawn, as a wake or a boot relaunch asks", func(token claim.Token) supervise.Event {
			return supervise.RequestSpawn{Claim: token}
		}},
		{"a retry the controller asks of the machine", func(token claim.Token) supervise.Event {
			return supervise.RequestAskedRetry{Claim: token, By: supervise.AskedByController}
		}},
	} {
		t.Run(park.name, func(t *testing.T) {
			t.Parallel()
			h := freshSessionHarness(t, &phaseRestarter{})
			held, _ := stoppedPair(t, h)
			holdOf(t, h, held, store.HoldByOperator)
			m := h.supervisor.restart(t, held)
			before, _, err := h.store.ReadClaim(h.ctx, held)
			if err != nil {
				t.Fatal(err)
			}
			spawns := len(h.runtime.CallsOf("Spawn"))

			if err := m.Handle(h.ctx, park.ask(held)); err != nil {
				t.Fatalf("the launch the hold parks answered %v", err)
			}
			if got := len(h.runtime.CallsOf("Spawn")); got != spawns {
				t.Fatalf("the held claim's launch made %d launches, want none while the hold stands", got-spawns)
			}
			parked, _, err := h.store.ReadClaim(h.ctx, held)
			if err != nil {
				t.Fatal(err)
			}
			if parked.Generation != before.Generation || parked.State != before.State {
				t.Errorf("the parked launch moved the claim from generation %d, %s to generation %d, %s; want it as it was",
					before.Generation, before.State, parked.Generation, parked.State)
			}

			recorder := resumeByOperator(h, held)

			if recorder.Code != http.StatusOK && recorder.Code != http.StatusAccepted {
				t.Fatalf("the operator's resume after the parked launch = %d; body %s", recorder.Code, recorder.Body)
			}
			if heldNow(t, h, held) {
				t.Fatal("the resume left the hold standing")
			}
			m.Wait()
			if got := len(h.runtime.CallsOf("Spawn")); got != spawns+1 {
				t.Fatalf("the resume made %d launches, want the one the hold parked", got-spawns)
			}
		})
	}
}
