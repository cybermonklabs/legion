package githubtest

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

// TookThenLost makes the write as GitHub takes it and answers the caller 502 in its place, so a
// test can lose the answer to a write GitHub made. An apply that does not handle the request
// makes nothing, and the caller still gets 502. The fault it catches is the caller answered the
// status of the write GitHub made, which no lost answer is.
func TestTookThenLostMakesTheWriteAndAnswers502(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name    string
		handles bool
		want    int
		applied int
	}{
		{name: "an apply that makes the write", handles: true, want: http.StatusCreated, applied: 1},
		{name: "an apply that does not handle the request", want: 0, applied: 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			applied := 0
			apply := func(w http.ResponseWriter, r *http.Request) bool {
				applied++
				if !tc.handles {
					return false
				}
				w.WriteHeader(http.StatusCreated)
				_, _ = w.Write([]byte(`{"id":1}`))
				return true
			}
			caller := httptest.NewRecorder()
			request := httptest.NewRequest(http.MethodPost, "/repos/acme/widgets/issues/1/comments", strings.NewReader(`{"body":"x"}`))

			got := TookThenLost(caller, request, apply)

			if got != tc.want {
				t.Errorf("TookThenLost = %d, want the status apply wrote, %d", got, tc.want)
			}
			if caller.Code != http.StatusBadGateway {
				t.Errorf("the caller's answer = %d %s, want 502: the answer to the write was lost", caller.Code, caller.Body.String())
			}
			if strings.Contains(caller.Body.String(), `"id"`) {
				t.Errorf("the caller's body = %s, want none of GitHub's answer", caller.Body.String())
			}
			if applied != tc.applied {
				t.Errorf("apply ran %d times, want %d", applied, tc.applied)
			}
		})
	}
}
