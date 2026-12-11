package main

import (
	"bytes"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/internal/ciphertoken"
	"github.com/sjawhar/envoy/internal/ciphertoken/ciphertokentest"
	"github.com/sjawhar/envoy/internal/testwait"
)

// passkeyLinkLifetime is how long a link enrolls after it is made, by the database's clock.
const passkeyLinkLifetime = 7 * 24 * time.Hour

// elsewhereOrigin is an origin Dispatch serves nothing at, which a credential made for another
// site names.
const elsewhereOrigin = "http://elsewhere.localhost"

func TestAPasskeySignsInTheSameMemberAsGoogle(t *testing.T) {
	// Not parallel: the real-process passkey check runs one server at a time.
	t.Run("a_new_person_is_limited", func(t *testing.T) {
		h := newPasskeyHarness(t, "workspace.example")
		const email = "new@outside.example"
		h.createProject(t, "INVITED", passkeyAdmin)
		h.invite(t, "INVITED", email)
		if got := h.count(t, "people", email); got != 0 {
			t.Fatalf("the invited email already has %d people rows, want a new person", got)
		}
		_, session := h.enroll(t, email, h.makeLink(t, email, passkeyOrigin), passkeyOrigin)
		h.requireMember(t, session, email, "limited")
		h.requireListedSignedIn(t, email, "limited")
	})

	t.Run("Google_first_then_passkey", func(t *testing.T) {
		h := newPasskeyHarness(t, "workspace.example")
		const email = "google-first@outside.example"
		h.createProject(t, "INVITED", passkeyAdmin)
		h.createProject(t, "OTHER", passkeyAdmin)
		h.invite(t, "INVITED", email)
		google := signInWithGoogle(t, h.process, h.issuer, email, "")
		h.requireMember(t, google, email, "limited")
		projects := h.projectKeys(t, google)
		if !slices.Equal(projects, []string{"INVITED"}) {
			t.Fatalf("Google's invited member sees %v, want only INVITED", projects)
		}
		token := h.mintToken(t, google, "before passkey enrollment", []string{"person", "approve"}, []string{"INVITED"})
		before := h.googleColumns(t, email)
		device, enrolled := h.enroll(t, email, h.makeLink(t, email, passkeyOrigin), passkeyOrigin)
		h.requireSameMember(t, enrolled, email, "limited", projects, token)
		if after := h.googleColumns(t, email); after != before {
			t.Fatalf("passkey enrollment changed Google's people columns: before %+v, after %+v", before, after)
		}
		signedIn := h.login(t, device, passkeyOrigin)
		h.requireSameMember(t, signedIn, email, "limited", projects, token)
		if after := h.googleColumns(t, email); after != before || after.Subject != "google-"+email {
			t.Fatalf("passkey sign-in replaced the Google account or membership: before %+v, after %+v", before, after)
		}
		h.requireMember(t, google, email, "limited")
		h.requireListedSignedIn(t, email, "limited")
	})

	t.Run("passkey_first_then_Google", func(t *testing.T) {
		h := newPasskeyHarness(t, "workspace.example")
		const email = "passkey-first@outside.example"
		h.createProject(t, "INVITED", passkeyAdmin)
		h.createProject(t, "OTHER", passkeyAdmin)
		h.invite(t, "INVITED", email)
		device, enrolled := h.enroll(t, email, h.makeLink(t, email, passkeyOrigin), passkeyOrigin)
		h.requireMember(t, enrolled, email, "limited")
		projects := h.projectKeys(t, enrolled)
		if !slices.Equal(projects, []string{"INVITED"}) {
			t.Fatalf("the passkey-first member sees %v, want only INVITED", projects)
		}
		if columns := h.googleColumns(t, email); columns.Subject != "" || columns.RefreshToken != "" || columns.ConfirmedAt != "" || columns.Invited {
			t.Fatalf("the passkey-first sign-in wrote Google's people columns: %+v", columns)
		}
		token := h.mintToken(t, enrolled, "before first Google sign-in", []string{"person", "approve"}, []string{"INVITED"})
		generation := h.generation(t, email)
		google := signInWithGoogle(t, h.process, h.issuer, email, "")
		h.requireSameMember(t, google, email, "limited", projects, token)
		if got := h.generation(t, email); got != generation+1 {
			t.Fatalf("first Google sign-in moved generation %d to %d, want exactly one end", generation, got)
		}
		ended := passkeyRequest(t, h.process, passkeyOrigin, http.MethodGet, "/auth/whoami", "", enrolled, "", "")
		requirePasskeyStatus(t, ended, http.StatusUnauthorized, "NO_IDENTITY")
		passkey := h.login(t, device, passkeyOrigin)
		h.requireSameMember(t, passkey, email, "limited", projects, token)
		again := signInWithGoogle(t, h.process, h.issuer, email, "")
		h.requireSameMember(t, again, email, "limited", projects, token)
		h.requireMember(t, passkey, email, "limited")
		if got := h.generation(t, email); got != generation+1 {
			t.Fatalf("later sign-ins ended sessions again: generation %d, want %d", got, generation+1)
		}
		if columns := h.googleColumns(t, email); columns.Subject != "google-"+email {
			t.Fatalf("the person's single row names %+v, want the Google account", columns)
		}
		h.requireListedSignedIn(t, email, "limited")
	})

	t.Run("a_Google_sign-in_after_a_passkey_one_is_confirmed_through_Google", func(t *testing.T) {
		h := newPasskeyHarness(t, "workspace.example")
		const email = "confirmed@outside.example"
		h.createProject(t, "INVITED", passkeyAdmin)
		h.invite(t, "INVITED", email)
		_, enrolled := h.enroll(t, email, h.makeLink(t, email, passkeyOrigin), passkeyOrigin)
		generation := h.generation(t, email)
		google := signInWithGoogle(t, h.process, h.issuer, email, "")
		ended := passkeyRequest(t, h.process, passkeyOrigin, http.MethodGet, "/auth/whoami", "", enrolled, "", "")
		requirePasskeyStatus(t, ended, http.StatusUnauthorized, "NO_IDENTITY")
		if got := h.generation(t, email); got != generation+1 {
			t.Fatalf("first Google sign-in moved generation to %d, want %d", got, generation+1)
		}
		refreshes := h.issuer.Refreshes()
		h.exec(t, `update people set confirmed_at = now() - interval '2 hours' where email = $1`, email)
		h.exec(t, `update passkey_accounts set confirmed_at = now() - interval '2 hours' where email = $1`, email)
		h.requireMember(t, google, email, "limited")
		if got := h.issuer.Refreshes(); got <= refreshes {
			t.Fatalf("the recheck made %d Google refreshes, before %d; want Google's path, not the passkey confirmer", got, refreshes)
		}
		var googleFresh, passkeyStale bool
		if err := h.database.Pool.QueryRow(testwait.Context(t), `select
			p.confirmed_at > now() - interval '1 hour', a.confirmed_at < now() - interval '1 hour'
			from people p join passkey_accounts a using (email) where email = $1`, email).Scan(&googleFresh, &passkeyStale); err != nil {
			t.Fatal(err)
		}
		if !googleFresh || !passkeyStale {
			t.Fatalf("recheck: Google's confirmation fresh=%t, passkey confirmation unchanged=%t", googleFresh, passkeyStale)
		}
	})
}

