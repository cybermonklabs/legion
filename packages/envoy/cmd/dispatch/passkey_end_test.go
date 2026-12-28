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

const passkeyMaintenanceSweepInterval = 2 * time.Second

const passkeyRecheckOnlySweepInterval = time.Hour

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

const groupInvitee = "member@other.example"

func groupedPasskey(t *testing.T, interval time.Duration) (*passkeyHarness, *virtualAuthenticator) {
	t.Helper()
	const email = groupInvitee
	settings := sweepEvery(interval)
	settings["DISPATCH_TEST_PASSKEY_LINKS_AVAILABLE"] = ""
	h := newPasskeyHarnessWith(t, settings)
	h.createProject(t, "GROUPED", passkeyAdmin)
	h.exec(t, `insert into access_groups (name, owner) values ('crew', $1)`, passkeyAdmin)
	h.exec(t, `insert into access_group_members (group_name, person) values ('crew', $1)`, email)
	h.exec(t, `insert into project_access (project_key, principal_kind, principal, added_by)
		values ('GROUPED', 'group', 'crew', '{"kind":"user","id":"admin@example.com"}')`)
	h.exec(t, `insert into people (email, member_kind) values ($1, 'restricted')`, email)
	device := newVirtualAuthenticator(t, passkeyHost(passkeyOrigin), passkeyOrigin)
	device.handle = device.id
	h.exec(t, `insert into passkey_accounts (email, user_handle, confirmed_at) values ($1, $2, now())`, email, device.handle)
	h.exec(t, `insert into passkeys (credential_id, email, user_handle, public_key, aaguid, flags)
		values ($1, $2, $3, $4, ''::bytea, 5)`, device.id, email, device.handle, device.publicKey(t))
	return h, device
}

func (h *passkeyHarness) unlistCrew(t *testing.T) {
	t.Helper()
	h.exec(t, `delete from project_access where project_key = 'GROUPED' and principal_kind = 'group' and principal = 'crew'`)
}

func TestPasskeySignInThroughAListedGroup(t *testing.T) {
	t.Parallel()
	const email = groupInvitee
	h, device := groupedPasskey(t, passkeyRecheckOnlySweepInterval)
	session := h.login(t, device, passkeyOrigin)
	h.requireMember(t, session, email, "restricted")
	h.ageConfirmation(t, email, 2*time.Hour)
	h.requireMember(t, session, email, "restricted")
	h.requireRenewed(t, email)
	before := h.count(t, "events", "")
	key := uuid.NewString()
	answer := passkeyRequest(t, h.process, passkeyOrigin, http.MethodPost, passkeyLinkPath(email), "{}", h.admin, "", key)
	requirePasskeyStatus(t, answer, http.StatusConflict, "RESTRICTED_MEMBER_UNAVAILABLE")
	var claimed int
	if err := h.database.Pool.QueryRow(t.Context(), `select count(*) from request_keys where idempotency_key = $1`, key).Scan(&claimed); err != nil {
		t.Fatal(err)
	}
	if h.count(t, "passkey_links", "") != 0 || h.count(t, "events", "") != before || claimed != 0 {
		t.Fatal("the held group invitation wrote a link, event or request key")
	}

	h.unlistCrew(t)
	generation := h.generation(t, email)
	begin, ceremony := beginPasskey(t, h.process, passkeyOrigin, "login", "{}")
	requirePasskeyRefusal(t, finishPasskey(t, h.process, passkeyOrigin, "login", device.assert(t, begin.body), ceremony),
		http.StatusForbidden, "NOT_LISTED")
	h.requireEnded(t, email, generation)
	h.requireSessionEnded(t, session)
}

func TestMaintenanceEndsAWithdrawnGroupSignIn(t *testing.T) {
	t.Parallel()
	h, device := groupedPasskey(t, passkeyMaintenanceSweepInterval)
	session := h.login(t, device, passkeyOrigin)
	h.requireMember(t, session, groupInvitee, "restricted")
	generation := h.generation(t, groupInvitee)
	h.unlistCrew(t)
	h.ageConfirmation(t, groupInvitee, 2*time.Hour)
	h.awaitPasskeysDeleted(t, groupInvitee)
	h.requireEnded(t, groupInvitee, generation)
	h.requireSessionEnded(t, session)
}

func TestAPasskeySignInOfAnUnlistedEmailIsRefused(t *testing.T) {
	t.Parallel()
	for _, invitation := range passkeyInvitations() {
		t.Run(invitation.name, func(t *testing.T) {
			h := newPasskeyHarness(t)
			const email = "withdrawn@outside.example"
			invitation.invite(t, h, email)
			device, session := h.enroll(t, email, h.makeLink(t, email, passkeyOrigin), passkeyOrigin)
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
		for _, caller := range h.refusedAdminCallers(t, "INVITED") {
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
		dispatchSlots.reserve(t, 2)
		h := newPasskeyHarness(t)
		const email = "ended@outside.example"
		invited(t, h, email)
		device, enrolled := h.enroll(t, email, h.makeLink(t, email, passkeyOrigin), passkeyOrigin)
		signedIn := h.login(t, device, passkeyOrigin)
		h.requireMember(t, enrolled, email, "restricted")
		h.requireMember(t, signedIn, email, "restricted")
		generation := h.generation(t, email)
		other := startPasskeyProcess(t, h.database, h.issuer, "example.com", nil)
		if who := readPasskeyWhoami(t, other, passkeyOrigin, signedIn); who.Login != email {
			t.Fatalf("the second process identified %q before deletion, want %q", who.Login, email)
		}
		h.write(t, http.MethodDelete, passkeysPath(email), nil, http.StatusNoContent)
		for _, session := range []*http.Cookie{enrolled, signedIn} {
			answer := passkeyRequest(t, other, passkeyOrigin, http.MethodGet, "/auth/whoami", "", session, "", "")
			requirePasskeyStatus(t, answer, http.StatusUnauthorized, "NO_IDENTITY")
		}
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

func passkeysPath(email string) string {
	return "/api/v2/members/" + url.PathEscape(email) + "/passkey-set"
}

func (h *passkeyHarness) requireEnded(t *testing.T, email string, generation int64) {
	t.Helper()
	passkeys, confirmed, links, got := h.count(t, "passkeys", email), h.confirmedAt(t, email), h.unusedLinks(t, email), h.generation(t, email)
	if passkeys != 0 || confirmed != "" || links != 0 || got != generation+1 {
		t.Fatalf("after the end %s holds %d passkeys, confirmation %q, %d unused links and generation %d; want none, none, none and %d",
			email, passkeys, confirmed, links, got, generation+1)
	}
}

func (h *passkeyHarness) requireRenewed(t *testing.T, email string) {
	t.Helper()
	var renewed bool
	if err := h.database.Pool.QueryRow(testwait.Context(t), `select coalesce(confirmed_at > now() - interval '1 minute', false)
		from passkey_accounts where email = $1`, email).Scan(&renewed); err != nil || !renewed {
		t.Fatalf("%s's passkey confirmation was renewed=%t (%v), want it renewed by the recheck", email, renewed, err)
	}
}

func (h *passkeyHarness) awaitPasskeysDeleted(t *testing.T, email string) {
	t.Helper()
	testwait.Until(t, "the maintenance sweep to delete "+email+"'s passkeys", func() (int64, bool) {
		passkeys := h.count(t, "passkeys", email)
		return passkeys, passkeys == 0
	})
}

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
