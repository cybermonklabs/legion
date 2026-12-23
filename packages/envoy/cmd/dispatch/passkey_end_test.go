package main

import (
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/testwait"
)

// passkeyMaintenanceSweepInterval is the maintenance loop's period
// (DISPATCH_TEST_MAINTENANCE_SWEEP_INTERVAL) in the processes of the sweep rows below, in place of
// the minute a deployment runs it at: what those rows are about is what a pass writes, not how long
// the loop sleeps between passes.
const passkeyMaintenanceSweepInterval = 2 * time.Second

// passkeyRecheckOnlySweepInterval puts the maintenance loop's first pass an hour past the start of
// the recheck rows' processes, so the request's recheck, and no sweep, is what confirms or ends the
// passkey sign-in they read.
const passkeyRecheckOnlySweepInterval = time.Hour

// maintenancePassRow is the duty_passes row that records the maintenance loop's passes at
// passkeyMaintenanceSweepInterval: its lease, suggestion-outcomes, and that period in nanoseconds.
var maintenancePassRow = "suggestion-outcomes/" + strconv.FormatInt(passkeyMaintenanceSweepInterval.Nanoseconds(), 10)

func sweepEvery(interval time.Duration) map[string]string {
	return map[string]string{"DISPATCH_TEST_MAINTENANCE_SWEEP_INTERVAL": interval.String()}
}

func TestAWorkspaceAddressGetsNoPasskeyLink(t *testing.T) {
	t.Parallel()
	for _, flag := range []string{"", "1"} {
		t.Run("links_available_"+flag, func(t *testing.T) {
			h := newPasskeyHarnessWith(t, map[string]string{"DISPATCH_TEST_PASSKEY_LINKS_AVAILABLE": flag})
			h.createProject(t, "INVITED", passkeyAdmin)
			const email = "listed@example.com"
			h.invite(t, "INVITED", email)
			answer := passkeyRequest(t, h.process, passkeyOrigin, http.MethodPost, passkeyLinkPath(email), "{}", h.admin, "", uuid.NewString())
			requirePasskeyStatus(t, answer, http.StatusConflict, "PASSKEY_LINK_WORKSPACE_EMAIL")
			if links := h.count(t, "passkey_links", email); links != 0 {
				t.Fatalf("the refusal wrote %d links, want none", links)
			}
		})
	}
}

func TestAPasskeySignInOfAnUnlistedEmailIsRefused(t *testing.T) {
	t.Parallel()
	for _, invitation := range passkeyInvitations() {
		t.Run(invitation.name, func(t *testing.T) {
			h := newPasskeyHarness(t)
			const email = "withdrawn@outside.example"
			invitation.invite(t, h, email)
			device, session := h.enroll(t, email, h.makeLink(t, email, passkeyOrigin), passkeyOrigin)
			// An unused link, which the end of the passkey sign-in deletes with the passkeys.
			h.makeLink(t, email, passkeyOrigin)
			invitation.withdraw(t, h, email)
			generation := h.generation(t, email)
			begin, ceremony := beginPasskey(t, h.process, passkeyOrigin, "login", "{}")
			requirePasskeyRefusal(t, finishPasskey(t, h.process, passkeyOrigin, "login", device.assert(t, begin.body), ceremony),
				http.StatusForbidden, "NOT_LISTED")
			h.requireEnded(t, email, generation)
			h.requireSessionEnded(t, session)
			begin, ceremony = beginPasskey(t, h.process, passkeyOrigin, "login", "{}")
			requirePasskeyRefusal(t, finishPasskey(t, h.process, passkeyOrigin, "login", device.assert(t, begin.body), ceremony),
				http.StatusUnauthorized, "PASSKEY_UNKNOWN")
		})
	}
}

