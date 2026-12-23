package api

import (
	"net/http"
	"testing"
	"time"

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
// its role (readIssueActorRole).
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

// The role-holder GETs, each publication's previous event fold and both v2 routes' no-op comparison
// read the complete by-session set. A publication answers that set (or its fold) even when the
// legacy copy has drifted, and repairs the copy for its remaining consumers. A complete-set
// republication with an intact copy writes nothing.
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
		requireStoredRoleHolders(t, legacy, []issueRoleHolder{{Role: "tester", Session: "ses-next"}})
		requireStoredRoleHolderTimes(t, legacy, map[string]time.Time{
			after.Holders[0].Role: after.Holders[0].RecordedAt,
		}, "after the changed publication")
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
				// Leave the authoritative set in the by-session table alone. The separate mixed-roll
				// test exercises how an older writer and its mirror can produce this drift.
				set := publishRoleHolderSessionSet(t, handler, issue, []issueRoleHolderSetEntry{
					{Role: "architect", Session: "ses-o"},
				})
				clearLegacyRoleHolderFold(t, database, issue)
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
				legacy := readStoredRoleHolders(t, database, issue)
				requireStoredRoleHolders(t, legacy, []issueRoleHolder{{Role: "architect", Session: "ses-o"}})
				requireStoredRoleHolderTimes(t, legacy, map[string]time.Time{
					set.Holders[0].Role: set.Holders[0].RecordedAt,
				}, "after repairing the drifted copy")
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
			legacy := readStoredRoleHolders(t, database, issue)
			requireStoredRoleHolders(t, legacy, []issueRoleHolder{{Role: "architect", Session: "ses-k"}})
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
			if read := readStoredRoleHolders(t, database, issue); !sameStoredRoleHolders(read, legacy) {
				t.Errorf("the no-op or refused change altered the legacy copy: %+v, want %+v", read, legacy)
			}
			if changes := roleHolderEvents(t, handler, issue); len(changes) != len(beforeEvents) {
				t.Errorf("the no-op or refused change appended an event: before=%+v after=%+v", beforeEvents, changes)
			}
		})
	})
}

// A mixed roll can leave a session in the by-session set with no row in the legacy fold: an older
// writer deletes the fold's winner, and the mirror removes only that session from the new table.
// Both v2 routes repair the copy when the remaining set is republished, and the repair, which
// changes no pair of the answered fold, leaves the set's revision. The legacy assertions read
// issue_role_holders by SQL, because the v1 GET answers the by-session fold.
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

			revision, _ := storedRevisionRow(t, database, issue)
			response := bearerRequest(t, handler, http.MethodPut, "/api/v2/issues/"+issue+tc.route,
				map[string]any{"holders": tc.body, "actor": daemonSessionOf("ACME")})
			if response.Code != http.StatusOK {
				t.Fatalf("%s of ses-o: status=%d body=%s", tc.name, response.Code, response.Body.String())
			}
			requireStoredRoleHolders(t, readStoredRoleHolders(t, database, issue),
				[]issueRoleHolder{{Role: "architect", Session: "ses-o"}})
			if repaired, _ := storedRevisionRow(t, database, issue); repaired != revision {
				t.Errorf("%s's repair of the copy moved the revision from %d to %d, want it kept", tc.name, revision, repaired)
			}
		})
	}
}

// Publications still write the fold into issue_role_holders so servers of the release before read
// no stale set while this release rolls. Each subtest reads issue_role_holders directly by SQL,
// never through the moved read helpers.
func TestTheRoleHolderPublicationsStillWriteTheLegacyFold(t *testing.T) {
	t.Parallel()

	t.Run("v1 PUT", func(t *testing.T) {
		t.Parallel()
		handler, database, _ := newTestServer(t, testServerOptions{})
		issue := roleHolderIssue(t, handler)
		published := publishRoleHolders(t, handler, issue, []issueRoleHolder{
			{Role: "tester", Session: "ses-tester"},
			{Role: "architect", Session: "ses-arch"},
		})
		legacy := readStoredRoleHolders(t, database, issue)
		requireStoredRoleHolders(t, legacy, []issueRoleHolder{
			{Role: "architect", Session: "ses-arch"},
			{Role: "tester", Session: "ses-tester"},
		})
		recordedAt := make(map[string]time.Time, len(published.Holders))
		for _, holder := range published.Holders {
			recordedAt[holder.Role] = holder.RecordedAt
		}
		requireStoredRoleHolderTimes(t, legacy, recordedAt, "after v1 PUT")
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
		want := map[string]time.Time{
			"architect": recordedAt["ses-arch"].RecordedAt,
			"tester":    recordedAt["ses-keyed"].RecordedAt,
		}
		legacy := readStoredRoleHolders(t, database, issue)
		requireStoredRoleHolders(t, legacy, []issueRoleHolder{
			{Role: "architect", Session: "ses-arch"},
			{Role: "tester", Session: "ses-keyed"},
		})
		requireStoredRoleHolderTimes(t, legacy, want, "after v2 session-set PUT")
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
