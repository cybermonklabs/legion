package api

import (
	"net/http"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/legionclaim"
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
	if read := readRoleHolderSessionSet(t, handler, issue); len(read.Holders) != 3 || read.Holders[1].Session != "ses-keyed" || !read.Holders[1].WorksStep {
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
		{Role: "architect", Session: "ses-arch", Claim: claimTokenOf(issue, "architect"), WorksStep: true},
		{Role: "tester", Session: "ses-own", Claim: claimTokenOf(issue, "tester"), WorksStep: true},
		{Role: "tester", Session: "ses-keyed", Claim: claimTokenOf(issue, "implementer")},
	}
	moved := publishRoleHolderSessionSet(t, handler, issue, flipped)
	if moved.Holders[1].Session != "ses-keyed" || moved.Holders[1].WorksStep {
		t.Fatalf("after the flip the keyed tester = %+v, want works_step false", moved.Holders[1])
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

// Every reader uses issue_role_session_holders even when issue_role_holders holds no row for the
// issue. The three subtests isolate the legacy-shaped GETs, a changing publication's previous
// event fold, and both v2 routes' no-op comparison: the by-session set decides it and is what it
// answers, and a copy of the fold that drifted from the set makes the publication a change that
// repairs the copy, which the architect status-write exception still reads.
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
		clearLegacyRoleHolderFold(t, database, issue)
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
		clearLegacyRoleHolderFold(t, database, issue)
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
		legacy := readStoredRoleHolders(t, database, issue)
		requireStoredRoleHolders(t, legacy, []issueRoleHolder{{Role: "tester", Session: "ses-next"}}, false)
		if len(legacy) != 1 || !legacy[0].RecordedAt.Equal(after.Holders[0].RecordedAt) {
			t.Errorf("the stored legacy fold is %+v, want the changed answer's pair and time %+v", legacy, after.Holders)
		}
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
			t.Run("a drifted copy is repaired through "+tc.name, func(t *testing.T) {
				t.Parallel()
				handler, database, _ := newTestServer(t, testServerOptions{})
				issue := roleHolderIssue(t, handler)
				// A pre-expansion writer deletes the winner. Its real mirror removes ses-k from
				// the session set, but ses-o survives there, with no legacy row for its role.
				publishRoleHolderSessionSet(t, handler, issue, []issueRoleHolderSetEntry{
					{Role: "architect", Session: "ses-k", Claim: claimTokenOf(issue, "architect"), WorksStep: true},
					{Role: "architect", Session: "ses-o"},
				})
				if _, err := database.Pool.Exec(t.Context(), `
					delete from issue_role_holders
					where issue_key = $1
					  and (role, session) not in (select * from unnest($2::text[], $3::text[]))
				`, issue, []string{}, []string{}); err != nil {
					t.Fatalf("the release before's write removing ses-k: %v", err)
				}
				requireHeldRole(t, database, issue, "ses-k", "")
				set := readRoleHolderSessionSet(t, handler, issue)
				if len(set.Holders) != 1 || set.Holders[0].Session != "ses-o" {
					t.Fatalf("the by-session set holds %+v after the drift, want ses-o alone", set.Holders)
				}
				if legacy := readStoredRoleHolders(t, database, issue); len(legacy) != 0 {
					t.Fatalf("the legacy copy holds %+v after the drift, want no rows", legacy)
				}
				want := issueRoleHolders{Issue: issue, Holders: []issueRoleHolderRecord{
					{Role: "architect", Session: "ses-o", RecordedAt: set.Holders[0].RecordedAt},
				}}
				beforeEvents := roleHolderEvents(t, handler, issue)

				response := bearerRequest(t, handler, http.MethodPut, "/api/v2/issues/"+issue+"/"+tc.name,
					map[string]any{"holders": tc.body, "actor": daemonSessionOf("ACME")})
				if response.Code != http.StatusOK {
					t.Fatalf("republish the set the drifted copy no longer matches: status=%d body=%s", response.Code, response.Body.String())
				}
				if tc.name == "role-holder-set" {
					if answer := decodeStrict[issueRoleHolders](t, response); !sameRoleHolderAnswer(answer, want) {
						t.Errorf("the republication answered %+v, want the authoritative fold %+v", answer, want)
					}
				} else if answer := decodeStrict[issueRoleHolderSet](t, response); !sameRoleHolderSetAnswer(answer, set) {
					t.Errorf("the republication answered %+v, want the complete authoritative set %+v", answer, set)
				}
				legacy := readStoredRoleHolders(t, database, issue)
				requireStoredRoleHolders(t, legacy, []issueRoleHolder{{Role: "architect", Session: "ses-o"}}, false)
				if len(legacy) != 1 || !legacy[0].RecordedAt.Equal(set.Holders[0].RecordedAt) {
					t.Errorf("the repaired copy is %+v, want the set's pair and time %+v", legacy, set.Holders)
				}
				if read := readRoleHolderSessionSet(t, handler, issue); !sameRoleHolderSetAnswer(read, set) {
					t.Errorf("the repair changed the by-session set: %+v, want %+v", read, set)
				}
				if changes := roleHolderEvents(t, handler, issue); len(changes) != len(beforeEvents) {
					t.Errorf("the repair appended an event though the fold did not change: before=%+v after=%+v", beforeEvents, changes)
				}
			})
		}

		// The set decides the comparison, not the copy of the fold. ses-k works the step and wins
		// the fold, so the copy holds ses-k alone while the set holds ses-o too.
		t.Run("a complete set writes nothing through role-holder-session-set", func(t *testing.T) {
			t.Parallel()
			handler, database, _ := newTestServer(t, testServerOptions{})
			issue := roleHolderIssue(t, handler)
			stored := publishRoleHolderSessionSet(t, handler, issue, []issueRoleHolderSetEntry{
				{Role: "architect", Session: "ses-k", Claim: claimTokenOf(issue, "architect"), WorksStep: true},
				{Role: "architect", Session: "ses-o"},
			})
			beforeEvents := roleHolderEvents(t, handler, issue)
			if _, err := database.Pool.Exec(t.Context(), `
				create function role_holder_refuse_write() returns trigger language plpgsql as $$
				begin raise exception 'a complete-set republication must not write'; end $$;
				create trigger role_holder_refuse_write
				  before insert or update or delete on issue_role_session_holders
				  for each statement execute function role_holder_refuse_write();
				create trigger role_holder_refuse_write
				  before insert or update or delete on issue_role_holders
				  for each statement execute function role_holder_refuse_write()
			`); err != nil {
				t.Fatalf("install the private fixture's write refusal: %v", err)
			}
			response := bearerRequest(t, handler, http.MethodPut, "/api/v2/issues/"+issue+"/role-holder-session-set",
				map[string]any{"holders": []issueRoleHolderSetEntry{
					{Role: "architect", Session: "ses-o"},
					{Role: "architect", Session: "ses-k", Claim: claimTokenOf(issue, "architect"), WorksStep: true},
				}, "actor": daemonSessionOf("ACME")})
			if response.Code != http.StatusOK {
				t.Fatalf("a complete-set republication must not write: status=%d body=%s", response.Code, response.Body.String())
			}
			if answer := decodeStrict[issueRoleHolderSet](t, response); !sameRoleHolderSetAnswer(answer, stored) {
				t.Errorf("the no-op answered %+v, want the complete authoritative set %+v", answer, stored)
			}
			if changes := roleHolderEvents(t, handler, issue); len(changes) != len(beforeEvents) {
				t.Errorf("the no-op appended an event: before=%+v after=%+v", beforeEvents, changes)
			}
		})

		t.Run("a fold that hides a session removes it through role-holder-set", func(t *testing.T) {
			t.Parallel()
			handler, database, _ := newTestServer(t, testServerOptions{})
			issue := roleHolderIssue(t, handler)
			publishRoleHolderSessionSet(t, handler, issue, []issueRoleHolderSetEntry{
				{Role: "architect", Session: "ses-k", Claim: claimTokenOf(issue, "architect"), WorksStep: true},
				{Role: "architect", Session: "ses-o"},
			})
			fold := readRoleHolders(t, handler, issue)
			response := bearerRequest(t, handler, http.MethodPut, "/api/v2/issues/"+issue+"/role-holder-set",
				map[string]any{"holders": []issueRoleHolder{{Role: "architect", Session: "ses-k"}}, "actor": daemonSessionOf("ACME")})
			if response.Code != http.StatusOK {
				t.Fatalf("role-holder-set of the fold: status=%d body=%s", response.Code, response.Body.String())
			}
			if answer := decodeStrict[issueRoleHolders](t, response); !sameRoleHolderAnswer(answer, fold) {
				t.Errorf("the publication answered %+v, want the unchanged visible fold %+v", answer, fold)
			}
			requireHeldRole(t, database, issue, "ses-o", "")
			if set := readRoleHolderSessionSet(t, handler, issue); len(set.Holders) != 1 || set.Holders[0].Session != "ses-k" {
				t.Errorf("after the publication the by-session set holds %+v, want ses-k alone", set.Holders)
			}
		})
	})
}