func TestDelistingAPasskeyMemberRemovesProjectReadsFromTheirPersonalToken(t *testing.T) {
	t.Parallel()
	h := newPasskeyHarness(t)
	const project, email, title = "INVITED", "token-holder@outside.example", "A project issue hidden after delisting"
	h.createProject(t, project, passkeyAdmin)
	h.invite(t, project, email)
	created := h.write(t, http.MethodPost, "/api/v1/issues", map[string]string{"project": project, "title": title}, http.StatusCreated)
	var issue struct {
		Key string `json:"key"`
	}
	if err := json.Unmarshal(created.body, &issue); err != nil || issue.Key == "" {
		t.Fatalf("create issue answered %s: %v", created, err)
	}
	device, session := h.enroll(t, email, h.makeLink(t, email, passkeyOrigin), passkeyOrigin)
	h.requireMember(t, session, email, "restricted")
	token := h.mintToken(t, session, "while listed", []string{"person"}, []string{project})
	readIssue := func() httpAnswer {
		return passkeyRequest(t, h.process, passkeyOrigin, http.MethodGet, "/api/v2/issues/"+issue.Key, "", nil, token.Token, "")
	}
	listed := readIssue()
	requirePasskeyStatus(t, listed, http.StatusOK, "")
	if !strings.Contains(string(listed.body), title) {
		t.Fatal("the listed token's answer omitted the fixture issue")
	}
	h.uninvite(t, project, email)
	begin, ceremony := beginPasskey(t, h.process, passkeyOrigin, "login", "{}")
	requirePasskeyRefusal(t, finishPasskey(t, h.process, passkeyOrigin, "login", device.assert(t, begin.body), ceremony),
		http.StatusForbidden, "NOT_LISTED")
	h.requireSessionEnded(t, session)
	refused := readIssue()
	requirePasskeyStatus(t, refused, http.StatusNotFound, "ISSUE_NOT_FOUND")
	if strings.Contains(string(refused.body), title) {
		t.Fatal("the delisted token's answer exposed the fixture issue")
	}
	// The token still identifies the person. The missing issue is not a login failure.
	who := passkeyRequest(t, h.process, passkeyOrigin, http.MethodGet, "/api/v2/me", "", nil, token.Token, "")
	requirePasskeyStatus(t, who, http.StatusOK, "")
}

