package api

import (
	"context"
	"encoding/json"
	"net/http"
	"reflect"
	"strconv"
	"strings"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/supervise"
)

func wantOperatorClaimWire(t *testing.T, body []byte, word string, inTurn bool) OperatorClaim {
	t.Helper()
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(body, &fields); err != nil {
		t.Fatalf("decode the operator claim: %v; body %s", err, body)
	}
	var got OperatorClaim
	if err := json.Unmarshal(body, &got); err != nil {
		t.Fatalf("read the operator claim: %v; body %s", err, body)
	}
	if got.State != word {
		t.Errorf("the operator got state %q, want %q; body %s", got.State, word, body)
	}
	turn, carried := fields["inTurn"]
	if !carried || string(turn) != strconv.FormatBool(inTurn) || got.InTurn != inTurn {
		t.Errorf("the operator got inTurn %s (carried %t), want explicit %t; body %s", turn, carried, inTurn, body)
	}
	for _, private := range []string{"stored", "legacy"} {
		if _, carried := fields[private]; carried {
			t.Errorf("the operator claim exposes %s: %s", private, body)
		}
	}
	return got
}

func TestOperatorClaimRoutesServeTheClaimsWords(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	const route = "/legion/v1/operator/claims"
	spawn := h.operator(http.MethodPost, route, spawnBody())
	if spawn.Code != http.StatusCreated {
		t.Fatalf("spawn = %d; body %s", spawn.Code, spawn.Body)
	}
	wantOperatorClaimWire(t, spawn.Body.Bytes(), "starting", false)
	h.ready(architectToken, "ses_operator_wire", 1)
	m, _ := h.supervisor.Machine(architectToken)
	if err := m.Handle(h.ctx, supervise.StreamTurnStart{Claim: architectToken}); err != nil {
		t.Fatalf("start the architect's turn: %v", err)
	}
	worker := claim.Token("legion-legion-legion-209-implementer")
	workerSpawn := h.operator(http.MethodPost, route, SpawnRequest{
		Tree: "LEGION-208", Issue: "LEGION-209", Role: claim.RoleImplementer,
	})
	if workerSpawn.Code != http.StatusCreated {
		t.Fatalf("spawn the worker = %d; body %s", workerSpawn.Code, workerSpawn.Body)
	}
	h.ready(worker, "ses_operator_worker", 1)
	wm, _ := h.supervisor.Machine(worker)
	for _, event := range []supervise.Event{
		supervise.StreamTurnStart{Claim: worker},
		supervise.StreamTurnEnd{Claim: worker},
	} {
		if err := wm.Handle(h.ctx, event); err != nil {
			t.Fatalf("prepare an idle worker: %v", err)
		}
	}
	if got := h.stored(worker).State; got != supervise.StateIdle {
		t.Fatalf("the worker is %s, want idle", got)
	}
	*h.podUpdateRounds = PodUpdateRounds{Swept: true, MaxOpenRounds: new(2), RoundsPerMinute: new(3),
		InRound: []string{"LEGION-208"}, WaitingOnMaxOpenRounds: []string{"LEGION-209"}}
	for _, query := range []string{
		"", "?limit=1", "?after=" + string(architectToken) + "&limit=1",
		"?token=" + string(architectToken), "?issue=LEGION-209",
	} {
		listed := h.operator(http.MethodGet, route+query, nil)
		if listed.Code != http.StatusOK {
			t.Fatalf("list%s = %d; body %s", query, listed.Code, listed.Body)
		}
		var page struct {
			Claims          []json.RawMessage `json:"claims"`
			PodUpdateRounds PodUpdateRounds   `json:"pod_update_rounds"`
			Next            string            `json:"next"`
		}
		decodeInto(t, listed, &page)
		wantCount, wantNext := 2, ""
		if query != "" {
			wantCount = 1
		}
		if query == "?limit=1" {
			wantNext = string(architectToken)
		}
		if len(page.Claims) != wantCount || page.Next != wantNext {
			t.Fatalf("list%s has %d claims and next %q, want %d and %q", query, len(page.Claims), page.Next, wantCount, wantNext)
		}
		wantRounds := *h.podUpdateRounds
		wantRounds.WaitingOnRoundsPerMinute = []string{}
		if !reflect.DeepEqual(page.PodUpdateRounds, wantRounds) {
			t.Errorf("list%s rounds = %+v, want %+v", query, page.PodUpdateRounds, wantRounds)
		}
		for _, body := range page.Claims {
			var token struct {
				Token claim.Token `json:"token"`
			}
			if err := json.Unmarshal(body, &token); err != nil {
				t.Fatal(err)
			}
			switch token.Token {
			case architectToken:
				wantOperatorClaimWire(t, body, "running", true)
			case worker:
				wantOperatorClaimWire(t, body, "running", false)
			default:
				t.Fatalf("the list has an unexpected claim %s", token.Token)
			}
		}
	}
	action := route + "/" + string(architectToken)
	for _, step := range []struct {
		route  string
		status int
		stored supervise.ClaimState
		word   string
	}{
		{route: "/stop", status: http.StatusOK, stored: supervise.StateQueued, word: "queued"},
		{route: "/retry", status: http.StatusAccepted, stored: supervise.StateLaunching, word: "starting"},
		{route: "/close", status: http.StatusOK, stored: supervise.StateQueued, word: "queued"},
	} {
		recorder := h.operator(http.MethodPost, action+step.route, nil)
		if recorder.Code != step.status {
			t.Fatalf("%s = %d, want %d; body %s", step.route, recorder.Code, step.status, recorder.Body)
		}
		wantOperatorClaimWire(t, recorder.Body.Bytes(), step.word, false)
		if step.route == "/retry" {
			startEnded(h, architectToken)
		}
	}
}

