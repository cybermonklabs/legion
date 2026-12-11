package api

import (
	"net/http"
	"testing"
)

// publishRoleHolderSessionSet publishes an issue's whole by-session set through PUT
// /api/v2/issues/{key}/role-holder-session-set as the daemon of project ACME does, and answers the set
// stored.
func publishRoleHolderSessionSet(t *testing.T, handler http.Handler, issueKey string, holders []issueRoleHolderSetEntry) issueRoleHolderSet {
	t.Helper()
	response := bearerRequest(t, handler, http.MethodPut, "/api/v2/issues/"+issueKey+"/role-holder-session-set",
		map[string]any{"holders": holders, "actor": daemonSessionOf("ACME")})
	if response.Code != http.StatusOK {
		t.Fatalf("publish %v on %s: status=%d body=%s", holders, issueKey, response.Code, response.Body.String())
	}
	return decodeBody[issueRoleHolderSet](t, response)
}

// readRoleHolderSessionSet reads an issue's stored by-session set back off GET
// /api/v2/issues/{key}/role-holder-session-set.
func readRoleHolderSessionSet(t *testing.T, handler http.Handler, issueKey string) issueRoleHolderSet {
	t.Helper()
	response := dispatchRequest(t, handler, http.MethodGet, "/api/v2/issues/"+issueKey+"/role-holder-session-set", nil, "alice")
	if response.Code != http.StatusOK {
		t.Fatalf("read the role-holder set of %s: status=%d body=%s", issueKey, response.Code, response.Body.String())
	}
	return decodeBody[issueRoleHolderSet](t, response)
}

