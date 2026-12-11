package main

import (
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"strconv"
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

// joinedEmail is an address outside the Workspace that the rows of
// TestNoPasskeySignInForAWorkspaceEmail add to it, by restarting Dispatch with its domain among
// DISPATCH_SIGNIN_WORKSPACE_DOMAINS.
const joinedEmail = "person@joined.example"

// joinedWorkspaceDomains are the Workspace's other domains once joinedEmail's has joined them.
const joinedWorkspaceDomains = "workspace.example,joined.example"

func sweepEvery(interval time.Duration) map[string]string {
	return map[string]string{"DISPATCH_TEST_MAINTENANCE_SWEEP_INTERVAL": interval.String()}
}

func TestNoPasskeyLinkForAWorkspaceEmail(t *testing.T) {
	t.Parallel()
	h := newPasskeyHarness(t, "workspace.example")
	h.createProject(t, "INVITED", passkeyAdmin)
	// Each address is invited, so the Workspace is the one reason left to refuse it: the first
	// three by the admin's registration, which sets a Workspace person's kind, the last by a
	// project's access list.
	for _, row := range []struct {
		name, email string
		listed      bool
	}{
		{name: "the_sign-in_domain", email: "person@example.com"},
		{name: "another_Workspace_domain", email: "person@workspace.example"},
		{name: "a_subdomain", email: "person@eng.example.com"},
		{name: "an_invited_Workspace_address", email: "listed@workspace.example", listed: true},
	} {
		t.Run(row.name, func(t *testing.T) {
			if row.listed {
				h.invite(t, "INVITED", row.email)
			} else {
				h.registerMember(t, row.email, "full")
			}
			answer := passkeyRequest(t, h.process, passkeyOrigin, http.MethodPost, passkeyLinkPath(row.email), "{}", h.admin, "", uuid.NewString())
			requirePasskeyStatus(t, answer, http.StatusConflict, "PASSKEY_LINK_WORKSPACE_EMAIL")
			if links := h.count(t, "passkey_links", row.email); links != 0 {
				t.Fatalf("the refusal wrote %d links, want none", links)
			}
		})
	}
}

func TestAPasskeyIsRefusedAtSignInOnceTheEmailIsNoLongerInvited(t *testing.T) {
	t.Parallel()
	for _, invitation := range passkeyInvitations() {
		t.Run(invitation.name, func(t *testing.T) {
			h := newPasskeyHarness(t, "workspace.example")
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

func TestAPasskeyEndsAtTheRecheckOnceTheEmailIsNoLongerInvited(t *testing.T) {
	t.Parallel()
	t.Run("an_invited_email_s_lapsed_confirmation_is_renewed", func(t *testing.T) {
		h := newPasskeyHarnessWith(t, "workspace.example", sweepEvery(passkeyRecheckOnlySweepInterval))
		const email = "still-invited@outside.example"
		h.createProject(t, "INVITED", passkeyAdmin)
		h.invite(t, "INVITED", email)
		_, session := h.enroll(t, email, h.makeLink(t, email, passkeyOrigin), passkeyOrigin)
		generation := h.generation(t, email)
		h.ageConfirmation(t, email, 2*time.Hour)
		h.requireMember(t, session, email, "limited")
		h.requireRenewed(t, email)
		if passkeys, got := h.count(t, "passkeys", email), h.generation(t, email); passkeys != 1 || got != generation {
			t.Fatalf("the renewal left %d passkeys and generation %d, want the passkey and generation %d", passkeys, got, generation)
		}
	})

	t.Run("a_lapsed_confirmation_ends_the_session_and_deletes_the_passkeys", func(t *testing.T) {
		h := newPasskeyHarnessWith(t, "workspace.example", sweepEvery(passkeyRecheckOnlySweepInterval))
		const email = "no-longer-invited@outside.example"
		h.createProject(t, "INVITED", passkeyAdmin)
		h.invite(t, "INVITED", email)
		_, session := h.enroll(t, email, h.makeLink(t, email, passkeyOrigin), passkeyOrigin)
		h.makeLink(t, email, passkeyOrigin)
		h.uninvite(t, "INVITED", email)
		generation := h.generation(t, email)
		h.ageConfirmation(t, email, 2*time.Hour)
		h.requireSessionEnded(t, session)
		h.requireEnded(t, email, generation)
	})

	// No request is sent after the enrollment, so no recheck runs: the sweep alone reads the
	// account.
	t.Run("with_no_session_the_sweep_deletes_the_passkeys", func(t *testing.T) {
		h := newPasskeyHarnessWith(t, "workspace.example", sweepEvery(passkeyMaintenanceSweepInterval))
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
		h := newPasskeyHarnessWith(t, "workspace.example", sweepEvery(passkeyMaintenanceSweepInterval))
		const email = "unread@outside.example"
		h.createProject(t, "INVITED", passkeyAdmin)
		h.invite(t, "INVITED", email)
		_, session := h.enroll(t, email, h.makeLink(t, email, passkeyOrigin), passkeyOrigin)
		generation := h.generation(t, email)
		// access.Invited answers in one statement whether a list, a group on a list or a
		// registration invites an email, and that statement reads access_group_members. Under
		// another name every read of it fails, in the request's recheck and in the sweep alike,
		// while the email stays on the list: a read that failed must neither end the sign-in nor
		// renew its confirmation.
		h.exec(t, `alter table access_group_members rename to access_group_members_unreadable`)
		h.ageConfirmation(t, email, 2*time.Hour)
		lapsed := h.confirmedAt(t, email)
		answer := passkeyRequest(t, h.process, passkeyOrigin, http.MethodGet, "/auth/whoami", "", session, "", "")
		if answer.status < http.StatusInternalServerError || answer.code() == "EVENT_HEAD_UNAVAILABLE" || answer.code() == "EVENT_HEAD_READ_FAILED" {
			t.Fatalf("whoami while the invitations cannot be read answered %s, want the identity's failure: no person served and none ended", answer)
		}
		h.awaitMaintenancePasses(t, 3)
		passkeys, confirmed, got := h.count(t, "passkeys", email), h.confirmedAt(t, email), h.generation(t, email)
		if passkeys != 1 || confirmed != lapsed || got != generation {
			t.Fatalf("while the invitations could not be read the account went to %d passkeys, confirmation %q (was %q) and generation %d (was %d); want each unchanged",
				passkeys, confirmed, lapsed, got, generation)
		}
		h.exec(t, `alter table access_group_members_unreadable rename to access_group_members`)
		h.requireMember(t, session, email, "limited")
		h.requireRenewed(t, email)
	})

	t.Run("a_second_sweep_pass_changes_no_row_and_no_generation", func(t *testing.T) {
		h := newPasskeyHarnessWith(t, "workspace.example", sweepEvery(passkeyMaintenanceSweepInterval))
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
	t.Parallel()
	invited := func(t *testing.T, h *passkeyHarness) {
		t.Helper()
		h.createProject(t, "INVITED", passkeyAdmin)
		h.invite(t, "INVITED", joinedEmail)
	}

	t.Run("a_link_made_before_the_address_joined_the_Workspace_enrolls_nothing", func(t *testing.T) {
		h := newPasskeyHarness(t, "workspace.example")
		invited(t, h)
		link := h.makeLink(t, joinedEmail, passkeyOrigin)
		begin, ceremony := beginPasskey(t, h.process, passkeyOrigin, "register", enrollmentBody(t, link))
		h.restart(t, joinedWorkspaceDomains, nil)
		device := newVirtualAuthenticator(t, passkeyHost(passkeyOrigin), passkeyOrigin)
		requirePasskeyRefusal(t, finishPasskey(t, h.process, passkeyOrigin, "register", device.register(t, begin.body), ceremony),
			http.StatusForbidden, "WORKSPACE_ADDRESS")
		requirePasskeyRefusal(t, passkeyRequest(t, h.process, passkeyOrigin, http.MethodPost, "/auth/passkey/register/begin",
			enrollmentBody(t, link), nil, "", ""), http.StatusForbidden, "WORKSPACE_ADDRESS")
		h.requireNothingEnrolled(t, joinedEmail, link)
	})

	t.Run("sign-in_is_refused", func(t *testing.T) {
		h := newPasskeyHarness(t, "workspace.example")
		invited(t, h)
		device, session := h.enroll(t, joinedEmail, h.makeLink(t, joinedEmail, passkeyOrigin), passkeyOrigin)
		h.restart(t, joinedWorkspaceDomains, nil)
		generation := h.generation(t, joinedEmail)
		begin, ceremony := beginPasskey(t, h.process, passkeyOrigin, "login", "{}")
		requirePasskeyRefusal(t, finishPasskey(t, h.process, passkeyOrigin, "login", device.assert(t, begin.body), ceremony),
			http.StatusForbidden, "WORKSPACE_ADDRESS")
		h.requireEnded(t, joinedEmail, generation)
		h.requireSessionEnded(t, session)
	})

	t.Run("the_recheck_ends_the_session", func(t *testing.T) {
		h := newPasskeyHarness(t, "workspace.example")
		invited(t, h)
		_, session := h.enroll(t, joinedEmail, h.makeLink(t, joinedEmail, passkeyOrigin), passkeyOrigin)
		h.restart(t, joinedWorkspaceDomains, sweepEvery(passkeyRecheckOnlySweepInterval))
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
		h := newPasskeyHarness(t, "workspace.example")
		invited(t, h)
		h.enroll(t, joinedEmail, h.makeLink(t, joinedEmail, passkeyOrigin), passkeyOrigin)
		h.restart(t, joinedWorkspaceDomains, sweepEvery(passkeyMaintenanceSweepInterval))
		h.ageConfirmation(t, joinedEmail, 2*time.Hour)
		h.awaitPasskeysDeleted(t, joinedEmail)
		google := signInWithGoogle(t, h.process, h.issuer, joinedEmail, "example.com")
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
		h := newPasskeyHarness(t, "workspace.example")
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
		h.requireMember(t, session, email, "limited")
		h.write(t, http.MethodDelete, passkeysPath(email), nil, http.StatusNoContent)
		if passkeys := h.count(t, "passkeys", email); passkeys != 0 {
			t.Fatalf("the admin's deletion left %d passkeys", passkeys)
		}
	})

	t.Run("a_deleted_passkey_signs_in_nobody", func(t *testing.T) {
		h := newPasskeyHarness(t, "workspace.example")
		const email = "deleted@outside.example"
		invited(t, h, email)
		device, _ := h.enroll(t, email, h.makeLink(t, email, passkeyOrigin), passkeyOrigin)
		h.write(t, http.MethodDelete, passkeysPath(email), nil, http.StatusNoContent)
		begin, ceremony := beginPasskey(t, h.process, passkeyOrigin, "login", "{}")
		requirePasskeyRefusal(t, finishPasskey(t, h.process, passkeyOrigin, "login", device.assert(t, begin.body), ceremony),
			http.StatusUnauthorized, "PASSKEY_UNKNOWN")
	})

	t.Run("a_credential_no_row_holds", func(t *testing.T) {
		h := newPasskeyHarness(t, "workspace.example")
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
		h := newPasskeyHarness(t, "workspace.example")
		const email = "ended@outside.example"
		invited(t, h, email)
		device, enrolled := h.enroll(t, email, h.makeLink(t, email, passkeyOrigin), passkeyOrigin)
		signedIn := h.login(t, device, passkeyOrigin)
		h.requireMember(t, enrolled, email, "limited")
		h.requireMember(t, signedIn, email, "limited")
		generation := h.generation(t, email)
		h.write(t, http.MethodDelete, passkeysPath(email), nil, http.StatusNoContent)
		h.requireSessionEnded(t, enrolled)
		h.requireSessionEnded(t, signedIn)
		if got, confirmed := h.generation(t, email), h.confirmedAt(t, email); got != generation+1 || confirmed != "" {
			t.Fatalf("the deletion left generation %d and confirmation %q, want %d and none", got, confirmed, generation+1)
		}
	})

	t.Run("a_new_link_enrolls_the_person_again", func(t *testing.T) {
		h := newPasskeyHarness(t, "workspace.example")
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
		h.requireMember(t, session, email, "limited")
		h.requireMember(t, h.login(t, found, passkeyOrigin), email, "limited")
		begin, ceremony := beginPasskey(t, h.process, passkeyOrigin, "login", "{}")
		requirePasskeyRefusal(t, finishPasskey(t, h.process, passkeyOrigin, "login", lost.assert(t, begin.body), ceremony),
			http.StatusUnauthorized, "PASSKEY_UNKNOWN")
		if passkeys := h.count(t, "passkeys", email); passkeys != 1 {
			t.Fatalf("%s holds %d passkeys, want the new one alone", email, passkeys)
		}
	})

	t.Run("the_member_and_access_reads_count_the_passkeys", func(t *testing.T) {
		h := newPasskeyHarness(t, "workspace.example")
		const counted, uncounted = "counted@outside.example", "uncounted@outside.example"
		invited(t, h, counted)
		h.invite(t, "INVITED", uncounted)
		h.enroll(t, counted, h.makeLink(t, counted, passkeyOrigin), passkeyOrigin)
		h.enroll(t, counted, h.makeLink(t, counted, passkeyOrigin), passkeyOrigin)
		h.requireCounts(t, map[string]int{counted: 2, passkeyAdmin: 0}, map[string]int{counted: 2, uncounted: 0})
		h.write(t, http.MethodDelete, passkeysPath(counted), nil, http.StatusNoContent)
		h.requireCounts(t, map[string]int{counted: 0, passkeyAdmin: 0}, map[string]int{counted: 0, uncounted: 0})
	})

	t.Run("member_kind_writes_keep_the_passkey_count", func(t *testing.T) {
		h := newPasskeyHarness(t, "workspace.example")
		const email = "kind-with-passkey@outside.example"
		invited(t, h, email)
		h.enroll(t, email, h.makeLink(t, email, passkeyOrigin), passkeyOrigin)
		for _, row := range []struct {
			name, kind string
			noWrite    bool
		}{
			{name: "registers_the_current_kind", kind: "limited"},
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
				answer := h.write(t, http.MethodPut, "/api/v2/members/"+url.PathEscape(email),
					map[string]string{"member_kind": row.kind}, http.StatusOK)
				var member struct {
					Email      string `json:"email"`
					MemberKind string `json:"member_kind"`
					Passkeys   *int   `json:"passkeys"`
				}
				if err := json.Unmarshal(answer.body, &member); err != nil {
					t.Fatal(err)
				}
				if member.Email != email || member.MemberKind != row.kind || member.Passkeys == nil || *member.Passkeys != 1 {
					t.Errorf("the member-kind write answered %s, want %s, kind %s and 1 passkey", answer.body, email, row.kind)
				}
				h.requireCounts(t, map[string]int{email: 1}, map[string]int{email: 1})
				if row.noWrite && version() != before {
					t.Error("a repeated member-kind write changed the member row")
				}
			})
		}
	})

	// A deletion advances the generation only where it deleted a passkey or cleared a
	// confirmation: of an email that holds neither it ends no session.
	t.Run("a_deletion_that_finds_nothing_ends_no_session", func(t *testing.T) {
		h := newPasskeyHarness(t, "workspace.example")
		const google, again = "google-only@outside.example", "deleted-twice@outside.example"
		invited(t, h, google)
		h.invite(t, "INVITED", again)
		session := signInWithGoogle(t, h.process, h.issuer, google, "")
		generation := h.generation(t, google)
		h.write(t, http.MethodDelete, passkeysPath(google), nil, http.StatusNoContent)
		if got := h.generation(t, google); got != generation {
			t.Fatalf("deleting the passkeys of an email that holds none moved its generation from %d to %d", generation, got)
		}
		h.requireMember(t, session, google, "limited")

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

// requireCounts requires the admin's member list to count each passkey of members, and the access
// read of the project INVITED each of listed, 0 included.
func (h *passkeyHarness) requireCounts(t *testing.T, members, listed map[string]int) {
	t.Helper()
	answer := passkeyRequest(t, h.process, passkeyOrigin, http.MethodGet, "/api/v2/members", "", h.admin, "", "")
	requirePasskeyStatus(t, answer, http.StatusOK, "")
	var page struct {
		Items []struct {
			Email    string `json:"email"`
			Passkeys *int   `json:"passkeys"`
		} `json:"items"`
	}
	if err := json.Unmarshal(answer.body, &page); err != nil {
		t.Fatal(err)
	}
	counted := map[string]int{}
	for _, member := range page.Items {
		if member.Passkeys != nil {
			counted[member.Email] = *member.Passkeys
		}
	}
	for email, want := range members {
		if got, held := counted[email]; !held || got != want {
			t.Errorf("the member list counts %d passkeys for %s (counted: %t), want %d: %s", got, email, held, want, answer.body)
		}
	}
	access := passkeyRequest(t, h.process, passkeyOrigin, http.MethodGet, "/api/v2/projects/INVITED/access", "", h.admin, "", "")
	requirePasskeyStatus(t, access, http.StatusOK, "")
	var read struct {
		Passkeys map[string]int `json:"passkeys"`
	}
	if err := json.Unmarshal(access.body, &read); err != nil {
		t.Fatal(err)
	}
	for email, want := range listed {
		if got, held := read.Passkeys[email]; !held || got != want {
			t.Errorf("the access read counts %d passkeys for %s (counted: %t), want %d: %s", got, email, held, want, access.body)
		}
	}
}