func TestAPasskeySettlesAnUnregisteredFullRowAsGoogleDoes(t *testing.T) {
	// Not parallel: the real-process passkey check runs one server at a time.
	for _, row := range []string{"a_full_row", "an_owners_full_row"} {
		t.Run(row, func(t *testing.T) {
			h := newPasskeyHarness(t, "workspace.example")
			const email = "existing@outside.example"
			h.createProject(t, "INVITED", passkeyAdmin)
			h.createProject(t, "OTHER", passkeyAdmin)
			h.invite(t, "INVITED", email)
			h.exec(t, `insert into people (email, member_kind, registered_at, signed_in_at) values ($1, 'full', null, now() - interval '2 hours')`, email)
			if row == "an_owners_full_row" {
				h.createProject(t, "OWNED", email)
			}
			google := signInWithGoogle(t, h.process, h.issuer, email, "")
			h.requireMember(t, google, email, "limited")
			projects := h.projectKeys(t, google)
			token := h.mintToken(t, google, "before passkey settlement", []string{"person", "approve"}, []string{"INVITED"})
			before := h.googleColumns(t, email)
			// Give the passkey path the same legacy full, unregistered row that Google just
			// settled. Keep the Google account and the existing agent token in that one row.
			h.exec(t, `update people set member_kind = 'full', registered_at = null where email = $1`, email)
			_, session := h.enroll(t, email, h.makeLink(t, email, passkeyOrigin), passkeyOrigin)
			h.requireSameMember(t, session, email, "limited", projects, token)
			if after := h.googleColumns(t, email); after != before {
				t.Fatalf("settlement changed Google's columns: before %+v, after %+v", before, after)
			}
			var registered bool
			if err := h.database.Pool.QueryRow(testwait.Context(t), `select registered_at is not null from people where email = $1`, email).Scan(&registered); err != nil || registered {
				t.Fatalf("settlement registered the invited person: registered=%t, err=%v", registered, err)
			}
			h.requireListedSignedIn(t, email, "limited")
		})
	}
}

func TestAPasskeyKeepsTheKindAnAdminRegistered(t *testing.T) {
	// Not parallel: the real-process passkey check runs one server at a time.
	for _, kind := range []string{"full", "limited"} {
		t.Run(kind, func(t *testing.T) {
			h := newPasskeyHarness(t, "workspace.example")
			const email = "registered@outside.example"
			h.createProject(t, "INVITED", passkeyAdmin)
			h.createProject(t, "OTHER", passkeyAdmin)
			h.registerMember(t, email, kind)
			h.invite(t, "INVITED", email)
			google := signInWithGoogle(t, h.process, h.issuer, email, "")
			h.requireMember(t, google, email, kind)
			projects := h.projectKeys(t, google)
			token := h.mintToken(t, google, "before passkey sign-in", []string{"person", "approve"}, []string{"INVITED"})
			before := h.googleColumns(t, email)
			device, enrolled := h.enroll(t, email, h.makeLink(t, email, passkeyOrigin), passkeyOrigin)
			h.requireSameMember(t, enrolled, email, kind, projects, token)
			session := h.login(t, device, passkeyOrigin)
			h.requireSameMember(t, session, email, kind, projects, token)
			if after := h.googleColumns(t, email); after != before {
				t.Fatalf("the registered member's passkey changed Google's columns: before %+v, after %+v", before, after)
			}
			var registered bool
			if err := h.database.Pool.QueryRow(testwait.Context(t), `select registered_at is not null from people where email = $1`, email).Scan(&registered); err != nil || !registered {
				t.Fatalf("passkey sign-in lost the admin's registration: registered=%t, err=%v", registered, err)
			}
			h.requireListedSignedIn(t, email, kind)
		})
	}
}

