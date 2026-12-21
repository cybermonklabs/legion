package api

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/sjawhar/envoy/internal/cipher/podperson"
)

// TestARosterWithNoFreshReadIsUnavailableAndAFreshRefusalIsFinal: a person's pod refused because
// its namespace's roster group has no fresh read is answered 503 ROSTER_UNAVAILABLE with a
// Retry-After, which the pod sends again, at its login and enrolment (writePodPersonRefusal) and
// at any proof of its login or its enrollment (rosterUnavailable, which launcherCaller and
// sessionCaller ask). A fresh read that does not list the person is 403 PERSON_NOT_ENTITLED and
// no proof's unavailable answer: final, and not retried.
func TestARosterWithNoFreshReadIsUnavailableAndAFreshRefusalIsFinal(t *testing.T) {
	t.Parallel()
	stale := fmt.Errorf("%w: the roster group engineering@example.com of the namespace engineering has no read two hours old or newer", podperson.ErrRosterUnavailable)
	dropped := fmt.Errorf("%w: the roster group engineering@example.com of the namespace engineering does not list ada@example.com", podperson.ErrNotEntitled)
	answer := func(t *testing.T, write func(http.ResponseWriter) bool) (bool, int, string, string) {
		t.Helper()
		rec := httptest.NewRecorder()
		answered := write(rec)
		var body struct {
			Code string `json:"code"`
		}
		if answered {
			if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
				t.Fatalf("the answer %q is no JSON object: %v", rec.Body.String(), err)
			}
		}
		return answered, rec.Code, body.Code, rec.Header().Get("Retry-After")
	}

	answered, status, code, retry := answer(t, func(w http.ResponseWriter) bool {
		answered, unavailable := writePodPersonRefusal(w, stale)
		if !unavailable {
			t.Errorf("writePodPersonRefusal(a stale roster) reports no unavailable answer; want one")
		}
		return answered
	})
	if !answered || status != http.StatusServiceUnavailable || code != "ROSTER_UNAVAILABLE" || retry == "" {
		t.Errorf("writePodPersonRefusal(a stale roster) = answered %v, %d %s, Retry-After %q; want 503 ROSTER_UNAVAILABLE with a Retry-After", answered, status, code, retry)
	}
	answered, status, code, retry = answer(t, func(w http.ResponseWriter) bool {
		answered, unavailable := writePodPersonRefusal(w, dropped)
		if unavailable {
			t.Errorf("writePodPersonRefusal(a fresh read that drops the person) reports an unavailable answer; want a final one")
		}
		return answered
	})
	if !answered || status != http.StatusForbidden || code != "PERSON_NOT_ENTITLED" || retry != "" {
		t.Errorf("writePodPersonRefusal(a fresh read that drops the person) = answered %v, %d %s, Retry-After %q; want 403 PERSON_NOT_ENTITLED and no Retry-After", answered, status, code, retry)
	}

	answered, status, code, retry = answer(t, func(w http.ResponseWriter) bool { return rosterUnavailable(w, "verify proof", stale) })
	if !answered || status != http.StatusServiceUnavailable || code != "ROSTER_UNAVAILABLE" || retry == "" {
		t.Errorf("rosterUnavailable(a stale roster) = answered %v, %d %s, Retry-After %q; want 503 ROSTER_UNAVAILABLE with a Retry-After", answered, status, code, retry)
	}
	if answered, _, _, _ := answer(t, func(w http.ResponseWriter) bool { return rosterUnavailable(w, "verify proof", dropped) }); answered {
		t.Error("rosterUnavailable(a fresh read that drops the person) answered; want it left to the caller's own refusal")
	}
}
