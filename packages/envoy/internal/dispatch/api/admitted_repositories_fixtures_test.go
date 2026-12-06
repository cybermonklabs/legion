package api

//ci:reads packages/contracts/fixtures/dispatch-admitted-repositories/*

import (
	"net/http"
	"testing"
)

// Fixtures are actual HTTP answers. -update captures them; ordinary runs compare them. Both the
// access account and shared watch must produce the same two-key answer and whole-read refusal.
func TestTheAdmittedRepositoriesAnswersAreFixtures(t *testing.T) {
	t.Parallel()
	r := newPrivacyRouteRig(t)
	r.defaultRepository("example/default")
	r.create("Admitted member workload", "example/member", http.StatusCreated)
	capture := func(name, key string) {
		t.Helper()
		for _, who := range []string{"access", "session-watch"} {
			raw := r.expect(http.MethodGet, admittedRepositoriesPath(key), who, nil, http.StatusOK, "")
			requireAdmittedAnswer(t, key, raw)
			requirePrivacyFixture(t, "dispatch-admitted-repositories", name, http.StatusOK, raw)
		}
	}
	capture("public", r.key)
	since := r.close()
	r.join("example/pending")
	capture("closing", r.key)
	r.confirmExcept(since)
	r.ageFloor()
	r.completeCode("")
	capture("private", r.key)
	createSuggestionProject(t, r.handler, "EMPTY")
	capture("empty", "EMPTY")
	faults := &statementFaults{}
	r.faulted(faults)
	defer faults.disarm()
	for _, who := range []string{"access", "session-watch"} {
		faults.arm(faultAfterFirstRow, admittedRepositoriesQuery)
		status, raw := r.request(http.MethodGet, admittedRepositoriesPath(r.key), who, nil)
		requireUnreadAnswer(t, status, raw)
		if faults.times() != 1 {
			t.Fatal("the database connection was not cut after its first result row")
		}
		requirePrivacyFixture(t, "dispatch-admitted-repositories", "unavailable", status, raw)
	}
}
