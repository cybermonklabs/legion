package api

import (
	"encoding/json"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/supervise"
)

func init() {
	registerEntryTestRows(entryTestRows{
		entry:  claimRegistrationViewContract,
		states: func(*testing.T) []State { return []State{registrationViewState()} },
		carry: func(state State) State {
			// narrowingState owns its maps, so the band finds this entry's keys on every claim
			// view of it and writes its own line.
			at, failures := registrationViewDeadline, 0
			for key, issue := range state.Issues {
				changed, _ := withEachClaimView(issue, func(view ClaimView) ClaimView {
					view.RegistrationDeadline, view.LaunchFailures, view.LaunchFailureLimit = &at, &failures, 3
					return view
				})
				state.Issues[key] = changed
			}
			return state
		},
	})
}

// registrationViewDeadline is the deadline every watch of this file arms.
var registrationViewDeadline = time.Date(2026, 12, 15, 12, 0, 0, 0, time.UTC)

// registrationViewKeys are the claim-view keys claimRegistrationViewContract added
// (withoutRegistrationView), which a caller below the entry is served none of.
var registrationViewKeys = []string{"registrationDeadline", "launchFailures", "launchFailureLimit"}

// registrationViewClaim is a stored claim of the issue in role, launching its process in the pod
// at statePodUID (claimInPod, the sandbox locator every older record already describes) after
// failures failed launches and before any registration, and registrationViewWatch the armed timer
// of a machine over that process. The registration keys are all this fixture adds to a claim view.
func registrationViewClaim(role claim.Role, failures int) supervise.Claim {
	token, _ := claim.NewToken("legion", "LEGION-208", role)
	c := claimInPod(token, statePodUID, 0)
	c.State, c.Budgets = supervise.StateLaunching, supervise.Budgets{LaunchFailures: failures}
	return c
}

func registrationViewWatch(c supervise.Claim) supervise.RegistrationWatch {
	return supervise.RegistrationWatch{Claim: c.Token, Incarnation: c.Locator.Incarnation, Deadline: registrationViewDeadline, LaunchFailureLimit: 3}
}

// registrationViewState is a state whose architect is watched on its first launch, with an explicit
// zero of failed launches, and whose implementer is watched after one failed launch, each view of
// them laid over its stored claim as the daemon's state source lays it (WithRegistrations): the
// architect's, the worker's and each of the two in the issue's claim map (Claims).
func registrationViewState() State {
	architect := registrationViewClaim(claim.RoleArchitect, 0)
	implementer := registrationViewClaim(claim.RoleImplementer, 1)
	architectView := ClaimViewOf(architect)
	state := State{Issues: map[string]Issue{"LEGION-208": {
		Key: "LEGION-208", Phase: phase.Implementing, Architect: &architectView,
		Workers: map[claim.Role]PhaseView{claim.RoleImplementer: {Claim: ClaimViewOf(implementer)}},
		Claims: map[claim.Token]IssueClaimView{
			architect.Token:   {Role: claim.RoleArchitect, Claim: ClaimViewOf(architect)},
			implementer.Token: {Role: claim.RoleImplementer, Claim: ClaimViewOf(implementer)},
		},
	}}}
	return WithRegistrations(state, []supervise.Claim{architect, implementer},
		[]supervise.RegistrationWatch{registrationViewWatch(architect), registrationViewWatch(implementer)})
}