// podClaimsSupervisor answers every IssueClaims with one pod's claims. No caller is placed by its
// pod any more, so the claims read is the one way a pod's recorded contract still reaches a route.
type podClaimsSupervisor struct {
	*testSupervisor
	claims []supervise.Claim
}

func (s podClaimsSupervisor) IssueClaims(_ context.Context, issue string) ([]supervise.Claim, error) {
	s.noteRead("IssueClaims(%s)", issue)
	return s.claims, nil
}

func podClaimsHarness(t *testing.T, claims []supervise.Claim) *harness {
	t.Helper()
	h := newHarness(t)
	h.handler = NewServer("127.0.0.1", 8437, Options{
		Supervisor: podClaimsSupervisor{testSupervisor: h.supervisor, claims: claims}, BootTokens: h.tokens, Project: testProject,
		OperatorToken: testOperatorToken, Controller: h.store, Pool: h.store.Pool(), Record: record.NewStore(), Releaser: h.runtime,
		Trees: h.store, Handlers: []intake.Handler{&phaseRestarter{}},
	}).Handler
	return h
}

func TestAPodsRecordedContractNeverDecidesTheFormOfAnOperatorClaim(t *testing.T) {
	t.Parallel()
	h := podClaimsHarness(t, []supervise.Claim{claimInPod(architectToken, statePodUID)})
	const route = "/legion/v1/operator/claims"
	spawn := h.operator(http.MethodPost, route, spawnBody())
	if spawn.Code != http.StatusCreated {
		t.Fatalf("spawn = %d; body %s", spawn.Code, spawn.Body)
	}
	wantOperatorClaimWire(t, spawn.Body.Bytes(), "starting", false)
	listed := h.operator(http.MethodGet, route+"?token="+string(architectToken), nil)
	var page struct {
		Claims          []json.RawMessage `json:"claims"`
		PodUpdateRounds json.RawMessage   `json:"pod_update_rounds"`
	}
	decodeInto(t, listed, &page)
	if listed.Code != http.StatusOK || len(page.Claims) != 1 {
		t.Fatalf("the list = %d with %d claims, want 200 with the architect's; body %s", listed.Code, len(page.Claims), listed.Body)
	}
	wantOperatorClaimWire(t, page.Claims[0], "starting", false)
}

func TestTheOperatorsRetryNamesThePhaseWait(t *testing.T) {
	t.Parallel()
	h, _ := freshSessionWorkflow(t)
	token := exhaustedWorkerInPhase(t, h, claim.RoleTester, phase.Testing)
	recorder := h.operator(http.MethodPost, "/legion/v1/operator/claims/"+string(token)+"/retry", nil)
	if recorder.Code != http.StatusAccepted {
		t.Fatalf("retry = %d; body %s", recorder.Code, recorder.Body)
	}
	if got := wantOperatorClaimWire(t, recorder.Body.Bytes(), "exhausted", false); !strings.Contains(got.PhaseNotRestarted, "waits for an admission slot of LEGION-209") {
		t.Errorf("phaseNotRestarted = %q, want the wait for the slot", got.PhaseNotRestarted)
	}
	if after := h.stored(token); after.State != supervise.StateExhausted || after.Session != "ses_tester" {
		t.Errorf("the retry left %+v, want exhausted on ses_tester", after)
	}
}

func TestOperatorProjectionKeepsEmptyCollectionsAndRoundDefaults(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	recorder := h.operator(http.MethodGet, "/legion/v1/operator/claims", nil)
	if recorder.Code != http.StatusOK {
		t.Fatalf("list = %d; body %s", recorder.Code, recorder.Body)
	}
	var got OperatorClaims
	decodeInto(t, recorder, &got)
	if got.Claims == nil || len(got.Claims) != 0 || got.Next != "" || got.PodUpdateRounds == nil {
		t.Fatalf("empty list = %+v, want [] claims, no next and the round defaults", got)
	}
	rounds := got.PodUpdateRounds
	if rounds.Swept || rounds.MaxOpenRounds != nil || rounds.RoundsPerMinute != nil ||
		rounds.InRound == nil || rounds.WaitingOnMaxOpenRounds == nil || rounds.WaitingOnRoundsPerMinute == nil {
		t.Fatalf("round defaults = %+v, want false, null bounds and [] collections", rounds)
	}
}
