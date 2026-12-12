package api

import (
	"net/http"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/store"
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

// The role-holder GETs, each publication's previous event fold and both v2 routes' no-op comparison
// read the complete by-session set. No publication writes issue_role_holders, so each subtest holds
// that table to no row of the project: a read of it would answer no holder. A complete-set
// republication writes nothing, and puts no fold in issue_role_holders.
func TestTheRoleHolderReadsUseTheTableBySession(t *testing.T) {
	t.Parallel()
	t.Run("GET", func(t *testing.T) {
		t.Parallel()
		handler, database, _ := newTestServer(t, testServerOptions{})
		issue := roleHolderIssue(t, handler)
		published := publishRoleHolderSessionSet(t, handler, issue, []issueRoleHolderSetEntry{
			{Role: "tester", Session: "ses-a", Claim: claimTokenOf(issue, "implementer")},
			{Role: "tester", Session: "ses-z", Claim: claimTokenOf(issue, "tester")},
		})
		// Make ses-z older on the database's clock, so the newest holder beats the session
		// tie-break without a sleep. Works-step and tied-session winners have existing tests.
		if _, err := database.Pool.Exec(t.Context(), `
			update issue_role_session_holders set recorded_at = recorded_at - interval '1 hour'
			where issue_key = $1 and session = 'ses-z'
		`, issue); err != nil {
			t.Fatalf("make ses-z the older holder: %v", err)
		}
		requireNoLegacyRoleHolderState(t, database, "ACME")
		want := issueRoleHolders{Issue: issue, Holders: []issueRoleHolderRecord{
			{Role: "tester", Session: "ses-a", RecordedAt: published.Holders[0].RecordedAt},
		}}
		for _, path := range []string{
			"/api/v1/issues/" + issue + "/role-holders",
			"/api/v2/issues/" + issue + "/role-holder-set",
		} {
			response := dispatchRequest(t, handler, http.MethodGet, path, nil, "alice")
			if response.Code != http.StatusOK {
				t.Fatalf("GET %s: status=%d body=%s", path, response.Code, response.Body.String())
			}
			answer := decodeStrict[issueRoleHolders](t, response)
			if !sameRoleHolderAnswer(answer, want) {
				t.Errorf("GET %s answered %+v, want the authoritative fold %+v", path, answer, want)
			}
		}
	})

	t.Run("previous event fold", func(t *testing.T) {
		t.Parallel()
		handler, database, _ := newTestServer(t, testServerOptions{})
		issue := roleHolderIssue(t, handler)
		before := publishRoleHolderSessionSet(t, handler, issue, []issueRoleHolderSetEntry{
			{Role: "tester", Session: "ses-a", Claim: claimTokenOf(issue, "implementer"), WorksStep: true},
			{Role: "tester", Session: "ses-z", Claim: claimTokenOf(issue, "tester")},
		})
		requireNoLegacyRoleHolderState(t, database, "ACME")
		after := publishRoleHolders(t, handler, issue, []issueRoleHolder{{Role: "tester", Session: "ses-next"}})
		changes := roleHolderEvents(t, handler, issue)
		if len(changes) != 2 {
			t.Fatalf("the two changing publications appended %d events, want two: %+v", len(changes), changes)
		}
		change := changes[1]
		wantPrevious := issueRoleHolders{Issue: issue, Holders: []issueRoleHolderRecord{
			{Role: "tester", Session: "ses-a", RecordedAt: before.Holders[0].RecordedAt},
		}}
		if previous := (issueRoleHolders{Issue: change.Payload.Key, Holders: change.Payload.PreviousHolders}); !sameRoleHolderAnswer(previous, wantPrevious) {
			t.Errorf("the event's previous fold is %+v, want the authoritative before set's fold %+v", previous, wantPrevious)
		}
		if current := (issueRoleHolders{Issue: change.Payload.Key, Holders: change.Payload.Holders}); !sameRoleHolderAnswer(current, after) {
			t.Errorf("the event's current fold is %+v, want the publication's answer %+v", current, after)
		}
		if read := readRoleHolders(t, handler, issue); !sameRoleHolderAnswer(read, after) {
			t.Errorf("the changed publication reads back as %+v, want %+v", read, after)
		}
		requireNoLegacyRoleHolderState(t, database, "ACME")
		wantSession := issueRoleHolderSet{Issue: issue, Holders: []issueRoleHolderSetRecord{
			{Role: "tester", Session: "ses-next", RecordedAt: after.Holders[0].RecordedAt},
		}}
		if set := readRoleHolderSessionSet(t, handler, issue); !sameRoleHolderSetAnswer(set, wantSession) {
			t.Errorf("the changed by-session set is %+v, want %+v", set, wantSession)
		}
	})

	t.Run("no-op compare", func(t *testing.T) {
		t.Parallel()
		for _, tc := range []struct {
			name string
			body any
		}{
			{"role-holder-set", []issueRoleHolder{{Role: "architect", Session: "ses-o"}}},
			{"role-holder-session-set", []issueRoleHolderSetEntry{{Role: "architect", Session: "ses-o"}}},
		} {
			t.Run("a complete set repairs no legacy fold through "+tc.name, func(t *testing.T) {
				t.Parallel()
				handler, database, _ := newTestServer(t, testServerOptions{})
				issue := roleHolderIssue(t, handler)
				set := publishRoleHolderSessionSet(t, handler, issue, []issueRoleHolderSetEntry{
					{Role: "architect", Session: "ses-o"},
				})
				// issue_role_holders holds no fold of the set: a check that read that table would
				// take the set as changed and write it.
				requireNoLegacyRoleHolderState(t, database, "ACME")
				want := issueRoleHolders{Issue: issue, Holders: []issueRoleHolderRecord{
					{Role: "architect", Session: "ses-o", RecordedAt: set.Holders[0].RecordedAt},
				}}
				beforeEvents := roleHolderEvents(t, handler, issue)
				refuseRoleHolderWrites(t, database)

				response := bearerRequest(t, handler, http.MethodPut, "/api/v2/issues/"+issue+"/"+tc.name,
					map[string]any{"holders": tc.body, "actor": daemonSessionOf("ACME")})
				if response.Code != http.StatusOK {
					t.Fatalf("republish the complete set: status=%d body=%s, want 200 and no write", response.Code, response.Body.String())
				}
				// A write's answer carries the write's recipients beside its own fields
				// (write_recipients); decodeStrict refuses any other member.
				if tc.name == "role-holder-set" {
					if answer := decodeStrict[struct {
						issueRoleHolders
						writeRecipientFields
					}](t, response); !sameRoleHolderAnswer(answer.issueRoleHolders, want) {
						t.Errorf("the republication answered %+v, want the authoritative fold %+v", answer.issueRoleHolders, want)
					}
				} else if answer := decodeStrict[struct {
					issueRoleHolderSet
					writeRecipientFields
				}](t, response); !sameRoleHolderSetAnswer(answer.issueRoleHolderSet, set) {
					t.Errorf("the republication answered %+v, want the complete authoritative set %+v", answer.issueRoleHolderSet, set)
				}
				requireNoLegacyRoleHolderState(t, database, "ACME")
				if read := readRoleHolderSessionSet(t, handler, issue); !sameRoleHolderSetAnswer(read, set) {
					t.Errorf("the republication changed the by-session set: %+v, want %+v", read, set)
				}
				if changes := roleHolderEvents(t, handler, issue); len(changes) != len(beforeEvents) {
					t.Errorf("the republication appended an event: before=%+v after=%+v", beforeEvents, changes)
				}
			})
		}

		// The set decides the comparison, not its fold. ses-k works the step and wins the fold,
		// while the set holds ses-o too.
		t.Run("a complete set writes nothing through role-holder-session-set", func(t *testing.T) {
			t.Parallel()
			handler, database, _ := newTestServer(t, testServerOptions{})
			issue := roleHolderIssue(t, handler)
			stored := publishRoleHolderSessionSet(t, handler, issue, []issueRoleHolderSetEntry{
				{Role: "architect", Session: "ses-k", Claim: claimTokenOf(issue, "architect"), WorksStep: true},
				{Role: "architect", Session: "ses-o"},
			})
			beforeEvents := roleHolderEvents(t, handler, issue)
			refuseRoleHolderWrites(t, database)
			response := bearerRequest(t, handler, http.MethodPut, "/api/v2/issues/"+issue+"/role-holder-session-set",
				map[string]any{"holders": []issueRoleHolderSetEntry{
					{Role: "architect", Session: "ses-o"},
					{Role: "architect", Session: "ses-k", Claim: claimTokenOf(issue, "architect"), WorksStep: true},
				}, "actor": daemonSessionOf("ACME")})
			if response.Code != http.StatusOK {
				t.Fatalf("a complete-set republication must not write: status=%d body=%s", response.Code, response.Body.String())
			}
			if answer := decodeStrict[struct {
				issueRoleHolderSet
				writeRecipientFields
			}](t, response); !sameRoleHolderSetAnswer(answer.issueRoleHolderSet, stored) {
				t.Errorf("the no-op answered %+v, want the complete authoritative set %+v", answer.issueRoleHolderSet, stored)
			}
			// A different set must reach the refusal, proving the successful republication
			// avoided the write path rather than attempting a rewrite.
			refused := bearerRequest(t, handler, http.MethodPut, "/api/v2/issues/"+issue+"/role-holder-session-set",
				map[string]any{"holders": []issueRoleHolderSetEntry{{Role: "architect", Session: "ses-changed"}}, "actor": daemonSessionOf("ACME")})
			if refused.Code != http.StatusInternalServerError {
				t.Fatalf("the database did not refuse a changing publication: status=%d body=%s", refused.Code, refused.Body.String())
			}
			if read := readRoleHolderSessionSet(t, handler, issue); !sameRoleHolderSetAnswer(read, stored) {
				t.Errorf("the no-op or refused change altered the by-session set: %+v, want %+v", read, stored)
			}
			requireNoLegacyRoleHolderState(t, database, "ACME")
			if changes := roleHolderEvents(t, handler, issue); len(changes) != len(beforeEvents) {
				t.Errorf("the no-op or refused change appended an event: before=%+v after=%+v", beforeEvents, changes)
			}
		})
	})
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
	published := decodeStrict[struct {
		issueRoleHolders
		writeRecipientFields
	}](t, response).issueRoleHolders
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
	if answer := decodeStrict[struct {
		issueRoleHolders
		writeRecipientFields
	}](t, again); !sameRoleHolderAnswer(answer.issueRoleHolders, published) {
		t.Fatalf("the v2 fold no-op answered %+v, want %+v", answer.issueRoleHolders, published)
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
	if answer := decodeStrict[struct {
		issueRoleHolderSet
		writeRecipientFields
	}](t, again); !sameRoleHolderSetAnswer(answer.issueRoleHolderSet, two) {
		t.Fatalf("the by-session no-op answered %+v, want %+v", answer.issueRoleHolderSet, two)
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
	after := decodeStrict[struct {
		issueRoleHolders
		writeRecipientFields
	}](t, response).issueRoleHolders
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

// refuseRoleHolderWrites installs, in this test's own database, a statement trigger that refuses
// every write of issue_role_session_holders, so a publication that reaches the write path answers
// 500 and only a publication that changes nothing answers 200.
func refuseRoleHolderWrites(t *testing.T, database *store.Store) {
	t.Helper()
	if _, err := database.Pool.Exec(t.Context(), `
		create function role_holder_refuse_write() returns trigger language plpgsql as $$
		begin raise exception 'a complete-set republication must not write'; end $$;
		create trigger role_holder_refuse_write
		  before insert or update or delete on issue_role_session_holders
		  for each statement execute function role_holder_refuse_write()
	`); err != nil {
		t.Fatalf("install the private fixture's write refusal: %v", err)
	}
}
