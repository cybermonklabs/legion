package api

import (
	"encoding/json"
	"net/http"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/supervise"
)

func TestAllClaimSurfacesServeEnvoyUnreachable(t *testing.T) {
	f := newLookIDFixture(t, true)
	mark := supervise.Reach{Session: f.session, Since: time.Date(2026, 9, 22, 10, 0, 0, 0, time.UTC),
		LastSeen: time.Date(2026, 9, 22, 9, 59, 0, 0, time.UTC)}
	m, found := f.h.supervisor.Machine(f.token)
	if !found || m.Claim().Reach.Unreachable() {
		t.Fatal("fixture must hold a machine built before the mark")
	}
	if known, err := f.h.store.PutClaimReach(f.h.ctx, f.token, mark); err != nil || !known {
		t.Fatalf("mark claim = %t, %v", known, err)
	}
	assert := func(label string, view *UnreachableView) {
		t.Helper()
		if view == nil || !view.Since.Equal(mark.Since) || view.LastSeen == nil || !view.LastSeen.Equal(mark.LastSeen) {
			t.Fatalf("%s served %+v, want %+v", label, view, mark)
		}
	}
	for _, target := range []string{"/legion/v1/state", "/legion/v1/issues/" + hiddenCheckChild + "/record"} {
		rec := f.h.request(http.MethodGet, target, nil, nil)
		if rec.Code != http.StatusOK {
			t.Fatalf("%s = %d: %s", target, rec.Code, rec.Body)
		}
		var issue Issue
		if target == "/legion/v1/state" {
			var state State
			if err := json.Unmarshal(rec.Body.Bytes(), &state); err != nil {
				t.Fatal(err)
			}
			issue = state.Issues[hiddenCheckChild]
		} else if err := json.Unmarshal(rec.Body.Bytes(), &issue); err != nil {
			t.Fatal(err)
		}
		assert(target, issue.Workers[claim.RoleTester].Claim.EnvoyUnreachable)
	}
	for _, target := range []string{"/legion/v1/operator/claims", "/legion/v1/operator/claims?token=" + string(f.token), "/legion/v1/operator/claims?issue=" + hiddenCheckChild, "/legion/v1/operator/claims?limit=1"} {
		rec := f.h.operator(http.MethodGet, target, nil)
		var listed OperatorClaims
		decodeInto(t, rec, &listed)
		seen := false
		for _, c := range listed.Claims {
			if c.Token == f.token {
				assert(target, c.EnvoyUnreachable)
				seen = true
			}
		}
		if !seen {
			t.Fatalf("%s carried no fixture claim: %s", target, rec.Body)
		}
	}
	rec := f.h.operator(http.MethodPost, "/legion/v1/operator/claims/"+string(f.token)+"/suspend", nil)
	if rec.Code != http.StatusOK && rec.Code != http.StatusAccepted {
		t.Fatalf("suspend = %d: %s", rec.Code, rec.Body)
	}
	var answered OperatorClaim
	decodeInto(t, rec, &answered)
	assert("operator action", answered.EnvoyUnreachable)
	if known, err := f.h.store.PutClaimReach(f.h.ctx, f.token, mark.EndEpisode()); err != nil || !known {
		t.Fatalf("end mark = %t, %v", known, err)
	}
	rec = f.h.operator(http.MethodGet, "/legion/v1/operator/claims?token="+string(f.token), nil)
	var listed OperatorClaims
	decodeInto(t, rec, &listed)
	if len(listed.Claims) != 1 || listed.Claims[0].EnvoyUnreachable != nil {
		t.Fatalf("ended episode still shown: %s", rec.Body)
	}
}

func TestAnUnreachableViewCarriesOnlyItsObservedTimes(t *testing.T) {
	since := time.Date(2026, 9, 22, 10, 0, 0, 0, time.UTC)
	if got := UnreachableViewOf(supervise.Reach{LastSeen: since}); got != nil {
		t.Fatalf("unmarked = %+v", got)
	}
	got := UnreachableViewOf(supervise.Reach{Since: since})
	if got == nil || !got.Since.Equal(since) || got.LastSeen != nil {
		t.Fatalf("mark without registration = %+v", got)
	}
}