func TestAPasskeyLinkEnrollsTheInvitedEmail(t *testing.T) {
	t.Parallel()
	t.Run("listed", func(t *testing.T) {
		h := newPasskeyHarness(t, "workspace.example")
		const email = "listed@outside.example"
		h.createProject(t, "INVITED", passkeyAdmin)
		h.invite(t, "INVITED", email)
		link := h.makeLink(t, email, passkeyOrigin)
		var expires time.Time
		var sevenDays, madeNow bool
		if err := h.database.Pool.QueryRow(testwait.Context(t), `select expires_at, expires_at = made_at + interval '7 days',
			made_at between now() - interval '1 minute' and now() from passkey_links where email = $1`, email).
			Scan(&expires, &sevenDays, &madeNow); err != nil {
			t.Fatalf("read the link's row: %v", err)
		}
		if !sevenDays || !madeNow || link.ExpiresAt.Sub(expires).Abs() >= time.Second {
			t.Fatalf("the link answers expires_at %s, its row lapses at %s, 7 days after it was made=%t, made just now=%t; want the row's 7 days from now",
				link.ExpiresAt, expires, sevenDays, madeNow)
		}
		device, session := h.enroll(t, email, link, passkeyOrigin)
		if passkeys, spent := h.count(t, "passkeys", email), h.linkUsed(t, link); passkeys != 1 || !spent {
			t.Fatalf("the enrollment stored %d passkeys and spent the link=%t, want one passkey and the link spent", passkeys, spent)
		}
		h.requireMember(t, session, email, "limited")

		// A later link's begin keeps the person's user handle, excludes the passkey they hold, and
		// writes nothing: its ceremony rides in its cookie.
		later := h.makeLink(t, email, passkeyOrigin)
		ceremonies, accounts := h.count(t, "passkey_ceremonies", ""), h.count(t, "passkey_accounts", "")
		begin, _ := beginPasskey(t, h.process, passkeyOrigin, "register", enrollmentBody(t, later))
		options := readCeremonyOptions(t, begin.body)
		var excluded []string
		for _, credential := range options.PublicKey.ExcludeCredentials {
			excluded = append(excluded, credential.ID)
		}
		if options.PublicKey.User.ID != base64.RawURLEncoding.EncodeToString(device.handle) ||
			!slices.Equal(excluded, []string{base64.RawURLEncoding.EncodeToString(device.id)}) {
			t.Fatalf("a later link's begin answered %s, want the person's user handle and their passkey excluded", begin.body)
		}
		if h.count(t, "passkey_ceremonies", "") != ceremonies || h.count(t, "passkey_accounts", "") != accounts || h.linkUsed(t, later) {
			t.Fatal("the enrollment's begin wrote a ceremony, an account or the link's use")
		}
	})

	t.Run("through_a_group", func(t *testing.T) {
		h := newPasskeyHarness(t, "workspace.example")
		const email = "grouped@outside.example"
		h.createProject(t, "INVITED", passkeyAdmin)
		h.createProject(t, "OTHER", passkeyAdmin)
		h.group(t, "outside-people", email)
		h.listGroup(t, "INVITED", "outside-people")
		_, session := h.enroll(t, email, h.makeLink(t, email, passkeyOrigin), passkeyOrigin)
		h.requireMember(t, session, email, "limited")
		if projects := h.projectKeys(t, session); !slices.Equal(projects, []string{"INVITED"}) {
			t.Fatalf("the group's member sees %v, want only INVITED", projects)
		}
	})

	t.Run("registered", func(t *testing.T) {
		h := newPasskeyHarness(t, "workspace.example")
		const email = "registered@outside.example"
		h.registerMember(t, email, "limited")
		_, session := h.enroll(t, email, h.makeLink(t, email, passkeyOrigin), passkeyOrigin)
		h.requireMember(t, session, email, "limited")
	})

	// makeLink holds the answer to the canonical origin whatever address the admin made it at.
	t.Run("the_link_is_the_canonical_address_s", func(t *testing.T) {
		h := newPasskeyHarness(t, "workspace.example")
		const email = "canonical@outside.example"
		h.createProject(t, "INVITED", passkeyAdmin)
		h.invite(t, "INVITED", email)
		_, session := h.enroll(t, email, h.makeLink(t, email, passkeyServedOrigin), passkeyOrigin)
		h.requireMember(t, session, email, "limited")
	})

	t.Run("signs_in_again_with_the_passkey", func(t *testing.T) {
		h := newPasskeyHarness(t, "workspace.example")
		const email = "again@outside.example"
		h.createProject(t, "INVITED", passkeyAdmin)
		h.invite(t, "INVITED", email)
		device, enrolled := h.enroll(t, email, h.makeLink(t, email, passkeyOrigin), passkeyOrigin)
		session := h.login(t, device, passkeyOrigin)
		h.requireMember(t, session, email, "limited")
		h.requireMember(t, enrolled, email, "limited")
		var used bool
		if err := h.database.Pool.QueryRow(testwait.Context(t), `select last_used_at is not null from passkeys where credential_id = $1`,
			device.id).Scan(&used); err != nil || !used || h.signCount(t, device) != int64(device.count) {
			t.Fatalf("the sign-in recorded its use=%t and counter %d, want its use and %d (%v)", used, h.signCount(t, device), device.count, err)
		}
	})
}

func TestAPasskeyLinkWorksOnce(t *testing.T) {
	t.Parallel()
	h := newPasskeyHarness(t, "workspace.example")
	const email = "once@outside.example"
	h.createProject(t, "INVITED", passkeyAdmin)
	h.invite(t, "INVITED", email)
	link := h.makeLink(t, email, passkeyOrigin)
	// Two begins of one link, as two tabs make them: each answers while the link is unused.
	first, firstCeremony := beginPasskey(t, h.process, passkeyOrigin, "register", enrollmentBody(t, link))
	second, secondCeremony := beginPasskey(t, h.process, passkeyOrigin, "register", enrollmentBody(t, link))
	device := newVirtualAuthenticator(t, passkeyHost(passkeyOrigin), passkeyOrigin)
	finished := finishPasskey(t, h.process, passkeyOrigin, "register", device.register(t, first.body), firstCeremony)
	requirePasskeyStatus(t, finished, http.StatusOK, "")
	session := passkeyCookie(t, finished, "dsession")

	other := newVirtualAuthenticator(t, passkeyHost(passkeyOrigin), passkeyOrigin)
	requirePasskeyRefusal(t, finishPasskey(t, h.process, passkeyOrigin, "register", other.register(t, second.body), secondCeremony),
		http.StatusGone, "INVITATION_USED")
	requirePasskeyRefusal(t, passkeyRequest(t, h.process, passkeyOrigin, http.MethodPost, "/auth/passkey/register/begin",
		enrollmentBody(t, link), nil, "", ""), http.StatusGone, "INVITATION_USED")
	credentials := h.credentials(t, email)
	if len(credentials) != 1 || !bytes.Equal(credentials[0], device.id) {
		t.Fatalf("the link enrolled %d credentials, want the first finish's alone", len(credentials))
	}
	h.requireMember(t, session, email, "limited")
}