// A republication that names the set an issue holds writes nothing only while issue_role_holders
// holds the fold of that set: the copy drifts when a server of the release before writes it alone,
// its mirror removing only the winner's session, and the architect status-write exception reads
// it. Each route repairs the copy. The fold's GET answers the by-session set whatever the copy
// holds, so the drift is read by SQL.
func TestRoleHolderV2ChecksRepairADriftedFold(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name  string
		route string
		body  any
	}{
		{"role-holder-set", "/role-holder-set", []issueRoleHolder{{Role: "architect", Session: "ses-o"}}},
		{"role-holder-session-set", "/role-holder-session-set", []issueRoleHolderSetEntry{{Role: "architect", Session: "ses-o"}}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			handler, database, _ := newTestServer(t, testServerOptions{})
			issue := roleHolderIssue(t, handler)
			// ses-k works the step by its claim (the fold's winner); ses-o holds none (the fold drops it).
			publishRoleHolderSessionSet(t, handler, issue, []issueRoleHolderSetEntry{
				{Role: "architect", Session: "ses-k", Claim: claimTokenOf(issue, "architect"), WorksStep: true},
				{Role: "architect", Session: "ses-o"},
			})
			// The release before's own write of a set that names no holder: its delete of the omitted
			// pairs, with no legion.role_holders_by_session setting, so the mirror trigger fires.
			if _, err := database.Pool.Exec(t.Context(), `
				delete from issue_role_holders
				where issue_key = $1
				  and (role, session) not in (select * from unnest($2::text[], $3::text[]))
			`, issue, []string{}, []string{}); err != nil {
				t.Fatalf("the release before's write removing ses-k: %v", err)
			}
			requireHeldRole(t, database, issue, "ses-k", "")
			if legacy := readStoredRoleHolders(t, database, issue); len(legacy) != 0 {
				t.Fatalf("the stored fold names %+v after the drift, want no architect", legacy)
			}
			if set := readRoleHolderSessionSet(t, handler, issue); len(set.Holders) != 1 || set.Holders[0].Session != "ses-o" {
				t.Fatalf("the by-session set holds %+v after the drift, want ses-o alone", set.Holders)
			}

			response := bearerRequest(t, handler, http.MethodPut, "/api/v2/issues/"+issue+tc.route,
				map[string]any{"holders": tc.body, "actor": daemonSessionOf("ACME")})
			if response.Code != http.StatusOK {
				t.Fatalf("%s of ses-o: status=%d body=%s", tc.name, response.Code, response.Body.String())
			}
			requireStoredRoleHolders(t, readStoredRoleHolders(t, database, issue),
				[]issueRoleHolder{{Role: "architect", Session: "ses-o"}}, false)
		})
	}
}