func TestRemovingThePersonFromTheListEndsTheirPasskeySessionWithinAnHour(t *testing.T) {
	t.Parallel()
	t.Run("an_invited_email_s_lapsed_confirmation_is_renewed", func(t *testing.T) {
		h := newPasskeyHarnessWith(t, sweepEvery(passkeyRecheckOnlySweepInterval))
		const email = "still-invited@outside.example"
		h.createProject(t, "INVITED", passkeyAdmin)
		h.invite(t, "INVITED", email)
		_, session := h.enroll(t, email, h.makeLink(t, email, passkeyOrigin), passkeyOrigin)
		generation := h.generation(t, email)
		h.ageConfirmation(t, email, 2*time.Hour)
		h.requireMember(t, session, email, "restricted")
		h.requireRenewed(t, email)
		if passkeys, got := h.count(t, "passkeys", email), h.generation(t, email); passkeys != 1 || got != generation {
			t.Fatalf("the renewal left %d passkeys and generation %d, want the passkey and generation %d", passkeys, got, generation)
		}
	})

	t.Run("a_lapsed_confirmation_ends_the_session_and_deletes_the_passkeys", func(t *testing.T) {
		h := newPasskeyHarnessWith(t, sweepEvery(passkeyRecheckOnlySweepInterval))
		const email = "no-longer-invited@outside.example"
		h.createProject(t, "INVITED", passkeyAdmin)
		h.invite(t, "INVITED", email)
		_, session := h.enroll(t, email, h.makeLink(t, email, passkeyOrigin), passkeyOrigin)
		h.makeLink(t, email, passkeyOrigin)
		h.uninvite(t, "INVITED", email)
		generation := h.generation(t, email)
		h.ageConfirmation(t, email, time.Hour)
		h.requireSessionEnded(t, session)
		h.requireEnded(t, email, generation)
	})

	// No request is sent after the enrollment, so no recheck runs: the sweep alone reads the
	// account.
	t.Run("with_no_session_the_sweep_deletes_the_passkeys", func(t *testing.T) {
		h := newPasskeyHarnessWith(t, sweepEvery(passkeyMaintenanceSweepInterval))
		const email = "swept@outside.example"
		h.createProject(t, "INVITED", passkeyAdmin)
		h.invite(t, "INVITED", email)
		_, session := h.enroll(t, email, h.makeLink(t, email, passkeyOrigin), passkeyOrigin)
		h.makeLink(t, email, passkeyOrigin)
		h.uninvite(t, "INVITED", email)
		generation := h.generation(t, email)
		h.ageConfirmation(t, email, 2*time.Hour)
		h.awaitPasskeysDeleted(t, email)
		h.requireEnded(t, email, generation)
		h.requireSessionEnded(t, session)
	})

	t.Run("an_unreadable_invitation_ends_nothing", func(t *testing.T) {
		h := newPasskeyHarnessWith(t, sweepEvery(passkeyMaintenanceSweepInterval))
		const email = "unread@outside.example"
		h.createProject(t, "INVITED", passkeyAdmin)
		h.invite(t, "INVITED", email)
		_, session := h.enroll(t, email, h.makeLink(t, email, passkeyOrigin), passkeyOrigin)
		link := h.makeLink(t, email, passkeyOrigin)
		generation := h.generation(t, email)
		h.exec(t, `alter table project_access rename to project_access_unreadable`)
		enroll := passkeyRequest(t, h.process, passkeyOrigin, http.MethodPost, "/auth/passkey/register/begin", enrollmentBody(t, link), nil, "", "")
		requirePasskeyRefusal(t, enroll, http.StatusServiceUnavailable, "MEMBERSHIP_UNREADABLE")
		h.ageConfirmation(t, email, 2*time.Hour)
		lapsed := h.confirmedAt(t, email)
		answer := passkeyRequest(t, h.process, passkeyOrigin, http.MethodGet, "/auth/whoami", "", session, "", "")
		requirePasskeyStatus(t, answer, http.StatusServiceUnavailable, "MEMBERSHIP_UNREADABLE")
		answer = passkeyRequest(t, h.process, passkeyOrigin, http.MethodGet, "/api/v2/me", "", session, "", "")
		requirePasskeyStatus(t, answer, http.StatusServiceUnavailable, "MEMBERSHIP_UNREADABLE")
		h.awaitMaintenancePasses(t, 3)
		passkeys, confirmed, got := h.count(t, "passkeys", email), h.confirmedAt(t, email), h.generation(t, email)
		if passkeys != 1 || confirmed != lapsed || got != generation {
			t.Fatalf("while the invitations could not be read the account went to %d passkeys, confirmation %q (was %q) and generation %d (was %d); want each unchanged",
				passkeys, confirmed, lapsed, got, generation)
		}
		h.exec(t, `alter table project_access_unreadable rename to project_access`)
		h.requireMember(t, session, email, "restricted")
		h.requireRenewed(t, email)
	})

	t.Run("a_second_sweep_pass_changes_no_row_and_no_generation", func(t *testing.T) {
		h := newPasskeyHarnessWith(t, sweepEvery(passkeyMaintenanceSweepInterval))
		const email = "swept-once@outside.example"
		h.createProject(t, "INVITED", passkeyAdmin)
		h.invite(t, "INVITED", email)
		h.enroll(t, email, h.makeLink(t, email, passkeyOrigin), passkeyOrigin)
		h.makeLink(t, email, passkeyOrigin)
		h.uninvite(t, "INVITED", email)
		generation := h.generation(t, email)
		h.ageConfirmation(t, email, 2*time.Hour)
		h.awaitPasskeysDeleted(t, email)
		h.requireEnded(t, email, generation)
		// The end is visible before the pass that wrote it is recorded, so the first advance
		// can be that pass's own record: three advances hold at least two whole passes after it.
		ended := h.endedAccount(t, email)
		h.awaitMaintenancePasses(t, 3)
		if after := h.endedAccount(t, email); after != ended {
			t.Fatalf("later sweep passes changed the ended account:\nbefore %+v\nafter  %+v", ended, after)
		}
	})
}