func TestAPasskeyLinkLapsesAfterSevenDays(t *testing.T) {
	t.Parallel()
	// The database judges the lapse, so each row stages the link's row off the database's clock.
	// The row inside the lapse stages it a second short of 7 days and reads the database's clock
	// after the finish: an enrollment that ended before the lapse must have enrolled, and one that
	// a slow machine carried past it is tried again with twice the time to spare, up to a minute.
	t.Run("a_second_short_of_seven_days_enrolls", func(t *testing.T) {
		h := newPasskeyHarness(t, "workspace.example")
		const email = "inside@outside.example"
		h.createProject(t, "INVITED", passkeyAdmin)
		h.invite(t, "INVITED", email)
		link := h.makeLink(t, email, passkeyOrigin)
		for spare := time.Second; ; spare *= 2 {
			if spare > time.Minute {
				t.Fatalf("no enrollment ended inside the 7 days with up to %s to spare", time.Minute)
			}
			h.ageLink(t, email, passkeyLinkLifetime-spare)
			lapses := h.linkExpiry(t, link)
			begin := passkeyRequest(t, h.process, passkeyOrigin, http.MethodPost, "/auth/passkey/register/begin", enrollmentBody(t, link), nil, "", "")
			var finish httpAnswer
			if begin.status == http.StatusOK {
				device := newVirtualAuthenticator(t, passkeyHost(passkeyOrigin), passkeyOrigin)
				finish = finishPasskey(t, h.process, passkeyOrigin, "register", device.register(t, begin.body), passkeyCookie(t, begin, passkeyCeremonyName))
			}
			ended := h.databaseNow(t)
			if begin.status == http.StatusOK && finish.status == http.StatusOK {
				h.requireMember(t, passkeyCookie(t, finish, "dsession"), email, "limited")
				if passkeys, spent := h.count(t, "passkeys", email), h.linkUsed(t, link); passkeys != 1 || !spent {
					t.Fatalf("the enrollment stored %d passkeys and spent the link=%t, want one and spent", passkeys, spent)
				}
				return
			}
			if ended.Before(lapses) {
				t.Fatalf("the begin answered %s and the finish %s, both before the link lapsed at %s by the database's clock (read %s); want each 200",
					begin, finish, lapses, ended)
			}
			t.Logf("the try with %s to spare ended at %s, past the lapse at %s; trying again with %s", spare, ended, lapses, 2*spare)
		}
	})

	t.Run("at_seven_days_the_begin_is_refused", func(t *testing.T) {
		h := newPasskeyHarness(t, "workspace.example")
		const email = "begin-lapsed@outside.example"
		h.createProject(t, "INVITED", passkeyAdmin)
		h.invite(t, "INVITED", email)
		link := h.makeLink(t, email, passkeyOrigin)
		h.ageLink(t, email, passkeyLinkLifetime)
		requirePasskeyRefusal(t, passkeyRequest(t, h.process, passkeyOrigin, http.MethodPost, "/auth/passkey/register/begin",
			enrollmentBody(t, link), nil, "", ""), http.StatusGone, "INVITATION_EXPIRED")
		h.requireNothingEnrolled(t, email, link)
	})

	t.Run("at_seven_days_the_finish_is_refused", func(t *testing.T) {
		h := newPasskeyHarness(t, "workspace.example")
		const email = "finish-lapsed@outside.example"
		h.createProject(t, "INVITED", passkeyAdmin)
		h.invite(t, "INVITED", email)
		link := h.makeLink(t, email, passkeyOrigin)
		begin, ceremony := beginPasskey(t, h.process, passkeyOrigin, "register", enrollmentBody(t, link))
		h.ageLink(t, email, passkeyLinkLifetime)
		device := newVirtualAuthenticator(t, passkeyHost(passkeyOrigin), passkeyOrigin)
		requirePasskeyRefusal(t, finishPasskey(t, h.process, passkeyOrigin, "register", device.register(t, begin.body), ceremony),
			http.StatusGone, "INVITATION_EXPIRED")
		h.requireNothingEnrolled(t, email, link)
	})
}

func TestANewPasskeyLinkEndsTheEmailsUnusedLinks(t *testing.T) {
	t.Parallel()
	h := newPasskeyHarness(t, "workspace.example")
	const email, other = "renewed@outside.example", "other@outside.example"
	h.createProject(t, "INVITED", passkeyAdmin)
	h.invite(t, "INVITED", email)
	h.invite(t, "INVITED", other)
	othersLink := h.makeLink(t, other, passkeyOrigin)
	ended := h.makeLink(t, email, passkeyOrigin)
	begun, ceremony := beginPasskey(t, h.process, passkeyOrigin, "register", enrollmentBody(t, ended))
	newer := h.makeLink(t, email, passkeyOrigin)
	if links := h.unusedLinks(t, email); links != 1 {
		t.Fatalf("%s holds %d unused links after a new one, want the new one alone", email, links)
	}
	requirePasskeyRefusal(t, passkeyRequest(t, h.process, passkeyOrigin, http.MethodPost, "/auth/passkey/register/begin",
		enrollmentBody(t, ended), nil, "", ""), http.StatusNotFound, "INVITATION_UNKNOWN")
	device := newVirtualAuthenticator(t, passkeyHost(passkeyOrigin), passkeyOrigin)
	requirePasskeyRefusal(t, finishPasskey(t, h.process, passkeyOrigin, "register", device.register(t, begun.body), ceremony),
		http.StatusNotFound, "INVITATION_UNKNOWN")
	h.requireNothingEnrolled(t, email, ended)
	_, session := h.enroll(t, email, newer, passkeyOrigin)
	h.requireMember(t, session, email, "limited")
	_, othersSession := h.enroll(t, other, othersLink, passkeyOrigin)
	h.requireMember(t, othersSession, other, "limited")
}

