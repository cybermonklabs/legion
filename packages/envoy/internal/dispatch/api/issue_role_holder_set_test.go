package api

import (
	"net/http"
	"strings"
	"testing"
)

// publishRoleHolderSet publishes an issue's whole by-session set through PUT
// /api/v2/issues/{key}/role-holder-session-set as the daemon of project ACME does, and answers the set
// stored.
func publishRoleHolderSet(t *testing.T, handler http.Handler, issueKey string, holders []issueRoleHolderSetEntry) issueRoleHolderSet {
	t.Helper()
	response := bearerRequest(t, handler, http.MethodPut, "/api/v2/issues/"+issueKey+"/role-holder-session-set",
		map[string]any{"holders": holders, "actor": daemonSessionOf("ACME")})
	if response.Code != http.StatusOK {
		t.Fatalf("publish %v on %s: status=%d body=%s", holders, issueKey, response.Code, response.Body.String())
	}
	return decodeBody[issueRoleHolderSet](t, response)
}

// readRoleHolderSet reads an issue's stored by-session set back off GET
// /api/v2/issues/{key}/role-holder-session-set.
func readRoleHolderSet(t *testing.T, handler http.Handler, issueKey string) issueRoleHolderSet {
	t.Helper()
	response := dispatchRequest(t, handler, http.MethodGet, "/api/v2/issues/"+issueKey+"/role-holder-session-set", nil, "alice")
	if response.Code != http.StatusOK {
		t.Fatalf("read the role-holder set of %s: status=%d body=%s", issueKey, response.Code, response.Body.String())
	}
	return decodeBody[issueRoleHolderSet](t, response)
}

// The /api/v2 set carries the claim each holder holds its role by and whether that claim works the
// role's step, and it holds two sessions of one role: the keyed agent that works the tester's step
// beside the tester's own claim. The set answers both, ordered by role then session. The /api/v1
// set answers the fold, one session per role — the holder whose claim works the step — with no
// claim, as the release before answered it, and a session that holds a role by either claim reads
// its role (heldRole, the results route's read).
func TestV2RoleHolderSetCarriesClaimAndWorksStep(t *testing.T) {
	t.Parallel()
	handler, database, _ := newTestServer(t, testServerOptions{})
	issue := roleHolderIssue(t, handler)
	tok := func(role string) string { return "legion-acme-" + strings.ToLower(issue) + "-" + role }
	set := []issueRoleHolderSetEntry{
		{Role: "architect", Session: "ses-arch", Claim: tok("architect"), WorksStep: true},
		{Role: "tester", Session: "ses-own", Claim: tok("tester")},
		{Role: "tester", Session: "ses-keyed", Claim: tok("implementer"), WorksStep: true},
	}
	published := publishRoleHolderSet(t, handler, issue, set)
	want := []issueRoleHolderSetRecord{
		{Role: "architect", Session: "ses-arch", Claim: tok("architect"), WorksStep: true},
		{Role: "tester", Session: "ses-keyed", Claim: tok("implementer"), WorksStep: true},
		{Role: "tester", Session: "ses-own", Claim: tok("tester"), WorksStep: false},
	}
	if len(published.Holders) != len(want) {
		t.Fatalf("the set answered %+v, want the three holders of %v", published.Holders, want)
	}
	for i, holder := range want {
		got := published.Holders[i]
		if got.Role != holder.Role || got.Session != holder.Session || got.Claim != holder.Claim || got.WorksStep != holder.WorksStep {
			t.Fatalf("holder %d = %+v, want %+v", i, got, holder)
		}
	}
	if read := readRoleHolderSet(t, handler, issue); len(read.Holders) != 3 || read.Holders[1].Session != "ses-keyed" || !read.Holders[1].WorksStep {
		t.Fatalf("the GET answered %+v, want the three holders by session with the keyed tester working the step", read.Holders)
	}

	// The /api/v1 set is the fold: the tester's keyed session, which works the step, and no claim.
	v1 := readRoleHolders(t, handler, issue)
	if len(v1.Holders) != 2 || v1.Holders[0].Role != "architect" || v1.Holders[0].Session != "ses-arch" ||
		v1.Holders[1].Role != "tester" || v1.Holders[1].Session != "ses-keyed" {
		t.Fatalf("the /api/v1 set answered %+v, want the fold architect=ses-arch and tester=ses-keyed", v1.Holders)
	}

	// Both sessions of the tester read their role, the secondary one included.
	requireHeldRole(t, database, issue, "ses-keyed", "tester")
	requireHeldRole(t, database, issue, "ses-own", "tester")
	requireHeldRole(t, database, issue, "ses-arch", "architect")

	// A publication that flips a holder's works_step is a change, and the new value reads back.
	flipped := []issueRoleHolderSetEntry{
		{Role: "architect", Session: "ses-arch", Claim: tok("architect"), WorksStep: true},
		{Role: "tester", Session: "ses-own", Claim: tok("tester"), WorksStep: true},
		{Role: "tester", Session: "ses-keyed", Claim: tok("implementer")},
	}
	moved := publishRoleHolderSet(t, handler, issue, flipped)
	// The fold now names the tester's own session, which works the step.
	if moved.Holders[1].Session != "ses-keyed" || moved.Holders[1].WorksStep {
		t.Fatalf("after the flip the keyed tester = %+v, want works_step false", moved.Holders[1])
	}
	if v1 := readRoleHolders(t, handler, issue); v1.Holders[1].Session != "ses-own" {
		t.Fatalf("after the flip the /api/v1 fold names the tester %s, want ses-own, which now works the step", v1.Holders[1].Session)
	}
}

// The /api/v2 route refuses a claim named twice, a claim of another issue and a claim that is no
// claim token, each 400 INVALID_ROLE_HOLDER, and stores nothing — the claim checks the /api/v1
// route carried before the by-session change moved them here.
func TestV2RoleHolderSetRefusesABadClaim(t *testing.T) {
	t.Parallel()
	handler, _, _ := newTestServer(t, testServerOptions{})
	issue := roleHolderIssue(t, handler)
	tester := "legion-acme-" + strings.ToLower(issue) + "-tester"
	refused := map[string][]issueRoleHolderSetEntry{
		"a claim named twice": {
			{Role: "tester", Session: "ses-a", Claim: tester},
			{Role: "implementer", Session: "ses-b", Claim: tester},
		},
		"a claim of another issue":       {{Role: "tester", Session: "ses-a", Claim: "legion-acme-acme-999-tester"}},
		"a claim that is no claim token": {{Role: "tester", Session: "ses-a", Claim: "tester"}},
	}
	for name, holders := range refused {
		response := bearerRequest(t, handler, http.MethodPut, "/api/v2/issues/"+issue+"/role-holder-session-set",
			map[string]any{"holders": holders, "actor": daemonSessionOf("ACME")})
		code, _ := refusalOf(t, response)
		if response.Code != http.StatusBadRequest || code != "INVALID_ROLE_HOLDER" {
			t.Errorf("%s: status=%d body=%s, want 400 INVALID_ROLE_HOLDER", name, response.Code, response.Body.String())
		}
	}
	if set := readRoleHolderSet(t, handler, issue); len(set.Holders) != 0 {
		t.Fatalf("the set holds %+v after the refusals, want none", set.Holders)
	}
}
