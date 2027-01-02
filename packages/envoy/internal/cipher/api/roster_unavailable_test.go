package api

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/podperson"
	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/requests"
)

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

// TestAPausedGrantIsUnavailableInWordsNamingItsGroup: a release or a reuse refused because a name's
// requesters group has no fresh read (requests.RequesterGroupUnread), bare and wrapped, answers 503
// ROSTER_UNAVAILABLE with a Retry-After, in words that name the operation, the secret and the
// group, so the caller knows which group's read it waits for. The control: a stale roster keeps
// the fixed words of every unavailable answer, which name no group.
func TestAPausedGrantIsUnavailableInWordsNamingItsGroup(t *testing.T) {
	t.Parallel()
	paused := requests.RequesterGroupUnread{Name: "TEAM_READER", Groups: "approvers@example.com"}
	stale := fmt.Errorf("%w: the roster group engineering@example.com of the namespace engineering has no read two hours old or newer", podperson.ErrRosterUnavailable)
	for _, row := range []struct {
		name  string
		err   error
		says  []string
		never string
	}{
		{"a paused grant", paused, []string{"release grant failed", "TEAM_READER", "the group approvers@example.com", "try again"}, ""},
		{"a paused grant, wrapped", fmt.Errorf("reuse a live grant: %w", paused), []string{"release grant failed", "TEAM_READER", "the group approvers@example.com", "try again"}, ""},
		{"the control: a stale roster", stale, []string{"release grant failed: a dependency the broker needs is unavailable"}, "engineering@example.com"},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			rec := httptest.NewRecorder()
			if !rosterUnavailable(rec, "release grant", row.err) {
				t.Fatalf("rosterUnavailable(%v) did not answer; want 503 ROSTER_UNAVAILABLE", row.err)
			}
			var body struct {
				Code  string `json:"code"`
				Error string `json:"error"`
			}
			if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
				t.Fatalf("the answer %q is no JSON object: %v", rec.Body.String(), err)
			}
			if rec.Code != http.StatusServiceUnavailable || body.Code != "ROSTER_UNAVAILABLE" || rec.Header().Get("Retry-After") != "30" {
				t.Fatalf("rosterUnavailable(%v) = %d %s, Retry-After %q; want 503 ROSTER_UNAVAILABLE with Retry-After 30", row.err, rec.Code, body.Code, rec.Header().Get("Retry-After"))
			}
			for _, want := range row.says {
				if !strings.Contains(body.Error, want) {
					t.Errorf("the answer %q does not say %q", body.Error, want)
				}
			}
			if row.never != "" && strings.Contains(body.Error, row.never) {
				t.Errorf("the answer %q names %q; want the fixed words alone", body.Error, row.never)
			}
		})
	}
}