func TestAPasskeyLinkStopsOnceTheEmailIsNoLongerInvited(t *testing.T) {
	t.Parallel()
	for _, invitation := range passkeyInvitations() {
		t.Run(invitation.name, func(t *testing.T) {
			t.Run("before_the_begin", func(t *testing.T) {
				h := newPasskeyHarness(t, "workspace.example")
				const email = "withdrawn@outside.example"
				invitation.invite(t, h, email)
				link := h.makeLink(t, email, passkeyOrigin)
				invitation.withdraw(t, h, email)
				requirePasskeyRefusal(t, passkeyRequest(t, h.process, passkeyOrigin, http.MethodPost, "/auth/passkey/register/begin",
					enrollmentBody(t, link), nil, "", ""), http.StatusForbidden, "INVITATION_NOT_LISTED")
				h.requireNothingEnrolled(t, email, link)
			})
			t.Run("between_the_begin_and_the_finish", func(t *testing.T) {
				h := newPasskeyHarness(t, "workspace.example")
				const email = "withdrawn@outside.example"
				invitation.invite(t, h, email)
				link := h.makeLink(t, email, passkeyOrigin)
				begin, ceremony := beginPasskey(t, h.process, passkeyOrigin, "register", enrollmentBody(t, link))
				invitation.withdraw(t, h, email)
				device := newVirtualAuthenticator(t, passkeyHost(passkeyOrigin), passkeyOrigin)
				requirePasskeyRefusal(t, finishPasskey(t, h.process, passkeyOrigin, "register", device.register(t, begin.body), ceremony),
					http.StatusForbidden, "INVITATION_NOT_LISTED")
				h.requireNothingEnrolled(t, email, link)
			})
		})
	}
}

func TestOnlyAnAdminMakesAPasskeyLink(t *testing.T) {
	t.Parallel()
	broker := ciphertokentest.NewStubBroker(t)
	agent := ciphertokentest.NewCaller(t)
	h := newPasskeyHarnessWith(t, "workspace.example", map[string]string{
		"DISPATCH_AGENT_SECRETS_URL":                broker.Server.URL,
		"DISPATCH_AGENT_SECRETS_ACCOUNT_TOKEN_FILE": writeFile(t, "broker-account-token", "the dispatch account's projected token\n"),
	})
	const email = "invited@outside.example"
	h.createProject(t, "INVITED", passkeyAdmin)
	h.invite(t, "INVITED", email)
	// The admin's own agent, on a broker token that names the one project INVITED.
	const scoped = "a-broker-token-of-the-admin-for-INVITED"
	broker.Says(scoped, ciphertoken.Introspection{
		Active: true, Session: "passkey-admin-agent", Person: passkeyAdmin, ProjectScope: ciphertoken.ProjectScopeNamed,
		Projects: []string{"INVITED"}, Scope: "dispatch.write", ExpiresAt: time.Now().Add(time.Hour).Unix(),
		ClientID: ciphertoken.ExchangeClientID, Thumbprint: agent.JKT(),
	})
	refused := append(h.refusedAdminCallers(t), passkeyRefusedCaller{
		name: "a_project-scoped_token", status: http.StatusForbidden,
		send: func(t *testing.T, method, path string) httpAnswer {
			t.Helper()
			signed := agent.Signed(t, method, passkeyOrigin+path, scoped)
			return passkeyRequestWith(t, h.process, passkeyOrigin, method, path, "{}", nil, http.Header{
				"Authorization": {signed.Header.Get("Authorization")}, "Dpop": {signed.Header.Get("DPoP")},
				"Idempotency-Key": {uuid.NewString()},
			})
		},
	})
	for _, caller := range refused {
		t.Run(caller.name, func(t *testing.T) {
			answer := caller.send(t, http.MethodPost, passkeyLinkPath(email))
			if answer.status != caller.status || (caller.code != "" && answer.code() != caller.code) {
				t.Fatalf("answered %s, want %d %s", answer, caller.status, caller.code)
			}
			if strings.Contains(string(answer.body), "/enroll") {
				t.Errorf("the refusal holds a link: %s", answer)
			}
			if links := h.count(t, "passkey_links", email); links != 0 {
				t.Fatalf("the refusal wrote %d links, want none", links)
			}
		})
	}
	t.Run("the_admin_s_browser", func(t *testing.T) {
		h.makeLink(t, email, passkeyOrigin)
		if links := h.count(t, "passkey_links", email); links != 1 {
			t.Fatalf("the admin's link wrote %d rows, want one", links)
		}
	})
}

func TestNoPasskeyLinkForAnUninvitedEmail(t *testing.T) {
	t.Parallel()
	h := newPasskeyHarness(t, "workspace.example")
	h.createProject(t, "INVITED", passkeyAdmin)
	const withdrawn = "withdrawn@outside.example"
	h.invite(t, "INVITED", withdrawn)
	h.uninvite(t, "INVITED", withdrawn)
	for _, row := range []struct{ name, email string }{
		{name: "never_invited", email: "nobody@outside.example"},
		{name: "invitation_withdrawn", email: withdrawn},
	} {
		email := row.email
		t.Run(row.name, func(t *testing.T) {
			answer := passkeyRequest(t, h.process, passkeyOrigin, http.MethodPost, passkeyLinkPath(email), "{}", h.admin, "", uuid.NewString())
			requirePasskeyStatus(t, answer, http.StatusConflict, "PASSKEY_LINK_NOT_INVITED")
			if links := h.count(t, "passkey_links", email); links != 0 || strings.Contains(string(answer.body), "/enroll") {
				t.Fatalf("the refusal %s wrote %d links, want no link", answer, links)
			}
		})
	}
}

