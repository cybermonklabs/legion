package api

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
)

// The three retired routes do NOT answer as an unknown route does. INFRA-3570's owner ruled that
// they take the 410 ROUTE_REMOVED shape the daemon already uses for children/park and phase/retry,
// because a released plugin shows this body to its operator whole and a bare 404 tells that
// operator nothing. R52: a refusal gives the reason.
func TestTheRetiredRoutesAnswerGoneAndNameWhatToDoInstead(t *testing.T) {
	t.Parallel()
	handler := NewServer("127.0.0.1", 0, Options{}).Handler
	post := func(path, body string) *httptest.ResponseRecorder {
		response := httptest.NewRecorder()
		request := httptest.NewRequest(http.MethodPost, path, strings.NewReader(body))
		request.Header.Set("Content-Type", "application/json")
		handler.ServeHTTP(response, request)
		return response
	}
	// The control: an unknown route still answers 404 with no guidance, so a 410 below cannot be
	// an artefact of every path answering the same way.
	unknown := post("/legion/v1/not-a-route", `{}`)
	if unknown.Code != http.StatusNotFound {
		t.Fatalf("unknown route = %d: %s", unknown.Code, unknown.Body)
	}
	if strings.Contains(unknown.Body.String(), "ROUTE_REMOVED") {
		t.Fatalf("the unknown route already names ROUTE_REMOVED, so this test cannot tell the two apart: %s", unknown.Body)
	}
	if known := post("/legion/v1/issues/pod-update", `{}`); known.Code == unknown.Code {
		t.Fatalf("registered pod update route = %d: %s", known.Code, known.Body)
	}
	for path, retired := range map[string]struct{ body, names string }{
		"/legion/v1/issues/status":  {`{"grantId":"g","issue":"LEGION-209","status":"todo","expectedSequence":4}`, "dispatch issue-update"},
		"/legion/v1/waves/release":  {`{"grantId":"g","issues":["LEGION-209"]}`, "dispatch issue-update --issue <child> --status todo"},
		"/legion/v1/children/rerun": {`{"grantId":"g","issue":"LEGION-209"}`, "escalate"},
	} {
		t.Run(path, func(t *testing.T) {
			response := post(path, retired.body)
			if response.Code != http.StatusGone {
				t.Errorf("POST %s = %d %s; want %d, the removed-route answer", path, response.Code, response.Body, http.StatusGone)
			}
			// Decode before matching. Go's JSON encoder escapes < and > on the wire as \u003c and
			// \u003e, and the released client parses the body before showing it, so the operator
			// reads the decoded text. Matching the raw bytes would test the wire and not the screen.
			var failure struct {
				Code  string `json:"code"`
				Error string `json:"error"`
			}
			if err := json.Unmarshal(response.Body.Bytes(), &failure); err != nil {
				t.Fatalf("POST %s answered a body that is not a failure: %v: %s", path, err, response.Body)
			}
			if failure.Code != "ROUTE_REMOVED" {
				t.Errorf("POST %s answered code %q, want ROUTE_REMOVED: %s", path, failure.Code, response.Body)
			}
			// The reason, not just the code: a released operator reads this sentence and must
			// learn where the operation went.
			if !strings.Contains(failure.Error, retired.names) {
				t.Errorf("POST %s does not name %q, so its operator is told nothing to do instead: %s", path, retired.names, failure.Error)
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
		if slices.ContainsFunc(Answers(), func(answer Answer) bool {
			return slices.Contains(answer.Routes, route)
		}) {
			t.Errorf("the current contract still lists an answer at %s", route)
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
		hasAnswer := func(answer Answer) bool { return slices.Contains(answer.Routes, route) }
		if !slices.ContainsFunc(before.Requests, hasRequest) || !slices.ContainsFunc(before.Answers, hasAnswer) {
			t.Errorf("contract %d lost the historical request or answer for %s", before.Contract, route)
		}
		if slices.ContainsFunc(after.Requests, hasRequest) || slices.ContainsFunc(after.Answers, hasAnswer) {
			t.Errorf("contract %d still lists a request or answer for %s", after.Contract, route)
		}
	}
	if slices.ContainsFunc(after.Answers, func(answer Answer) bool { return answer.ID == "wave-release" }) ||
		slices.ContainsFunc(after.Records, func(shape contractShape) bool { return shape.Answer == "wave-release" }) {
		t.Error("the removal left an answer for a wave release")
	}
	if !slices.ContainsFunc(after.Answers, func(answer Answer) bool {
		return answer.ID == AnswerEmptyObject && slices.Contains(answer.Routes, "POST /legion/v1/signoff")
	}) || !slices.ContainsFunc(after.Answers, func(answer Answer) bool { return answer.ID == AnswerRefusal }) {
		t.Error("the removal dropped a shared answer still in use")
	}
}