func TestNoPasskeySignInForAWorkspaceEmail(t *testing.T) {
	const joinedEmail = "person@joined.example"
	t.Parallel()
	invited := func(t *testing.T, h *passkeyHarness) {
		t.Helper()
		h.createProject(t, "INVITED", passkeyAdmin)
		h.invite(t, "INVITED", joinedEmail)
	}

	t.Run("a_link_made_before_the_address_joined_the_Workspace_enrolls_nothing", func(t *testing.T) {
		h := newPasskeyHarness(t)
		invited(t, h)
		link := h.makeLink(t, joinedEmail, passkeyOrigin)
		begin, ceremony := beginPasskey(t, h.process, passkeyOrigin, "register", enrollmentBody(t, link))
		h.restart(t, "joined.example", nil)
		device := newVirtualAuthenticator(t, passkeyHost(passkeyOrigin), passkeyOrigin)
		requirePasskeyRefusal(t, finishPasskey(t, h.process, passkeyOrigin, "register", device.register(t, begin.body), ceremony),
			http.StatusForbidden, "WORKSPACE_ADDRESS")
		requirePasskeyRefusal(t, passkeyRequest(t, h.process, passkeyOrigin, http.MethodPost, "/auth/passkey/register/begin",
			enrollmentBody(t, link), nil, "", ""), http.StatusForbidden, "WORKSPACE_ADDRESS")
		h.requireNothingEnrolled(t, joinedEmail, link)
	})

	t.Run("sign-in_is_refused", func(t *testing.T) {
		h := newPasskeyHarness(t)
		invited(t, h)
		device, session := h.enroll(t, joinedEmail, h.makeLink(t, joinedEmail, passkeyOrigin), passkeyOrigin)
		h.restart(t, "joined.example", nil)
		generation := h.generation(t, joinedEmail)
		begin, ceremony := beginPasskey(t, h.process, passkeyOrigin, "login", "{}")
		requirePasskeyRefusal(t, finishPasskey(t, h.process, passkeyOrigin, "login", device.assert(t, begin.body), ceremony),
			http.StatusForbidden, "WORKSPACE_ADDRESS")
		h.requireEnded(t, joinedEmail, generation)
		h.requireSessionEnded(t, session)
	})

	t.Run("the_recheck_ends_the_session", func(t *testing.T) {
		h := newPasskeyHarness(t)
		invited(t, h)
		_, session := h.enroll(t, joinedEmail, h.makeLink(t, joinedEmail, passkeyOrigin), passkeyOrigin)
		h.restart(t, "joined.example", sweepEvery(passkeyRecheckOnlySweepInterval))
		generation := h.generation(t, joinedEmail)
		h.ageConfirmation(t, joinedEmail, 2*time.Hour)
		h.requireSessionEnded(t, session)
		h.requireEnded(t, joinedEmail, generation)
	})

	// The sweep ends the passkey sign-in of the address once. The person then signs in with
	// Google, whose first sign-in of a row that recorded no Google account ends that row's sessions
	// once, so the generation is read after it. Later passes find no passkey to end and leave the
	// Google session and its generation as they are.
	t.Run("a_google_session_of_the_address_survives_later_sweeps", func(t *testing.T) {
		h := newPasskeyHarness(t)
		invited(t, h)
		h.enroll(t, joinedEmail, h.makeLink(t, joinedEmail, passkeyOrigin), passkeyOrigin)
		h.restart(t, "joined.example", sweepEvery(passkeyMaintenanceSweepInterval))
		h.ageConfirmation(t, joinedEmail, 2*time.Hour)
		h.awaitPasskeysDeleted(t, joinedEmail)
		google := signInWithGoogle(t, h.process, h.issuer, joinedEmail, "joined.example")
		generation := h.generation(t, joinedEmail)
		h.awaitMaintenancePasses(t, 3)
		if person := readPasskeyWhoami(t, h.process, passkeyOrigin, google); person.Login != joinedEmail {
			t.Fatalf("the Google session after later sweeps is %+v, want %s", person, joinedEmail)
		}
		if got := h.generation(t, joinedEmail); got != generation {
			t.Fatalf("later sweeps moved the generation from %d to %d, want it kept", generation, got)
		}
	})
}