func TestAPasskeyLinkIsStoredOnlyAsItsHash(t *testing.T) {
	t.Parallel()
	h := newPasskeyHarness(t, "workspace.example")
	const email = "hashed@outside.example"
	h.createProject(t, "INVITED", passkeyAdmin)
	h.invite(t, "INVITED", email)
	// A registration gives the email a member row, so the member list below has a row for it.
	h.registerMember(t, email, "limited")
	link := h.makeLink(t, email, passkeyOrigin)
	token, raw := linkToken(t, link)

	t.Run("the_row_holds_the_sha256_of_the_32_decoded_bytes", func(t *testing.T) {
		digest := sha256.Sum256(raw)
		if stored := h.linkHashes(t, email); len(stored) != 1 || !bytes.Equal(stored[0], digest[:]) {
			t.Fatalf("the email's link rows hold %x, want the SHA-256 %x of the token's 32 bytes alone", stored, digest)
		}
	})

	t.Run("no_row_of_request_keys_passkey_links_or_events_holds_the_token", func(t *testing.T) {
		// The token as the link writes it, as standard base64 writes it, and as Postgres writes
		// its bytes in hex.
		for _, table := range []string{"request_keys", "request_key_steps", "passkey_links", "events"} {
			var holding int64
			if err := h.database.Pool.QueryRow(testwait.Context(t), `select count(*) from `+table+` held
				where strpos(held::text, $1) > 0 or strpos(held::text, $2) > 0 or strpos(lower(held::text), $3) > 0`,
				token, base64.StdEncoding.EncodeToString(raw), hex.EncodeToString(raw)).Scan(&holding); err != nil {
				t.Fatalf("search %s for the token: %v", table, err)
			}
			if holding != 0 {
				t.Errorf("%d rows of %s hold the link's token", holding, table)
			}
		}
	})

	t.Run("the_member_list_holds_no_link", func(t *testing.T) {
		for _, path := range []string{"/api/v2/members", "/api/v2/projects/INVITED/access"} {
			answer := passkeyRequest(t, h.process, passkeyOrigin, http.MethodGet, path, "", h.admin, "", "")
			requirePasskeyStatus(t, answer, http.StatusOK, "")
			if body := string(answer.body); !strings.Contains(body, email) || strings.Contains(body, token) || strings.Contains(body, "/enroll") {
				t.Fatalf("GET %s answered %s, want the email's row and no link", path, body)
			}
		}
	})

	t.Run("a_repeat_under_its_key_answers_409_KEY_COMMITTED_and_no_link", func(t *testing.T) {
		const repeated = "repeated@outside.example"
		h.invite(t, "INVITED", repeated)
		key := uuid.NewString()
		first := passkeyRequest(t, h.process, passkeyOrigin, http.MethodPost, passkeyLinkPath(repeated), "{}", h.admin, "", key)
		requirePasskeyStatus(t, first, http.StatusCreated, "")
		var made passkeyLink
		if err := json.Unmarshal(first.body, &made); err != nil {
			t.Fatalf("the link's answer %s: %v", first, err)
		}
		madeToken, madeRaw := linkToken(t, made)
		again := passkeyRequest(t, h.process, passkeyOrigin, http.MethodPost, passkeyLinkPath(repeated), "{}", h.admin, "", key)
		requirePasskeyStatus(t, again, http.StatusConflict, "KEY_COMMITTED")
		if strings.Contains(string(again.body), madeToken) || strings.Contains(string(again.body), "/enroll") {
			t.Fatalf("the repeat answered %s, which shows the link again", again)
		}
		digest := sha256.Sum256(madeRaw)
		if stored := h.linkHashes(t, repeated); len(stored) != 1 || !bytes.Equal(stored[0], digest[:]) {
			t.Fatalf("after the repeat the email's links are %x, want the first answer's alone", stored)
		}
	})
}

func TestAPasskeyCeremonyIsTakenOnce(t *testing.T) {
	t.Parallel()
	enrolled := func(t *testing.T, h *passkeyHarness, email string) *virtualAuthenticator {
		t.Helper()
		h.createProject(t, "INVITED", passkeyAdmin)
		h.invite(t, "INVITED", email)
		device, _ := h.enroll(t, email, h.makeLink(t, email, passkeyOrigin), passkeyOrigin)
		return device
	}

	t.Run("enrollment", func(t *testing.T) {
		h := newPasskeyHarness(t, "workspace.example")
		const email = "enrolled-once@outside.example"
		h.createProject(t, "INVITED", passkeyAdmin)
		h.invite(t, "INVITED", email)
		link := h.makeLink(t, email, passkeyOrigin)
		begin, ceremony := beginPasskey(t, h.process, passkeyOrigin, "register", enrollmentBody(t, link))
		answer := newVirtualAuthenticator(t, passkeyHost(passkeyOrigin), passkeyOrigin).register(t, begin.body)
		requirePasskeyStatus(t, finishPasskey(t, h.process, passkeyOrigin, "register", answer, ceremony), http.StatusOK, "")
		requirePasskeyRefusal(t, finishPasskey(t, h.process, passkeyOrigin, "register", answer, ceremony), http.StatusBadRequest, "CEREMONY_EXPIRED")
		if passkeys := h.count(t, "passkeys", email); passkeys != 1 {
			t.Fatalf("the ceremony taken twice stored %d passkeys, want one", passkeys)
		}
	})

	t.Run("sign-in_same_answer", func(t *testing.T) {
		h := newPasskeyHarness(t, "workspace.example")
		device := enrolled(t, h, "same-answer@outside.example")
		begin, ceremony := beginPasskey(t, h.process, passkeyOrigin, "login", "{}")
		answer := device.assert(t, begin.body)
		requirePasskeyStatus(t, finishPasskey(t, h.process, passkeyOrigin, "login", answer, ceremony), http.StatusOK, "")
		requirePasskeyRefusal(t, finishPasskey(t, h.process, passkeyOrigin, "login", answer, ceremony), http.StatusBadRequest, "CEREMONY_EXPIRED")
	})

	t.Run("sign-in_second_answer_to_one_begin", func(t *testing.T) {
		h := newPasskeyHarness(t, "workspace.example")
		device := enrolled(t, h, "second-answer@outside.example")
		begin, ceremony := beginPasskey(t, h.process, passkeyOrigin, "login", "{}")
		first, second := device.assert(t, begin.body), device.assert(t, begin.body)
		requirePasskeyStatus(t, finishPasskey(t, h.process, passkeyOrigin, "login", first, ceremony), http.StatusOK, "")
		requirePasskeyRefusal(t, finishPasskey(t, h.process, passkeyOrigin, "login", second, ceremony), http.StatusBadRequest, "CEREMONY_EXPIRED")
		if count := h.signCount(t, device); count != 1 {
			t.Fatalf("the stored counter is %d after the second answer was refused, want the first answer's 1", count)
		}
	})

	// Two processes serve the one database at once: a ceremony lives in its signed cookie and its
	// use in Postgres, never in the memory of the process that began it.
	t.Run("a_begin_on_one_process_finishes_on_another", func(t *testing.T) {
		dispatchSlots.reserve(t, 2)
		h := newPasskeyHarness(t, "workspace.example")
		other := startPasskeyProcess(t, h.database, h.issuer, "workspace.example", nil)
		const email = "two-processes@outside.example"
		h.createProject(t, "INVITED", passkeyAdmin)
		h.invite(t, "INVITED", email)
		link := h.makeLink(t, email, passkeyOrigin)
		begin, ceremony := beginPasskey(t, h.process, passkeyOrigin, "register", enrollmentBody(t, link))
		device := newVirtualAuthenticator(t, passkeyHost(passkeyOrigin), passkeyOrigin)
		answer := device.register(t, begin.body)
		finished := finishPasskey(t, other, passkeyOrigin, "register", answer, ceremony)
		requirePasskeyStatus(t, finished, http.StatusOK, "")
		h.requireMember(t, passkeyCookie(t, finished, "dsession"), email, "limited")
		requirePasskeyRefusal(t, finishPasskey(t, h.process, passkeyOrigin, "register", answer, ceremony), http.StatusBadRequest, "CEREMONY_EXPIRED")

		begin, ceremony = beginPasskey(t, other, passkeyOrigin, "login", "{}")
		answer = device.assert(t, begin.body)
		finished = finishPasskey(t, h.process, passkeyOrigin, "login", answer, ceremony)
		requirePasskeyStatus(t, finished, http.StatusOK, "")
		h.requireMember(t, passkeyCookie(t, finished, "dsession"), email, "limited")
		requirePasskeyRefusal(t, finishPasskey(t, other, passkeyOrigin, "login", answer, ceremony), http.StatusBadRequest, "CEREMONY_EXPIRED")
	})
}