// Publications still write the fold into issue_role_holders so servers of the release before read
// no stale set while this release rolls. Each subtest reads issue_role_holders directly by SQL,
// never through the moved read helpers.
func TestTheRoleHolderPublicationsStillWriteTheLegacyFold(t *testing.T) {
	t.Parallel()
	readLegacyFold := func(t *testing.T, database *store.Store, issue string) issueRoleHolders {
		t.Helper()
		rows, err := database.Pool.Query(t.Context(), `
			select role, session, recorded_at
			from issue_role_holders
			where issue_key = $1
			order by array_position($2::text[], role) nulls last, role collate "C", session collate "C"
		`, issue, legionclaim.Roles)
		if err != nil {
			t.Fatalf("read issue_role_holders for %s: %v", issue, err)
		}
		defer rows.Close()
		holders := []issueRoleHolderRecord{}
		for rows.Next() {
			var record issueRoleHolderRecord
			if err := rows.Scan(&record.Role, &record.Session, &record.RecordedAt); err != nil {
				t.Fatalf("scan issue_role_holders for %s: %v", issue, err)
			}
			holders = append(holders, record)
		}
		if err := rows.Err(); err != nil {
			t.Fatalf("iterate issue_role_holders for %s: %v", issue, err)
		}
		return issueRoleHolders{Issue: issue, Holders: holders}
	}

	t.Run("v1 PUT", func(t *testing.T) {
		t.Parallel()
		handler, database, _ := newTestServer(t, testServerOptions{})
		issue := roleHolderIssue(t, handler)
		published := publishRoleHolders(t, handler, issue, []issueRoleHolder{
			{Role: "tester", Session: "ses-tester"},
			{Role: "architect", Session: "ses-arch"},
		})
		if got := readLegacyFold(t, database, issue); !sameRoleHolderAnswer(got, published) {
			t.Fatalf("issue_role_holders holds %+v after v1 PUT, want %+v", got, published)
		}
	})

	t.Run("v2 role-holder-session-set PUT", func(t *testing.T) {
		t.Parallel()
		handler, database, _ := newTestServer(t, testServerOptions{})
		issue := roleHolderIssue(t, handler)
		published := publishRoleHolderSessionSet(t, handler, issue, []issueRoleHolderSetEntry{
			{Role: "architect", Session: "ses-arch", Claim: claimTokenOf(issue, "architect"), WorksStep: true},
			{Role: "tester", Session: "ses-own", Claim: claimTokenOf(issue, "tester")},
			{Role: "tester", Session: "ses-keyed", Claim: claimTokenOf(issue, "implementer"), WorksStep: true},
		})
		recordedAt := make(map[string]issueRoleHolderSetRecord, len(published.Holders))
		for _, holder := range published.Holders {
			recordedAt[holder.Session] = holder
		}
		want := issueRoleHolders{Issue: issue, Holders: []issueRoleHolderRecord{
			{Role: "architect", Session: "ses-arch", RecordedAt: recordedAt["ses-arch"].RecordedAt},
			{Role: "tester", Session: "ses-keyed", RecordedAt: recordedAt["ses-keyed"].RecordedAt},
		}}
		if got := readLegacyFold(t, database, issue); !sameRoleHolderAnswer(got, want) {
			t.Fatalf("issue_role_holders holds %+v after v2 session-set PUT, want fold %+v", got, want)
		}
	})
}

// clearLegacyRoleHolderFold deletes the issue's rows from issue_role_holders alone in this test's
// own database. Setting legion.role_holders_by_session skips the mirror trigger so the state stays
// in issue_role_session_holders alone.
func clearLegacyRoleHolderFold(t *testing.T, database *store.Store, issue string) {
	t.Helper()
	tx, err := database.Pool.Begin(t.Context())
	if err != nil {
		t.Fatalf("begin clearing legacy fold: %v", err)
	}
	defer tx.Rollback(t.Context())
	if _, err := tx.Exec(t.Context(), `set local legion.role_holders_by_session = 'on'`); err != nil {
		t.Fatalf("mark the legacy-only fixture delete: %v", err)
	}
	if _, err := tx.Exec(t.Context(), `delete from issue_role_holders where issue_key = $1`, issue); err != nil {
		t.Fatalf("clear the legacy fold: %v", err)
	}
	if err := tx.Commit(t.Context()); err != nil {
		t.Fatalf("commit clearing legacy fold: %v", err)
	}
}
