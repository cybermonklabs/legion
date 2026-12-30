package api

import (
	"encoding/json"
	"net/http"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/claim"
)

// The three retired routes do NOT answer as an unknown route does. INFRA-3570's owner ruled that
// they take the 410 ROUTE_REMOVED shape the daemon already uses for children/park and phase/retry,
// because a released plugin shows this body to its operator whole and a bare 404 tells that
// operator nothing. R52: a refusal gives the reason.
func TestTheRetiredRoutesAnswerGoneAndNameWhatToDoInstead(t *testing.T) {
	t.Parallel()
	h, _, statuses := newArchitectHarness(t, nil, nil)
	controller := controllerGrant(t, h)
	architect := newLiveClaim(t, h, "LEGION-208", claim.RoleArchitect).grant(t)
	// The control: an unknown route still answers 404 with no guidance, so a 410 below cannot be
	// an artefact of every path answering the same way.
	unknown := h.request(http.MethodPost, "/legion/v1/not-a-route", map[string]any{}, nil)
	if unknown.Code != http.StatusNotFound {
		t.Fatalf("unknown route = %d: %s", unknown.Code, unknown.Body)
	}
	if strings.Contains(unknown.Body.String(), "ROUTE_REMOVED") {
		t.Fatalf("the unknown route already names ROUTE_REMOVED, so this test cannot tell the two apart: %s", unknown.Body)
	}
	for _, retired := range []struct {
		path  string
		body  map[string]any
		names string
	}{
		// Each body is one the route took before its retirement: a live grant of the role the route
		// asked for, on an issue of this project, so a route still served would write.
		{"/legion/v1/issues/status", map[string]any{"grantId": controller.GrantID, "issue": "LEGION-209", "status": "todo", "expectedSequence": 4}, "dispatch issue-update"},
		{"/legion/v1/waves/release", map[string]any{"grantId": architect, "issues": []string{"LEGION-209"}}, "dispatch issue-update --issue <child> --status todo"},
		{"/legion/v1/children/rerun", map[string]any{"grantId": architect, "issue": "LEGION-209"}, "Open a Dispatch ask"},
	} {
		t.Run(retired.path, func(t *testing.T) {
			response := h.request(http.MethodPost, retired.path, retired.body, nil)
			if response.Code != http.StatusGone {
				t.Errorf("POST %s = %d %s; want %d, the removed-route answer", retired.path, response.Code, response.Body, http.StatusGone)
			}
			// Decode before matching. Go's JSON encoder escapes < and > on the wire as \u003c and
			// \u003e, and the released client parses the body before showing it, so the operator
			// reads the decoded text. Matching the raw bytes would test the wire and not the screen.
			var failure struct {
				Code  string `json:"code"`
				Error string `json:"error"`
			}
			if err := json.Unmarshal(response.Body.Bytes(), &failure); err != nil {
				t.Fatalf("POST %s answered a body that is not a failure: %v: %s", retired.path, err, response.Body)
			}
			if failure.Code != "ROUTE_REMOVED" {
				t.Errorf("POST %s answered code %q, want ROUTE_REMOVED: %s", retired.path, failure.Code, response.Body)
			}
			// The reason, not just the code: a released operator reads this sentence and must
			// learn where the operation went.
			if !strings.Contains(failure.Error, retired.names) {
				t.Errorf("POST %s does not name %q, so its operator is told nothing to do instead: %s", retired.path, retired.names, failure.Error)
			}
			if len(statuses.writes) != 0 {
				t.Errorf("POST %s wrote Dispatch %+v, want no write", retired.path, statuses.writes)
			}
		})
	}
}

func TestStatusWritesAreNotInTheServingContract(t *testing.T) {
	requests := pluginRequests()
	for _, route := range []string{
		"POST /legion/v1/issues/status",
		"POST /legion/v1/waves/release",
		"POST /legion/v1/children/rerun",
	} {
		if _, ok := requests[route]; ok {
			t.Errorf("the current contract still accepts a request at %s", route)
		}
		if _, removed := RemovedRoutes()[route]; !removed {
			t.Errorf("RemovedRoutes holds no %s", route)
		}
	}
}

func TestStatusRouteRemovalKeepsEarlierContractRecords(t *testing.T) {
	if rewritingFixtures() {
		t.Skip("the fixtures are being rewritten")
	}
	composed := buildRecords(t)
	number := entryNumber(retiredStatusRoutesContract)
	at := slices.IndexFunc(composed, func(record contractRecords) bool { return record.Contract == number })
	if at < 1 {
		t.Fatalf("contract %d and its preceding entry are not in the fixture records", number)
	}
	before, after := composed[at-1], composed[at]
	for _, route := range []string{"POST /legion/v1/issues/status", "POST /legion/v1/waves/release", "POST /legion/v1/children/rerun"} {
		hasRequest := func(request requestShape) bool { return request.Route == route }
		if !slices.ContainsFunc(before.Requests, hasRequest) {
			t.Errorf("contract %d lost the historical request for %s", before.Contract, route)
		}
		if slices.ContainsFunc(after.Requests, hasRequest) {
			t.Errorf("contract %d still lists a request for %s", after.Contract, route)
		}
	}
}

func TestArchitectRouteRemovalKeepsEarlierContractRecords(t *testing.T) {
	t.Parallel()
	if rewritingFixtures() {
		t.Skip("the fixtures are being rewritten")
	}
	composed := buildRecords(t)
	version := entryNumber(escalationAndStallRoutesRemovedContract)
	at := slices.IndexFunc(composed, func(record contractRecords) bool { return record.Contract == version })
	if at < 1 {
		t.Fatalf("contract %d and its preceding entry are not in the fixture records", version)
	}
	before, after := composed[at-1], composed[at]
	for _, route := range []string{"POST /legion/v1/escalations", "POST /legion/v1/stall/stopped"} {
		matches := func(request requestShape) bool { return request.Route == route }
		if !slices.ContainsFunc(before.Requests, matches) {
			t.Errorf("contract %d lost the historical request for %s", before.Contract, route)
		}
		if slices.ContainsFunc(after.Requests, matches) {
			t.Errorf("contract %d still lists a request for %s", after.Contract, route)
		}
	}
}