func TestAnAdminDeletesAnEmailsPasskeys(t *testing.T) {
	t.Parallel()
	invited := func(t *testing.T, h *passkeyHarness, email string) {
		t.Helper()
		h.createProject(t, "INVITED", passkeyAdmin)
		h.invite(t, "INVITED", email)
	}

	t.Run("only_an_admin_deletes", func(t *testing.T) {
		h := newPasskeyHarness(t)
		const email = "kept@outside.example"
		invited(t, h, email)
		_, session := h.enroll(t, email, h.makeLink(t, email, passkeyOrigin), passkeyOrigin)
		generation := h.generation(t, email)
		for _, caller := range h.refusedAdminCallers(t) {
			t.Run(caller.name, func(t *testing.T) {
				answer := caller.send(t, http.MethodDelete, passkeysPath(email))
				requirePasskeyStatus(t, answer, caller.status, caller.code)
				if passkeys, got := h.count(t, "passkeys", email), h.generation(t, email); passkeys != 1 || got != generation {
					t.Fatalf("the refused deletion left %d passkeys and generation %d, want 1 and %d", passkeys, got, generation)
				}
			})
		}
		h.requireMember(t, session, email, "restricted")
		h.write(t, http.MethodDelete, passkeysPath(email), nil, http.StatusNoContent)
		if passkeys := h.count(t, "passkeys", email); passkeys != 0 {
			t.Fatalf("the admin's deletion left %d passkeys", passkeys)
		}
	})

	t.Run("a_deleted_passkey_signs_in_nobody", func(t *testing.T) {
		h := newPasskeyHarness(t)
		const email = "deleted@outside.example"
		invited(t, h, email)
		device, _ := h.enroll(t, email, h.makeLink(t, email, passkeyOrigin), passkeyOrigin)
		h.write(t, http.MethodDelete, passkeysPath(email), nil, http.StatusNoContent)
		begin, ceremony := beginPasskey(t, h.process, passkeyOrigin, "login", "{}")
		requirePasskeyRefusal(t, finishPasskey(t, h.process, passkeyOrigin, "login", device.assert(t, begin.body), ceremony),
			http.StatusUnauthorized, "PASSKEY_UNKNOWN")
	})

	t.Run("a_credential_no_row_holds", func(t *testing.T) {
		h := newPasskeyHarness(t)
		device := newVirtualAuthenticator(t, passkeyHost(passkeyOrigin), passkeyOrigin)
		device.handle = make([]byte, 16)
		if _, err := rand.Read(device.handle); err != nil {
			t.Fatal(err)
		}
		begin, ceremony := beginPasskey(t, h.process, passkeyOrigin, "login", "{}")
		requirePasskeyRefusal(t, finishPasskey(t, h.process, passkeyOrigin, "login", device.assert(t, begin.body), ceremony),
			http.StatusUnauthorized, "PASSKEY_UNKNOWN")
	})

	t.Run("the_sessions_it_signed_in_end_at_once", func(t *testing.T) {
		h := newPasskeyHarness(t)
		const email = "ended@outside.example"
		invited(t, h, email)
		device, enrolled := h.enroll(t, email, h.makeLink(t, email, passkeyOrigin), passkeyOrigin)
		signedIn := h.login(t, device, passkeyOrigin)
		h.requireMember(t, enrolled, email, "restricted")
		h.requireMember(t, signedIn, email, "restricted")
		generation := h.generation(t, email)
		h.write(t, http.MethodDelete, passkeysPath(email), nil, http.StatusNoContent)
		h.requireSessionEnded(t, enrolled)
		h.requireSessionEnded(t, signedIn)
		if got, confirmed := h.generation(t, email), h.confirmedAt(t, email); got != generation+1 || confirmed != "" {
			t.Fatalf("the deletion left generation %d and confirmation %q, want %d and none", got, confirmed, generation+1)
		}
	})

	t.Run("a_new_link_enrolls_the_person_again", func(t *testing.T) {
		h := newPasskeyHarness(t)
		const email = "lost@outside.example"
		invited(t, h, email)
		lost, _ := h.enroll(t, email, h.makeLink(t, email, passkeyOrigin), passkeyOrigin)
		h.write(t, http.MethodDelete, passkeysPath(email), nil, http.StatusNoContent)
		link := h.makeLink(t, email, passkeyOrigin)
		begin, _ := beginPasskey(t, h.process, passkeyOrigin, "register", enrollmentBody(t, link))
		if options := readCeremonyOptions(t, begin.body); len(options.PublicKey.ExcludeCredentials) != 0 {
			t.Fatalf("the enrollment after the deletion excludes %v, want no passkey left to exclude", options.PublicKey.ExcludeCredentials)
		}
		found, session := h.enroll(t, email, link, passkeyOrigin)
		h.requireMember(t, session, email, "restricted")
		h.requireMember(t, h.login(t, found, passkeyOrigin), email, "restricted")
		begin, ceremony := beginPasskey(t, h.process, passkeyOrigin, "login", "{}")
		requirePasskeyRefusal(t, finishPasskey(t, h.process, passkeyOrigin, "login", lost.assert(t, begin.body), ceremony),
			http.StatusUnauthorized, "PASSKEY_UNKNOWN")
		if passkeys := h.count(t, "passkeys", email); passkeys != 1 {
			t.Fatalf("%s holds %d passkeys, want the new one alone", email, passkeys)
		}
	})

	t.Run("deleting_the_passkey_set_removes_every_key_of_the_person", func(t *testing.T) {
		h := newPasskeyHarness(t)
		const counted, uncounted = "counted@outside.example", "uncounted@outside.example"
		invited(t, h, counted)
		h.invite(t, "INVITED", uncounted)
		h.enroll(t, counted, h.makeLink(t, counted, passkeyOrigin), passkeyOrigin)
		h.enroll(t, counted, h.makeLink(t, counted, passkeyOrigin), passkeyOrigin)
		if keys := h.count(t, "passkeys", counted); keys != 2 {
			t.Fatalf("before deletion: stored %d keys, want 2", keys)
		}
		h.write(t, http.MethodDelete, passkeysPath(counted), nil, http.StatusNoContent)
		if keys := h.count(t, "passkeys", counted); keys != 0 {
			t.Fatalf("after deletion: stored %d keys, want 0", keys)
		}
	})

	t.Run("member_kind_writes_keep_the_passkeys", func(t *testing.T) {
		h := newPasskeyHarness(t)
		const email = "kind-with-passkey@outside.example"
		invited(t, h, email)
		h.enroll(t, email, h.makeLink(t, email, passkeyOrigin), passkeyOrigin)
		for _, row := range []struct {
			name, kind string
			noWrite    bool
		}{
			{name: "restricted_kind_is_held", kind: "restricted", noWrite: true},
			{name: "changes_the_kind", kind: "full"},
			{name: "repeats_without_writing", kind: "full", noWrite: true},
		} {
			t.Run(row.name, func(t *testing.T) {
				version := func() string {
					t.Helper()
					var xmin string
					if err := h.database.Pool.QueryRow(t.Context(), `select xmin::text from people where email = $1`, email).Scan(&xmin); err != nil {
						t.Fatal(err)
					}
					return xmin
				}
				before := version()
				if row.kind == "restricted" {
					answer := passkeyRequest(t, h.process, passkeyOrigin, http.MethodPut, "/api/v2/members/"+url.PathEscape(email),
						encodedBody(t, map[string]string{"member_kind": row.kind}), h.admin, "", uuid.NewString())
					requirePasskeyStatus(t, answer, http.StatusConflict, "RESTRICTED_MEMBER_UNAVAILABLE")
					if version() != before {
						t.Fatal("the refused write changed the member row")
					}
					if keys := h.count(t, "passkeys", email); keys != 1 {
						t.Fatalf("refused kind change left %d keys, want 1", keys)
					}
					return
				}
				answer := h.write(t, http.MethodPut, "/api/v2/members/"+url.PathEscape(email),
					map[string]string{"member_kind": row.kind}, http.StatusOK)
				var member struct {
					Email      string `json:"email"`
					MemberKind string `json:"member_kind"`
				}
				if err := json.Unmarshal(answer.body, &member); err != nil {
					t.Fatal(err)
				}
				if member.Email != email || member.MemberKind != row.kind {
					t.Errorf("the member-kind write answered %s, want %s and kind %s", answer.body, email, row.kind)
				}
				if keys := h.count(t, "passkeys", email); keys != 1 {
					t.Fatalf("kind change left %d keys, want 1", keys)
				}
				if row.noWrite && version() != before {
					t.Error("a repeated member-kind write changed the member row")
				}
			})
		}
	})

	// A deletion advances the generation only where it deleted a passkey or cleared a
	// confirmation: of an email that holds neither it ends no session.
	t.Run("a_deletion_that_finds_nothing_ends_no_session", func(t *testing.T) {
		h := newPasskeyHarness(t)
		const google, again = "google-only@example.com", "deleted-twice@outside.example"
		invited(t, h, google)
		h.invite(t, "INVITED", again)
		session := signInWithGoogle(t, h.process, h.issuer, google, "example.com")
		generation := h.generation(t, google)
		h.write(t, http.MethodDelete, passkeysPath(google), nil, http.StatusNoContent)
		if got := h.generation(t, google); got != generation {
			t.Fatalf("deleting the passkeys of an email that holds none moved its generation from %d to %d", generation, got)
		}
		h.requireMember(t, session, google, "full")

		h.enroll(t, again, h.makeLink(t, again, passkeyOrigin), passkeyOrigin)
		h.write(t, http.MethodDelete, passkeysPath(again), nil, http.StatusNoContent)
		deleted := h.generation(t, again)
		h.write(t, http.MethodDelete, passkeysPath(again), nil, http.StatusNoContent)
		if got := h.generation(t, again); got != deleted {
			t.Fatalf("a second deletion moved the generation from %d to %d, want it kept", deleted, got)
		}
	})
}