func TestAPasskeyOfAnotherOriginIsRefused(t *testing.T) {
	t.Parallel()
	invited := func(t *testing.T, h *passkeyHarness, email string) passkeyLink {
		t.Helper()
		h.createProject(t, "INVITED", passkeyAdmin)
		h.invite(t, "INVITED", email)
		return h.makeLink(t, email, passkeyOrigin)
	}

	for _, row := range []struct {
		name         string
		rpID, origin string
	}{
		// The browser was at another site, which named Dispatch's relying party.
		{name: "enrollment_from_another_origin", rpID: passkeyHost(passkeyOrigin), origin: elsewhereOrigin},
		// The browser was at Dispatch, and the credential is another relying party's.
		{name: "enrollment_for_another_relying_party", rpID: passkeyHost(elsewhereOrigin), origin: passkeyOrigin},
	} {
		t.Run(row.name, func(t *testing.T) {
			h := newPasskeyHarness(t, "workspace.example")
			const email = "elsewhere@outside.example"
			link := invited(t, h, email)
			begin, ceremony := beginPasskey(t, h.process, passkeyOrigin, "register", enrollmentBody(t, link))
			device := newVirtualAuthenticator(t, row.rpID, row.origin)
			requirePasskeyRefusal(t, finishPasskey(t, h.process, passkeyOrigin, "register", device.register(t, begin.body), ceremony),
				http.StatusBadRequest, "PASSKEY_REFUSED")
			h.requireNothingEnrolled(t, email, link)
		})
	}

	t.Run("sign-in_from_another_origin", func(t *testing.T) {
		h := newPasskeyHarness(t, "workspace.example")
		const email = "signs-in-elsewhere@outside.example"
		device, _ := h.enroll(t, email, invited(t, h, email), passkeyOrigin)
		device.origin = elsewhereOrigin
		begin, ceremony := beginPasskey(t, h.process, passkeyOrigin, "login", "{}")
		requirePasskeyRefusal(t, finishPasskey(t, h.process, passkeyOrigin, "login", device.assert(t, begin.body), ceremony),
			http.StatusBadRequest, "PASSKEY_REFUSED")
		if count := h.signCount(t, device); count != 0 {
			t.Fatalf("the refused sign-in stored the counter %d, want the enrollment's 0", count)
		}
	})

	t.Run("at_a_served_address_the_begin_names_its_host", func(t *testing.T) {
		h := newPasskeyHarness(t, "workspace.example")
		const email = "served@outside.example"
		link := invited(t, h, email)
		begin, _ := beginPasskey(t, h.process, passkeyServedOrigin, "login", "{}")
		if options := readCeremonyOptions(t, begin.body); options.PublicKey.RPID != passkeyHost(passkeyServedOrigin) {
			t.Fatalf("the served address's login begin answered %s, want the relying party %s", begin.body, passkeyHost(passkeyServedOrigin))
		}
		// enroll holds the register begin's relying party to the served address's host too.
		device, _ := h.enroll(t, email, link, passkeyServedOrigin)
		h.requireMember(t, h.login(t, device, passkeyServedOrigin), email, "limited")
	})

	t.Run("a_passkey_enrolled_at_the_canonical_address_is_refused_at_a_served_address", func(t *testing.T) {
		h := newPasskeyHarness(t, "workspace.example")
		const email = "canonical-only@outside.example"
		device, _ := h.enroll(t, email, invited(t, h, email), passkeyOrigin)
		// The browser at the served address presents the canonical relying party's passkey.
		device.origin = passkeyServedOrigin
		begin, ceremony := beginPasskey(t, h.process, passkeyServedOrigin, "login", "{}")
		requirePasskeyRefusal(t, finishPasskey(t, h.process, passkeyServedOrigin, "login", device.assert(t, begin.body), ceremony),
			http.StatusBadRequest, "PASSKEY_REFUSED")
	})

	t.Run("a_former_address_answers_404", func(t *testing.T) {
		const former = "http://former.localhost"
		h := newPasskeyHarnessWith(t, "workspace.example", map[string]string{"DISPATCH_FORMER_ORIGINS": former})
		const email = "former@outside.example"
		link := invited(t, h, email)
		beginPasskey(t, h.process, passkeyOrigin, "login", "{}")
		before := h.count(t, "passkey_ceremonies", "")
		for _, route := range []struct{ path, body string }{
			{"/auth/passkey/register/begin", enrollmentBody(t, link)},
			{"/auth/passkey/register/finish", "{}"},
			{"/auth/passkey/login/begin", "{}"},
			{"/auth/passkey/login/finish", "{}"},
		} {
			answer := passkeyRequest(t, h.process, former, http.MethodPost, route.path, route.body, nil, "", "")
			if answer.status != http.StatusNotFound || answer.code() != "NOT_FOUND" || len(answer.header.Values("Set-Cookie")) != 0 {
				t.Errorf("%s at the former address answered %s with %v, want 404 NOT_FOUND and no cookie", route.path, answer, answer.header.Values("Set-Cookie"))
			}
		}
		if h.count(t, "passkey_ceremonies", "") != before {
			t.Error("a ceremony route at the former address wrote a ceremony")
		}
		h.requireNothingEnrolled(t, email, link)
	})
}