// The role-holder-session-set carries the claim each holder holds its role by and whether that claim works the
// role's step, and it holds two sessions of one role: ses-keyed, the keyed agent that works the
// tester's step and the fold's winner, beside ses-own, the tester's own claim that the fold drops.
// The set answers both, ordered by role then session. The /api/v1
// set answers the fold, one session per role — the holder whose claim works the step — with no
// claim, as the release before answered it, and a session that holds a role by either claim reads
// its role (heldRole, the P0 check's read).
func TestV2RoleHolderSessionSetCarriesClaimAndWorksStep(t *testing.T) {
	t.Parallel()
	handler, database, _ := newTestServer(t, testServerOptions{})
	issue := roleHolderIssue(t, handler)
	set := []issueRoleHolderSetEntry{
		{Role: "architect", Session: "ses-arch", Claim: claimTokenOf(issue, "architect"), WorksStep: true},
		{Role: "tester", Session: "ses-own", Claim: claimTokenOf(issue, "tester")},
		{Role: "tester", Session: "ses-keyed", Claim: claimTokenOf(issue, "implementer"), WorksStep: true},
	}
	published := publishRoleHolderSessionSet(t, handler, issue, set)
	want := []issueRoleHolderSetRecord{
		{Role: "architect", Session: "ses-arch", Claim: claimTokenOf(issue, "architect"), WorksStep: true},
		{Role: "tester", Session: "ses-keyed", Claim: claimTokenOf(issue, "implementer"), WorksStep: true},
		{Role: "tester", Session: "ses-own", Claim: claimTokenOf(issue, "tester"), WorksStep: false},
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
	if read := readRoleHolderSessionSet(t, handler, issue); !sameRoleHolderSetAnswer(read, published) {
		t.Fatalf("the GET answered %+v, want all published sessions, claims, steps and times %+v", read, published)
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
		{Role: "architect", Session: "ses-arch", Claim: claimTokenOf(issue, "architect"), WorksStep: true},
		{Role: "tester", Session: "ses-own", Claim: claimTokenOf(issue, "tester"), WorksStep: true},
		{Role: "tester", Session: "ses-keyed", Claim: claimTokenOf(issue, "implementer")},
	}
	moved := publishRoleHolderSessionSet(t, handler, issue, flipped)
	if moved.Holders[1].Session != "ses-keyed" || moved.Holders[1].WorksStep {
		t.Fatalf("after the flip the keyed tester = %+v, want works_step false", moved.Holders[1])
	}
	if read := readRoleHolderSessionSet(t, handler, issue); !sameRoleHolderSetAnswer(read, moved) {
		t.Fatalf("after the flip the GET answered %+v, want all stored fields %+v", read, moved)
	}
	// The fold now names the tester's own session, which works the step.
	if v1 := readRoleHolders(t, handler, issue); v1.Holders[1].Session != "ses-own" {
		t.Fatalf("after the flip the /api/v1 fold names the tester %s, want ses-own, which now works the step", v1.Holders[1].Session)
	}
}

// The role-holder-session-set route refuses a claim named twice, a claim of another issue, a claim
// that is no claim token, and works_step with no claim, each 400 INVALID_ROLE_HOLDER, and stores
// nothing — the claim checks the by-session route carries.
func TestV2RoleHolderSessionSetRefusesABadClaim(t *testing.T) {
	t.Parallel()
	handler, _, _ := newTestServer(t, testServerOptions{})
	issue := roleHolderIssue(t, handler)
	tester := claimTokenOf(issue, "tester")
	refused := map[string][]issueRoleHolderSetEntry{
		"a claim named twice": {
			{Role: "tester", Session: "ses-a", Claim: tester},
			{Role: "implementer", Session: "ses-b", Claim: tester},
		},
		"a claim of another issue":       {{Role: "tester", Session: "ses-a", Claim: claimTokenOf("ACME-999", "tester")}},
		"a claim that is no claim token": {{Role: "tester", Session: "ses-a", Claim: "tester"}},
		"works_step with no claim":       {{Role: "tester", Session: "ses-a", WorksStep: true}},
	}
	for name, holders := range refused {
		response := bearerRequest(t, handler, http.MethodPut, "/api/v2/issues/"+issue+"/role-holder-session-set",
			map[string]any{"holders": holders, "actor": daemonSessionOf("ACME")})
		code, _ := refusalOf(t, response)
		if response.Code != http.StatusBadRequest || code != "INVALID_ROLE_HOLDER" {
			t.Errorf("%s: status=%d body=%s, want 400 INVALID_ROLE_HOLDER", name, response.Code, response.Body.String())
		}
	}
	if set := readRoleHolderSessionSet(t, handler, issue); len(set.Holders) != 0 {
		t.Fatalf("the set holds %+v after the refusals, want none", set.Holders)
	}
}

// role-holder-set's no-op check reads the by-session set, so a role-holder-set PUT equal to the
// one-session-per-role fold, but not to the whole by-session set, is a change: it clears a session
// the fold hides. Both testers have no claim and do not work the step; ses-b wins the session
// tie-break, so publishing ses-b alone changes no visible fold member or claim metadata but must
// still remove ses-a. A check that compares the fold alone leaves ses-a.
func TestRoleHolderSetClearsASessionTheFoldHides(t *testing.T) {
	t.Parallel()
	handler, database, _ := newTestServer(t, testServerOptions{})
	issue := roleHolderIssue(t, handler)
	publishRoleHolderSessionSet(t, handler, issue, []issueRoleHolderSetEntry{
		{Role: "tester", Session: "ses-a"},
		{Role: "tester", Session: "ses-b"},
	})
	requireHeldRole(t, database, issue, "ses-a", "tester")
	before := readRoleHolders(t, handler, issue)
	if len(before.Holders) != 1 || before.Holders[0].Session != "ses-b" {
		t.Fatalf("before the lossy publication the fold holds %+v, want ses-b", before.Holders)
	}

	response := bearerRequest(t, handler, http.MethodPut, "/api/v2/issues/"+issue+"/role-holder-set",
		map[string]any{"holders": []issueRoleHolder{{Role: "tester", Session: "ses-b"}}, "actor": daemonSessionOf("ACME")})
	if response.Code != http.StatusOK {
		t.Fatalf("role-holder-set of the fold: status=%d body=%s", response.Code, response.Body.String())
	}
	if answer := decodeBody[issueRoleHolders](t, response); !sameRoleHolderAnswer(answer, before) {
		t.Fatalf("the lossy publication answered %+v, want the unchanged visible fold %+v", answer, before)
	}
	requireHeldRole(t, database, issue, "ses-a", "")
	if set := readRoleHolderSessionSet(t, handler, issue); len(set.Holders) != 1 || set.Holders[0].Session != "ses-b" {
		t.Fatalf("after the role-holder-set the by-session set holds %+v, want ses-b alone", set.Holders)
	}
}

// role-holder-set folds to one session per role, so a role named twice is refused 400, as the
// /api/v1 route refuses it (its shape's oneSessionPerRole on). Control: the shape with
// oneSessionPerRole off takes the doubled role.
func TestRoleHolderSetRefusesADoubledRole(t *testing.T) {
	t.Parallel()
	handler, _, _ := newTestServer(t, testServerOptions{})
	issue := roleHolderIssue(t, handler)
	response := bearerRequest(t, handler, http.MethodPut, "/api/v2/issues/"+issue+"/role-holder-set",
		map[string]any{"holders": []issueRoleHolder{
			{Role: "tester", Session: "ses-a"}, {Role: "tester", Session: "ses-b"},
		}, "actor": daemonSessionOf("ACME")})
	code, _ := refusalOf(t, response)
	if response.Code != http.StatusBadRequest || code != "INVALID_ROLE_HOLDER" {
		t.Fatalf("a doubled role to role-holder-set: status=%d body=%s, want 400 INVALID_ROLE_HOLDER", response.Code, response.Body.String())
	}
	if set := readRoleHolderSessionSet(t, handler, issue); len(set.Holders) != 0 {
		t.Fatalf("after the refusal the by-session set holds %+v, want none", set.Holders)
	}
}

// Every holder route works while the legacy table is inaccessible by its production name. The
// test renames it before the first publication, so no prepared holder statement can retain it.
// The owner-lock fixture distinguishes a genuine v2 no-op from a successful rewrite.
func TestV1RoleHoldersReadAndWriteTheTableBySessionAlone(t *testing.T) {
	t.Parallel()
	tour := newRouteTour(t)
	issue := tour.issue(t)
	if _, err := tour.database.Pool.Exec(t.Context(), `
		alter table issue_role_holders rename to unused_role_holder_fold
	`); err != nil {
		t.Fatalf("make the legacy table inaccessible to holder statements: %v", err)
	}

	response := putRoleHoldersAs(t, tour.handler, issue.Key, roleHolderPublication(issue, reversedTour(tourHolders)).Body)
	if response.Code != http.StatusOK {
		t.Fatalf("v1 publication with no legacy table: %d %s", response.Code, response.Body.String())
	}
	published := decodeStrict[issueRoleHolders](t, response)
	if published.Issue != issue.Key || len(published.Holders) != len(tourHolders) {
		t.Fatalf("v1 publication answered %+v, want %s with %v", published, issue.Key, tourHolders)
	}
	for i, want := range tourHolders {
		got := published.Holders[i]
		if got.Role != want.Role || got.Session != want.Session || got.RecordedAt.IsZero() {
			t.Fatalf("v1 holder %d = %+v, want %+v with its recorded time", i, got, want)
		}
	}
	requireFold := func(want issueRoleHolders) {
		t.Helper()
		for _, path := range []string{
			"/api/v1/issues/" + issue.Key + "/role-holders",
			"/api/v2/issues/" + issue.Key + "/role-holder-set",
		} {
			read := dispatchRequest(t, tour.handler, http.MethodGet, path, nil, "alice")
			if read.Code != http.StatusOK {
				t.Fatalf("GET %s: %d %s", path, read.Code, read.Body.String())
			}
			if answer := decodeStrict[issueRoleHolders](t, read); !sameRoleHolderAnswer(answer, want) {
				t.Fatalf("GET %s answered %+v, want %+v", path, answer, want)
			}
		}
	}
	requireFold(published)
	if again := publishRoleHolders(t, tour.handler, issue.Key, tourHolders); !sameRoleHolderAnswer(again, published) {
		t.Fatalf("the v1 republication changed pair times: %+v, want %+v", again, published)
	}

	foldRoute := tour.stepRoute(t, tourStep{Method: http.MethodPut, Pattern: "/issues/{key}/role-holder-set"})
	republished := tour.request(t, foldRoute, roleHolderPublication(issue, reversedTour(tourHolders)), "")
	again := tour.answersWhileTheIssueLockIsHeld(t, issue.Key, republished)
	if again.Code != http.StatusOK {
		t.Fatalf("the v2 fold no-op with no legacy table: %d %s", again.Code, again.Body.String())
	}
	if answer := decodeStrict[issueRoleHolders](t, again); !sameRoleHolderAnswer(answer, published) {
		t.Fatalf("the v2 fold no-op answered %+v, want %+v", answer, published)
	}

	holders := []issueRoleHolderSetEntry{
		{Role: "implementer", Session: tourHolders[0].Session},
		{Role: "tester", Session: "ses-a", Claim: claimTokenOf(issue.Key, "implementer"), WorksStep: true},
		{Role: "tester", Session: "ses-z", Claim: claimTokenOf(issue.Key, "tester")},
	}
	two := tour.publishRoleHolderSessionSet(t, issue, reversedTour(holders))
	if two.Issue != issue.Key || len(two.Holders) != len(holders) {
		t.Fatalf("the by-session publication answered %+v, want all three holders of %s", two, issue.Key)
	}
	for i, want := range holders {
		got := two.Holders[i]
		if got.Role != want.Role || got.Session != want.Session || got.Claim != want.Claim ||
			got.WorksStep != want.WorksStep || got.RecordedAt.IsZero() {
			t.Fatalf("by-session holder %d = %+v, want %+v with its recorded time", i, got, want)
		}
		requireHeldRole(t, tour.database, issue.Key, got.Session, got.Role)
	}
	if !two.Holders[0].RecordedAt.Equal(published.Holders[0].RecordedAt) {
		t.Fatalf("the kept implementer's recorded time changed: %+v, want %+v", two.Holders[0], published.Holders[0])
	}
	read := dispatchRequest(t, tour.handler, http.MethodGet, "/api/v2/issues/"+issue.Key+"/role-holder-session-set", nil, "alice")
	if read.Code != http.StatusOK {
		t.Fatalf("the by-session GET with no legacy table: %d %s", read.Code, read.Body.String())
	}
	if answer := decodeStrict[issueRoleHolderSet](t, read); !sameRoleHolderSetAnswer(answer, two) {
		t.Fatalf("the by-session GET answered %+v, want every stored field %+v", answer, two)
	}
	wantFold := issueRoleHolders{Issue: issue.Key, Holders: []issueRoleHolderRecord{
		published.Holders[0],
		{Role: "tester", Session: "ses-a", RecordedAt: two.Holders[1].RecordedAt},
	}}
	requireFold(wantFold)

	sessionRoute := tour.stepRoute(t, tourStep{Method: http.MethodPut, Pattern: "/issues/{key}/role-holder-session-set"})
	republished = tour.request(t, sessionRoute, roleHolderPublication(issue, reversedTour(holders)), "")
	again = tour.answersWhileTheIssueLockIsHeld(t, issue.Key, republished)
	if again.Code != http.StatusOK {
		t.Fatalf("the by-session no-op with no legacy table: %d %s", again.Code, again.Body.String())
	}
	if answer := decodeStrict[issueRoleHolderSet](t, again); !sameRoleHolderSetAnswer(answer, two) {
		t.Fatalf("the by-session no-op answered %+v, want %+v", answer, two)
	}
	if changes := roleHolderEvents(t, tour.handler, issue.Key); len(changes) != 2 {
		t.Fatalf("the two changes and their republications made %d events, want two: %+v", len(changes), changes)
	}

	// With neither tester working the step, the newest holder wins before the session tie-break.
	// Move ses-z back on the database's clock rather than sleeping; ses-a's time stays unchanged.
	if _, err := tour.database.Pool.Exec(t.Context(), `
		update issue_role_session_holders set works_step = false where issue_key = $1
	`, issue.Key); err != nil {
		t.Fatalf("clear the works-step preference: %v", err)
	}
	if _, err := tour.database.Pool.Exec(t.Context(), `
		update issue_role_session_holders set recorded_at = recorded_at - interval '1 hour'
		where issue_key = $1 and session = 'ses-z'
	`, issue.Key); err != nil {
		t.Fatalf("make ses-z the older holder: %v", err)
	}
	requireFold(wantFold)

	response = putRoleHoldersAs(t, tour.handler, issue.Key,
		roleHolderPublication(issue, []issueRoleHolder{{Role: "architect", Session: "ses-next"}}).Body)
	if response.Code != http.StatusOK {
		t.Fatalf("the changing v1 publication with no legacy table: %d %s", response.Code, response.Body.String())
	}
	after := decodeStrict[issueRoleHolders](t, response)
	if after.Issue != issue.Key || len(after.Holders) != 1 || after.Holders[0].Role != "architect" ||
		after.Holders[0].Session != "ses-next" || after.Holders[0].RecordedAt.IsZero() {
		t.Fatalf("the changing v1 publication answered %+v, want architect=ses-next with its time", after)
	}
	requireFold(after)
	if set := readRoleHolderSessionSet(t, tour.handler, issue.Key); len(set.Holders) != 1 ||
		set.Holders[0].Session != "ses-next" || set.Holders[0].Claim != "" || set.Holders[0].WorksStep ||
		!set.Holders[0].RecordedAt.Equal(after.Holders[0].RecordedAt) {
		t.Fatalf("the v1 write left %+v, want its one authoritative pair with no claim or step", set)
	}
	changes := roleHolderEvents(t, tour.handler, issue.Key)
	if len(changes) != 3 {
		t.Fatalf("the three changing publications made %d events, want three: %+v", len(changes), changes)
	}
	change := changes[2]
	previous := issueRoleHolders{Issue: change.Payload.Key, Holders: change.Payload.PreviousHolders}
	current := issueRoleHolders{Issue: change.Payload.Key, Holders: change.Payload.Holders}
	if !sameRoleHolderAnswer(previous, wantFold) || !sameRoleHolderAnswer(current, after) {
		t.Fatalf("the event replaced %+v with %+v, want %+v with %+v", previous, current, wantFold, after)
	}
}