// passkeysPath is the admin's route that deletes email's passkeys.
func passkeysPath(email string) string {
	return "/api/v2/members/" + url.PathEscape(email) + "/passkey-set"
}

// requireEnded requires email's passkey sign-in to have ended once: no passkey, no confirmation,
// no unused link, and the session generation one past generation, so every session it signed in
// ended.
func (h *passkeyHarness) requireEnded(t *testing.T, email string, generation int64) {
	t.Helper()
	passkeys, confirmed, links, got := h.count(t, "passkeys", email), h.confirmedAt(t, email), h.unusedLinks(t, email), h.generation(t, email)
	if passkeys != 0 || confirmed != "" || links != 0 || got != generation+1 {
		t.Fatalf("after the end %s holds %d passkeys, confirmation %q, %d unused links and generation %d; want none, none, none and %d",
			email, passkeys, confirmed, links, got, generation+1)
	}
}

// requireRenewed requires email's passkey confirmation to have been written within the minute.
func (h *passkeyHarness) requireRenewed(t *testing.T, email string) {
	t.Helper()
	var renewed bool
	if err := h.database.Pool.QueryRow(testwait.Context(t), `select coalesce(confirmed_at > now() - interval '1 minute', false)
		from passkey_accounts where email = $1`, email).Scan(&renewed); err != nil || !renewed {
		t.Fatalf("%s's passkey confirmation was renewed=%t (%v), want it renewed by the recheck", email, renewed, err)
	}
}