func TestASignCountThatDidNotAdvanceIsRefused(t *testing.T) {
	t.Parallel()
	h := newPasskeyHarness(t, "workspace.example")
	h.createProject(t, "INVITED", passkeyAdmin)
	for _, row := range []struct {
		stored, presented uint32
		served            bool
	}{
		{stored: 5, presented: 5}, {stored: 5, presented: 4}, {stored: 3, presented: 0},
		{stored: 5, presented: 6, served: true}, {stored: 0, presented: 0, served: true},
	} {
		t.Run(fmt.Sprintf("stored_%d_presented_%d", row.stored, row.presented), func(t *testing.T) {
			email := fmt.Sprintf("count-%d-%d@outside.example", row.stored, row.presented)
			h.invite(t, "INVITED", email)
			device, _ := h.enroll(t, email, h.makeLink(t, email, passkeyOrigin), passkeyOrigin)
			h.setSignCount(t, device, row.stored)
			device.count = row.presented
			begin, ceremony := beginPasskey(t, h.process, passkeyOrigin, "login", "{}")
			finish := finishPasskey(t, h.process, passkeyOrigin, "login", device.assertAt(t, begin.body), ceremony)
			want := int64(row.stored)
			if row.served {
				requirePasskeyStatus(t, finish, http.StatusOK, "")
				h.requireMember(t, passkeyCookie(t, finish, "dsession"), email, "limited")
				want = int64(row.presented)
			} else {
				requirePasskeyRefusal(t, finish, http.StatusUnauthorized, "PASSKEY_SIGN_COUNT")
			}
			if count := h.signCount(t, device); count != want {
				t.Fatalf("the stored counter is %d, want %d", count, want)
			}
		})
	}
}

func TestAPasskeyWithoutUserVerificationIsRefused(t *testing.T) {
	t.Parallel()
	t.Run("enrollment", func(t *testing.T) {
		h := newPasskeyHarness(t, "workspace.example")
		const email = "unverified@outside.example"
		h.createProject(t, "INVITED", passkeyAdmin)
		h.invite(t, "INVITED", email)
		link := h.makeLink(t, email, passkeyOrigin)
		begin, ceremony := beginPasskey(t, h.process, passkeyOrigin, "register", enrollmentBody(t, link))
		device := newVirtualAuthenticator(t, passkeyHost(passkeyOrigin), passkeyOrigin)
		device.verified = false
		requirePasskeyRefusal(t, finishPasskey(t, h.process, passkeyOrigin, "register", device.register(t, begin.body), ceremony),
			http.StatusBadRequest, "PASSKEY_REFUSED")
		h.requireNothingEnrolled(t, email, link)
	})

	t.Run("sign-in", func(t *testing.T) {
		h := newPasskeyHarness(t, "workspace.example")
		const email = "unverified-sign-in@outside.example"
		h.createProject(t, "INVITED", passkeyAdmin)
		h.invite(t, "INVITED", email)
		device, _ := h.enroll(t, email, h.makeLink(t, email, passkeyOrigin), passkeyOrigin)
		device.verified = false
		begin, ceremony := beginPasskey(t, h.process, passkeyOrigin, "login", "{}")
		requirePasskeyRefusal(t, finishPasskey(t, h.process, passkeyOrigin, "login", device.assert(t, begin.body), ceremony),
			http.StatusBadRequest, "PASSKEY_REFUSED")
		if count := h.signCount(t, device); count != 0 {
			t.Fatalf("the refused sign-in stored the counter %d, want the enrollment's 0", count)
		}
	})
}

// passkeyLinkPath is the admin's route that makes a link for email.
func passkeyLinkPath(email string) string {
	return "/api/v2/members/" + url.PathEscape(email) + "/passkey-links"
}

// credentials is the credential id of each passkey email holds.
func (h *passkeyHarness) credentials(t *testing.T, email string) [][]byte {
	t.Helper()
	return h.byteColumn(t, `select credential_id from passkeys where email = $1 order by created_at`, email)
}

// linkHashes is what each unused link row of email stores of its token.
func (h *passkeyHarness) linkHashes(t *testing.T, email string) [][]byte {
	t.Helper()
	return h.byteColumn(t, `select token_sha256 from passkey_links where email = $1 and used_at is null order by made_at`, email)
}

func (h *passkeyHarness) byteColumn(t *testing.T, query string, args ...any) [][]byte {
	t.Helper()
	rows, err := h.database.Pool.Query(testwait.Context(t), query, args...)
	if err != nil {
		t.Fatalf("read this process's database: %v", err)
	}
	var values [][]byte
	for rows.Next() {
		var value []byte
		if err := rows.Scan(&value); err != nil {
			t.Fatal(err)
		}
		values = append(values, value)
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("read this process's database: %v", err)
	}
	return values
}

// linkExpiry is when link's row lapses.
func (h *passkeyHarness) linkExpiry(t *testing.T, link passkeyLink) time.Time {
	t.Helper()
	_, raw := linkToken(t, link)
	digest := sha256.Sum256(raw)
	var expires time.Time
	if err := h.database.Pool.QueryRow(testwait.Context(t), `select expires_at from passkey_links where token_sha256 = $1`, digest[:]).Scan(&expires); err != nil {
		t.Fatalf("read when the link lapses: %v", err)
	}
	return expires
}

// databaseNow is the database's clock now, the clock every lapse is judged by.
func (h *passkeyHarness) databaseNow(t *testing.T) time.Time {
	t.Helper()
	var now time.Time
	if err := h.database.Pool.QueryRow(testwait.Context(t), `select clock_timestamp()`).Scan(&now); err != nil {
		t.Fatalf("read the database's clock: %v", err)
	}
	return now
}