// Each of the three keys comes from the supervise data the daemon holds: the deadline and the
// limit from the machine's watch, the count from the stored claim, a zero included, on the claim
// map's view of a claim as on its architect or worker view. A watch is laid over the stored claim
// it names only at the incarnation that claim records; a watch of another incarnation or another
// claim, or over a claim that records no process, adds none of the three keys.
//
// The control: WithRegistration without its incarnation check fails "an earlier live
// incarnation", a count read from anything but the stored claim fails "the same incarnation", and
// a WithRegistrations that skips the claim map fails the claim map's views.
func TestTheRegistrationViewUsesTheStoredCountAndFencesTheIncarnation(t *testing.T) {
	state := registrationViewState()
	architect := *state.Issues["LEGION-208"].Architect
	if architect.LaunchFailures == nil || *architect.LaunchFailures != 0 {
		t.Fatalf("the first launch carries launchFailures %v, want an explicit zero", architect.LaunchFailures)
	}
	if architect.LaunchFailureLimit != 3 || architect.RegistrationDeadline == nil || !architect.RegistrationDeadline.Equal(registrationViewDeadline) {
		t.Fatalf("the architect carries deadline %v and limit %d, want %s and 3", architect.RegistrationDeadline, architect.LaunchFailureLimit, registrationViewDeadline)
	}
	for token, entry := range state.Issues["LEGION-208"].Claims {
		view := entry.Claim
		if view.RegistrationDeadline == nil || !view.RegistrationDeadline.Equal(registrationViewDeadline) || view.LaunchFailureLimit != 3 || view.LaunchFailures == nil {
			t.Fatalf("the claim map's view of %s carries deadline %v, launchFailures %v and limit %d, want %s, the stored count and 3",
				token, view.RegistrationDeadline, view.LaunchFailures, view.LaunchFailureLimit, registrationViewDeadline)
		}
		if want := map[claim.Role]int{claim.RoleArchitect: 0, claim.RoleImplementer: 1}[entry.Role]; *view.LaunchFailures != want {
			t.Fatalf("the claim map's view of %s carries launchFailures %d, want the stored count %d", token, *view.LaunchFailures, want)
		}
	}
	if claims := len(state.Issues["LEGION-208"].Claims); claims != 2 {
		t.Fatalf("the claim map holds %d views, want the architect's and the implementer's", claims)
	}
	stored := registrationViewClaim(claim.RoleImplementer, 2)
	for _, tc := range []struct {
		name   string
		change func(*supervise.Claim, *supervise.RegistrationWatch)
		armed  bool
	}{
		{name: "the same incarnation", armed: true},
		{name: "an earlier live incarnation", change: func(_ *supervise.Claim, w *supervise.RegistrationWatch) { w.Incarnation = "earlier" }},
		{name: "a different claim", change: func(_ *supervise.Claim, w *supervise.RegistrationWatch) { w.Claim = "another-claim" }},
		{name: "no recorded process", change: func(c *supervise.Claim, _ *supervise.RegistrationWatch) { c.Locator = nil }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c, w := stored, registrationViewWatch(stored)
			if tc.change != nil {
				tc.change(&c, &w)
			}
			got := ClaimViewOf(c).WithRegistration(&c, w)
			if (got.RegistrationDeadline != nil) != tc.armed || (got.LaunchFailures != nil) != tc.armed || (got.LaunchFailureLimit != 0) != tc.armed {
				t.Fatalf("the view %+v carries a registration timer: want %t", got, tc.armed)
			}
			if tc.armed && *got.LaunchFailures != 2 {
				t.Fatalf("launchFailures = %d, want the stored count 2", *got.LaunchFailures)
			}
			// The overlay of a whole state reads the same fence, on the claim map's view as on
			// the architect's.
			view := ClaimViewOf(c)
			laid := WithRegistrations(State{Issues: map[string]Issue{"LEGION-208": {Key: "LEGION-208", Architect: &view,
				Claims: map[claim.Token]IssueClaimView{c.Token: {Role: claim.RoleImplementer, Claim: view}}}}},
				[]supervise.Claim{c}, []supervise.RegistrationWatch{w})
			if (laid.Issues["LEGION-208"].Architect.RegistrationDeadline != nil) != tc.armed {
				t.Fatalf("the state overlay laid %+v: want armed %t", *laid.Issues["LEGION-208"].Architect, tc.armed)
			}
			if entry := laid.Issues["LEGION-208"].Claims[c.Token]; (entry.Claim.RegistrationDeadline != nil) != tc.armed {
				t.Fatalf("the state overlay laid %+v on the claim map: want armed %t", entry.Claim, tc.armed)
			}
			if view.RegistrationDeadline != nil {
				t.Fatal("the state overlay wrote into the view the projection holds")
			}
		})
	}
}

// A caller below this entry is served none of the three keys on any claim view of the state or the
// issue record, the architect's, the worker's and each of the claim map's, and a caller at the
// entry or above is served all three; the shaping copies the views rather than writing into the
// source.
//
// The control: an entry with no band fails the older contract's row, a band that skips the claim
// map fails it on the claim map's views, and a WithRegistrations that skips the claim map fails the
// row at the entry.
func TestAnOlderContractReceivesNoRegistrationViewKeys(t *testing.T) {
	state := registrationViewState()
	entry := entryNumber(claimRegistrationViewContract)
	for _, contract := range []int{entry - 1, entry, DaemonAPIVersion()} {
		handler := stateServer(t, state, podClaims(0))
		for route, body := range map[string][]byte{
			"state":  stateStating(t, handler, "192.0.2.1:41000", contract),
			"record": recordOf(t, handler, "192.0.2.1:41000", "LEGION-208", contract),
		} {
			var object map[string]any
			if err := json.Unmarshal(body, &object); err != nil {
				t.Fatalf("decode the %s at %d: %v", route, contract, err)
			}
			if route == "state" {
				object = object["issues"].(map[string]any)["LEGION-208"].(map[string]any)
			}
			views := []map[string]any{
				object["architect"].(map[string]any),
				object["workers"].(map[string]any)["implementer"].(map[string]any)["claim"].(map[string]any),
			}
			// The claim map is served from the claim-identities entry, below this one, so the row
			// below this entry reads it too; one missing would prove nothing of it.
			claims, _ := object["claims"].(map[string]any)
			if len(claims) != 2 {
				t.Fatalf("the %s at %d serves the claim map %v, want the architect's and the implementer's views", route, contract, object["claims"])
			}
			for _, entry := range claims {
				views = append(views, entry.(map[string]any)["claim"].(map[string]any))
			}
			for _, view := range views {
				for _, key := range registrationViewKeys {
					if _, carried := view[key]; carried != (contract >= entry) {
						t.Errorf("the %s at %d carries %s: %t, want %t", route, contract, key, carried, contract >= entry)
					}
				}
			}
		}
	}
	source := state.Issues["LEGION-208"]
	if source.Architect.RegistrationDeadline == nil {
		t.Fatal("the shaping wrote into the source state")
	}
	for token, entry := range source.Claims {
		if entry.Claim.RegistrationDeadline == nil {
			t.Fatalf("the shaping wrote into the source state's claim map view of %s", token)
		}
	}
}