// awaitPasskeysDeleted waits, sending no request to the process, until email holds no passkey.
func (h *passkeyHarness) awaitPasskeysDeleted(t *testing.T, email string) {
	t.Helper()
	testwait.Until(t, "the maintenance sweep to delete "+email+"'s passkeys", func() (int64, bool) {
		passkeys := h.count(t, "passkeys", email)
		return passkeys, passkeys == 0
	})
}

// endedAccount is what the rows a passkey sign-in's end leaves of email hold: the session
// generation, the passkey account and the email's links, each as the database writes it.
type endedAccount struct {
	Generation int64
	Account    string
	Links      string
}

func (h *passkeyHarness) endedAccount(t *testing.T, email string) endedAccount {
	t.Helper()
	ended := endedAccount{Generation: h.generation(t, email)}
	if err := h.database.Pool.QueryRow(testwait.Context(t), `select
		coalesce((select account::text from passkey_accounts account where email = $1), ''),
		coalesce((select string_agg(link::text, ';' order by link.token_sha256) from passkey_links link where email = $1), '')`,
		email).Scan(&ended.Account, &ended.Links); err != nil {
		t.Fatalf("read %s's ended account: %v", email, err)
	}
	return ended
}

// maintenanceBoundary is the start of the period the maintenance loop's last recorded pass at
// passkeyMaintenanceSweepInterval served (duty_passes), the zero time before its first pass.
func (h *passkeyHarness) maintenanceBoundary(t *testing.T) time.Time {
	t.Helper()
	var boundary time.Time
	err := h.database.Pool.QueryRow(testwait.Context(t), `select boundary from duty_passes where lease = $1 and period_ns = $2`,
		maintenancePassRow, passkeyMaintenanceSweepInterval.Nanoseconds()).Scan(&boundary)
	if errors.Is(err, pgx.ErrNoRows) {
		return time.Time{}
	}
	if err != nil {
		t.Fatalf("read the maintenance loop's recorded pass: %v", err)
	}
	return boundary
}

// awaitMaintenancePasses waits until the maintenance loop's recorded boundary has advanced advances
// times from the one it reads first. Each completed pass records the period it served, one pass a
// period, and a boundary stands a period before the next pass replaces it, far longer than the
// wait's pace between reads, so each advance is read.
func (h *passkeyHarness) awaitMaintenancePasses(t *testing.T, advances int) {
	t.Helper()
	last, seen := h.maintenanceBoundary(t), 0
	testwait.Until(t, fmt.Sprintf("%d recorded maintenance passes", advances), func() (string, bool) {
		if boundary := h.maintenanceBoundary(t); boundary.After(last) {
			last, seen = boundary, seen+1
		}
		return fmt.Sprintf("%d of %d advances, the last to %s", seen, advances, last), seen >= advances
	})
}
