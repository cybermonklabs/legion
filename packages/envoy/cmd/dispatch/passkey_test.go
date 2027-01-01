package main

import (
	"bytes"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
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

const passkeyLinkLifetime = 7 * 24 * time.Hour

const elsewhereOrigin = "http://elsewhere.localhost"

func TestTheFirstPasskeySignInWritesARestrictedMember(t *testing.T) {
	t.Parallel()
	h := newPasskeyHarness(t)
	const email = "new@outside.example"
	h.createProject(t, "INVITED", passkeyAdmin)
	h.invite(t, "INVITED", email)
	if got := h.count(t, "people", email); got != 0 {
		t.Fatalf("the invited email already has %d people rows, want a new person", got)
	}
	link := h.makeLink(t, email, passkeyOrigin)
	_, session := h.enroll(t, email, link, passkeyOrigin)
	h.requireMember(t, session, email, "restricted")
	if columns := h.googleColumns(t, email); columns != (googlePeopleColumns{}) {
		t.Fatalf("the passkey sign-in wrote Google's people columns: %+v", columns)
	}
}

// Only somebody new becomes a restricted member: the first enrollment of a full member whom no
// admin registered is refused as PUT /api/v2/members/{email} refuses a restricted kind, and writes
// nothing.
func TestAFirstPasskeyEnrollmentRefusesAnExistingFullMember(t *testing.T) {
	t.Parallel()
	h := newPasskeyHarness(t)
	const email = "existing@outside.example"
	h.createProject(t, "INVITED", passkeyAdmin)
	h.invite(t, "INVITED", email)
	h.exec(t, `insert into people (email) values ($1)`, email)
	h.requireFirstEnrollmentRefused(t, email, "RESTRICTED_MEMBER_UNAVAILABLE")
}

// A passkey sign-in of a full member whom no admin registered is refused as their first enrollment
// is, and writes nothing. An outside person whose full registration an admin removed keeps a full
// row and their passkey, and a list still names them; their passkey signs them in again only once an
// admin registers them again.
func TestAPasskeySignInRefusesAFullMemberWhomNoAdminRegistered(t *testing.T) {
	t.Parallel()
	h := newPasskeyHarness(t)
	const email = "removed@outside.example"
	h.createProject(t, "INVITED", passkeyAdmin)
	h.invite(t, "INVITED", email)
	h.registerMember(t, email, "full")
	device, session := h.enroll(t, email, h.makeLink(t, email, passkeyOrigin), passkeyOrigin)
	h.requireMember(t, session, email, "full")
	h.write(t, http.MethodPatch, "/api/v2/people/"+url.PathEscape(email), map[string]any{"registration": nil}, http.StatusOK)
	h.requireSessionEnded(t, session)
	row := func() string {
		t.Helper()
		var text string
		if err := h.database.Pool.QueryRow(testwait.Context(t), `select member_kind || ' ' || (registered_at is null)::text || ' ' || p.xmin::text from people p where email = $1`,
			email).Scan(&text); err != nil {
			t.Fatalf("read %s's row: %v", email, err)
		}
		return text
	}
	before, generation := row(), h.generation(t, email)
	if !strings.HasPrefix(before, "full true ") {
		t.Fatalf("%s reads %q after the removal, want a full row with no registration", email, before)
	}
	begin, ceremony := beginPasskey(t, h.process, passkeyOrigin, "login", "{}")
	requirePasskeyRefusal(t, finishPasskey(t, h.process, passkeyOrigin, "login", device.assert(t, begin.body), ceremony),
		http.StatusConflict, "RESTRICTED_MEMBER_UNAVAILABLE")
	if after := row(); after != before {
		t.Errorf("the refused passkey sign-in wrote %s's row: %q, want %q as before", email, after, before)
	}
	if after := h.generation(t, email); after != generation {
		t.Errorf("the refused passkey sign-in moved %s's session generation from %d to %d", email, generation, after)
	}
	h.registerMember(t, email, "full")
	h.requireMember(t, h.login(t, device, passkeyOrigin), email, "full")
}

// A project's owner is a full member, so their first enrollment is refused as any full member's is
// whom no admin registered, before it reads what they own.
func TestAProjectOwnerCannotEnrollTheirFirstPasskey(t *testing.T) {
	t.Parallel()
	h := newPasskeyHarness(t)
	const email = "owner@outside.example"
	h.exec(t, `insert into people (email) values ($1)`, email)
	h.createProject(t, "INVITED", email)
	h.invite(t, "INVITED", email)
	h.requireFirstEnrollmentRefused(t, email, "RESTRICTED_MEMBER_UNAVAILABLE")
}

// requireFirstEnrollmentRefused makes a link for email, runs its enrollment, and requires the
// refusal 409 code, with the link unspent, no enrollment data, no event and email still full.
func (h *passkeyHarness) requireFirstEnrollmentRefused(t *testing.T, email, code string) {
	t.Helper()
	link := h.makeLink(t, email, passkeyOrigin)
	begin, ceremony := beginPasskey(t, h.process, passkeyOrigin, "register", enrollmentBody(t, link))
	device := newVirtualAuthenticator(t, passkeyHost(passkeyOrigin), passkeyOrigin)
	events := h.count(t, "events", "")
	answer := finishPasskey(t, h.process, passkeyOrigin, "register", device.register(t, begin.body), ceremony)
	requirePasskeyRefusal(t, answer, http.StatusConflict, code)
	if h.linkUsed(t, link) || h.count(t, "passkeys", email) != 0 ||
		h.handles(t, email) != 0 || h.count(t, "user_sessions", email) != 0 ||
		h.count(t, "events", "") != events {
		t.Fatal("the refused enrollment spent the link or wrote enrollment data")
	}
	var kind string
	var registered bool
	if err := h.database.Pool.QueryRow(t.Context(), `select member_kind, registered_at is not null from people where email = $1`, email).Scan(&kind, &registered); err != nil || kind != "full" || registered {
		t.Fatalf("the refused enrollment left the member kind %q, registered %t (error %v), want full and unregistered as before", kind, registered, err)
	}
}

func TestAPasskeyKeepsTheKindAnAdminSet(t *testing.T) {
	t.Parallel()
	h := newPasskeyHarness(t)
	const email = "known@outside.example"
	h.createProject(t, "INVITED", passkeyAdmin)
	h.invite(t, "INVITED", email)
	device, enrolled := h.enroll(t, email, h.makeLink(t, email, passkeyOrigin), passkeyOrigin)
	h.requireMember(t, enrolled, email, "restricted")
	h.registerMember(t, email, "full")
	h.requireMember(t, h.login(t, device, passkeyOrigin), email, "full")
	_, reenrolled := h.enroll(t, email, h.makeLink(t, email, passkeyOrigin), passkeyOrigin)
	h.requireMember(t, reenrolled, email, "full")
}

func TestAPasskeyLinkEnrollsTheInvitedEmail(t *testing.T) {
	t.Parallel()
	t.Run("listed", func(t *testing.T) {
		h := newPasskeyHarness(t)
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
		h.requireMember(t, session, email, "restricted")

		later := h.makeLink(t, email, passkeyOrigin)
		ceremonies, handles := h.count(t, "passkey_ceremonies", ""), h.handles(t, "")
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
		if h.count(t, "passkey_ceremonies", "") != ceremonies || h.handles(t, "") != handles || h.linkUsed(t, later) {
			t.Fatal("the enrollment's begin wrote a ceremony, a passkey handle or the link's use")
		}
	})

	t.Run("a_member_row_alone_does_not_invite", func(t *testing.T) {
		h := newPasskeyHarness(t)
		const email = "known@outside.example"
		h.exec(t, `insert into people (email) values ($1)`, email)
		answer := passkeyRequest(t, h.process, passkeyOrigin, http.MethodPatch, personPath(email), passkeyLinkBody, h.admin, "", uuid.NewString())
		requirePasskeyStatus(t, answer, http.StatusConflict, "PASSKEY_LINK_NOT_INVITED")
	})

	t.Run("a_link_made_at_a_served_address_uses_the_canonical_address", func(t *testing.T) {
		h := newPasskeyHarness(t)
		const email = "canonical@outside.example"
		h.createProject(t, "INVITED", passkeyAdmin)
		h.invite(t, "INVITED", email)
		_, session := h.enroll(t, email, h.makeLink(t, email, passkeyServedOrigin), passkeyOrigin)
		h.requireMember(t, session, email, "restricted")
	})

	t.Run("signs_in_again_with_the_passkey", func(t *testing.T) {
		h := newPasskeyHarness(t)
		const email = "again@outside.example"
		h.createProject(t, "INVITED", passkeyAdmin)
		h.invite(t, "INVITED", email)
		device, enrolled := h.enroll(t, email, h.makeLink(t, email, passkeyOrigin), passkeyOrigin)
		session := h.login(t, device, passkeyOrigin)
		h.requireMember(t, session, email, "restricted")
		h.requireMember(t, enrolled, email, "restricted")
		var used bool
		if err := h.database.Pool.QueryRow(testwait.Context(t), `select last_used_at is not null from passkeys where credential_id = $1`,
			device.id).Scan(&used); err != nil || !used || h.signCount(t, device) != int64(device.count) {
			t.Fatalf("the sign-in recorded its use=%t and counter %d, want its use and %d (%v)", used, h.signCount(t, device), device.count, err)
		}
	})
}

func TestAPasskeyLinkWorksOnce(t *testing.T) {
	t.Parallel()
	h := newPasskeyHarness(t)
	const email = "once@outside.example"
	h.createProject(t, "INVITED", passkeyAdmin)
	h.invite(t, "INVITED", email)
	link := h.makeLink(t, email, passkeyOrigin)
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
	h.requireMember(t, session, email, "restricted")
}

func TestAPasskeyLinkLapsesAfterSevenDays(t *testing.T) {
	t.Parallel()
	t.Run("a_second_short_of_seven_days_enrolls", func(t *testing.T) {
		h := newPasskeyHarness(t)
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
				h.requireMember(t, passkeyCookie(t, finish, "dsession"), email, "restricted")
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
		h := newPasskeyHarness(t)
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
		h := newPasskeyHarness(t)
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
	h := newPasskeyHarness(t)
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
	h.requireMember(t, session, email, "restricted")
	_, othersSession := h.enroll(t, other, othersLink, passkeyOrigin)
	h.requireMember(t, othersSession, other, "restricted")
}

func TestAPasskeyLinkStopsOnceTheEmailIsNoLongerInvited(t *testing.T) {
	t.Parallel()
	for _, invitation := range passkeyInvitations() {
		t.Run(invitation.name, func(t *testing.T) {
			t.Run("before_the_begin", func(t *testing.T) {
				h := newPasskeyHarness(t)
				const email = "withdrawn@outside.example"
				invitation.invite(t, h, email)
				link := h.makeLink(t, email, passkeyOrigin)
				invitation.withdraw(t, h, email)
				requirePasskeyRefusal(t, passkeyRequest(t, h.process, passkeyOrigin, http.MethodPost, "/auth/passkey/register/begin",
					enrollmentBody(t, link), nil, "", ""), http.StatusForbidden, "INVITATION_NOT_LISTED")
				h.requireNothingEnrolled(t, email, link)
			})
			t.Run("between_the_begin_and_the_finish", func(t *testing.T) {
				h := newPasskeyHarness(t)
				const email = "withdrawn@outside.example"
				invitation.invite(t, h, email)
				link := h.makeLink(t, email, passkeyOrigin)
				begin, ceremony := beginPasskey(t, h.process, passkeyOrigin, "register", enrollmentBody(t, link))
				invitation.withdraw(t, h, email)
				device := newVirtualAuthenticator(t, passkeyHost(passkeyOrigin), passkeyOrigin)
				answer := device.register(t, begin.body)
				requirePasskeyRefusal(t, finishPasskey(t, h.process, passkeyOrigin, "register", answer, ceremony),
					http.StatusForbidden, "INVITATION_NOT_LISTED")
				h.requireNothingEnrolled(t, email, link)
				requirePasskeyRefusal(t, finishPasskey(t, h.process, passkeyOrigin, "register", answer, ceremony),
					http.StatusBadRequest, "CEREMONY_EXPIRED")
				h.requireNothingEnrolled(t, email, link)
			})
			t.Run("relisting_does_not_restore_a_link_or_a_started_enrollment", func(t *testing.T) {
				h := newPasskeyHarness(t)
				const email = "relisted@outside.example"
				invitation.invite(t, h, email)
				link := h.makeLink(t, email, passkeyOrigin)
				begin, ceremony := beginPasskey(t, h.process, passkeyOrigin, "register", enrollmentBody(t, link))
				invitation.withdraw(t, h, email)
				h.createProject(t, "OTHER", passkeyAdmin)
				h.invite(t, "OTHER", email)
				t.Run("begin", func(t *testing.T) {
					answer := passkeyRequest(t, h.process, passkeyOrigin, http.MethodPost, "/auth/passkey/register/begin",
						enrollmentBody(t, link), nil, "", "")
					requirePasskeyRefusal(t, answer, http.StatusForbidden, "INVITATION_NOT_LISTED")
				})
				t.Run("finish", func(t *testing.T) {
					device := newVirtualAuthenticator(t, passkeyHost(passkeyOrigin), passkeyOrigin)
					answer := finishPasskey(t, h.process, passkeyOrigin, "register", device.register(t, begin.body), ceremony)
					requirePasskeyRefusal(t, answer, http.StatusForbidden, "INVITATION_NOT_LISTED")
				})
				h.requireNothingEnrolled(t, email, link)
				if rows := h.count(t, "people", email); rows != 0 {
					t.Fatalf("the rejected link left %d people rows", rows)
				}
				_, session := h.enroll(t, email, h.makeLink(t, email, passkeyOrigin), passkeyOrigin)
				h.requireMember(t, session, email, "restricted")
			})
			t.Run("a_second_listing_keeps_the_link_usable", func(t *testing.T) {
				h := newPasskeyHarness(t)
				const email = "listed-twice@outside.example"
				invitation.invite(t, h, email)
				link := h.makeLink(t, email, passkeyOrigin)
				h.createProject(t, "OTHER", passkeyAdmin)
				h.invite(t, "OTHER", email)
				invitation.withdraw(t, h, email)
				_, session := h.enroll(t, email, link, passkeyOrigin)
				h.requireMember(t, session, email, "restricted")
			})
		})
	}
}

func TestOnlyAnAdminMakesAPasskeyLink(t *testing.T) {
	t.Parallel()
	broker := ciphertokentest.NewStubBroker(t)
	agent := ciphertokentest.NewCaller(t)
	h := newPasskeyHarnessWith(t, map[string]string{
		"DISPATCH_AGENT_SECRETS_URL":                broker.Server.URL,
		"DISPATCH_AGENT_SECRETS_ACCOUNT_TOKEN_FILE": writeFile(t, "broker-account-token", "the dispatch account's projected token\n"),
	})
	const email = "invited@outside.example"
	h.createProject(t, "INVITED", passkeyAdmin)
	h.invite(t, "INVITED", email)
	const scoped = "a-broker-token-of-the-admin-for-INVITED"
	broker.Says(scoped, ciphertoken.Introspection{
		Active: true, Session: "passkey-admin-agent", Person: passkeyAdmin, ProjectScope: ciphertoken.ProjectScopeNamed,
		Projects: []string{"INVITED"}, Scope: "dispatch.write", ExpiresAt: time.Now().Add(time.Hour).Unix(),
		ClientID: ciphertoken.ExchangeClientID, Thumbprint: agent.JKT(),
		ValidFor: new(int64(5)),
	})
	refused := append(h.refusedAdminCallers(t, "INVITED"), passkeyRefusedCaller{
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
			answer := caller.send(t, http.MethodPatch, personPath(email))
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
	h.makeLink(t, email, passkeyOrigin)
	if links := h.count(t, "passkey_links", email); links != 1 {
		t.Fatalf("the administrator's mint wrote %d rows, want one", links)
	}
}

func TestAPasskeyLinkIsNotYetAvailable(t *testing.T) {
	t.Parallel()
	h := newPasskeyHarnessWith(t, map[string]string{"DISPATCH_TEST_PASSKEY_LINKS_AVAILABLE": ""})
	const email = "listed@outside.example"
	h.createProject(t, "INVITED", passkeyAdmin)
	h.invite(t, "INVITED", email)
	malformed := passkeyRequest(t, h.process, passkeyOrigin, http.MethodPatch, personPath(email), passkeyLinkBody, h.admin, "", "not a key")
	requirePasskeyStatus(t, malformed, http.StatusBadRequest, "KEY_INVALID")
	before := h.count(t, "events", "")
	key := uuid.NewString()
	answer := passkeyRequest(t, h.process, passkeyOrigin, http.MethodPatch, personPath(email), passkeyLinkBody, h.admin, "", key)
	links, events := h.count(t, "passkey_links", email), h.count(t, "events", "")
	var claimed int
	if err := h.database.Pool.QueryRow(t.Context(), `select count(*) from request_keys where idempotency_key = $1`, key).Scan(&claimed); err != nil {
		t.Fatal(err)
	}
	if answer.status != http.StatusConflict || answer.code() != "RESTRICTED_MEMBER_UNAVAILABLE" ||
		links != 0 || events != before || claimed != 0 {
		t.Fatalf("mint answered %d %s and left %d links, %d events and %d request keys; want 409 RESTRICTED_MEMBER_UNAVAILABLE and no rows",
			answer.status, answer.code(), links, events-before, claimed)
	}
	keysBefore := h.count(t, "request_keys", "")
	invocation := uuid.NewString()
	header := http.Header{}
	header.Set("Idempotency-Key", uuid.NewString())
	header.Set("Dispatch-Invocation-Id", invocation)
	header.Set("Dispatch-Invocation-Digest", strings.Repeat("7", 64))
	stepped := passkeyRequestWith(t, h.process, passkeyOrigin, http.MethodPatch, personPath(email), passkeyLinkBody, h.admin, header)
	var bound int
	if err := h.database.Pool.QueryRow(t.Context(), `select count(*) from request_invocations where invocation_id = $1`, invocation).Scan(&bound); err != nil {
		t.Fatal(err)
	}
	if keys := h.count(t, "request_keys", ""); stepped.status != http.StatusConflict || stepped.code() != "RESTRICTED_MEMBER_UNAVAILABLE" || bound != 0 || keys != keysBefore {
		t.Fatalf("the mint as an invocation's step answered %d %s and left %d invocations and %d new request keys; want 409 RESTRICTED_MEMBER_UNAVAILABLE and none",
			stepped.status, stepped.code(), bound, keys-keysBefore)
	}
	// passkeys null is no link, so it runs while links are not yet available, under its request key.
	deleteKey := uuid.NewString()
	deleted := passkeyRequest(t, h.process, passkeyOrigin, http.MethodPatch, personPath(email), passkeysEndBody, h.admin, "", deleteKey)
	if err := h.database.Pool.QueryRow(t.Context(), `select count(*) from request_keys where idempotency_key = $1`, deleteKey).Scan(&claimed); err != nil {
		t.Fatal(err)
	}
	if deleted.status != http.StatusOK || claimed != 1 {
		t.Fatalf("passkeys null while links are not yet available answered %s and kept %d request keys; want 200 and its key", deleted, claimed)
	}
	repeated := passkeyRequest(t, h.process, passkeyOrigin, http.MethodPatch, personPath(email), passkeysEndBody, h.admin, "", deleteKey)
	requirePasskeyStatus(t, repeated, http.StatusConflict, "KEY_COMMITTED")
}

func TestNoPasskeyLinkForAnUninvitedEmail(t *testing.T) {
	t.Parallel()
	h := newPasskeyHarness(t)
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
			answer := passkeyRequest(t, h.process, passkeyOrigin, http.MethodPatch, personPath(email), passkeyLinkBody, h.admin, "", uuid.NewString())
			requirePasskeyStatus(t, answer, http.StatusConflict, "PASSKEY_LINK_NOT_INVITED")
			if links := h.count(t, "passkey_links", email); links != 0 || strings.Contains(string(answer.body), "/enroll") {
				t.Fatalf("the refusal %s wrote %d links, want no link", answer, links)
			}
		})
	}
}

// A passkey link follows the invitation Google's invited sign-in reads (access.Invited): a member of
// a group that a project's list names, and an email an admin registered, each get a link, and the
// owner of a project whom no list names gets none, since owning a project is no invitation.
func TestAPasskeyLinkFollowsTheSignInInvitation(t *testing.T) {
	t.Parallel()
	h := newPasskeyHarness(t)
	h.createProject(t, "INVITED", passkeyAdmin)
	const grouped, registered, owner = "grouped@outside.example", "registered@outside.example", "owner@outside.example"
	h.exec(t, `insert into access_groups (name, owner) values ('crew', $1)`, passkeyAdmin)
	h.exec(t, `insert into access_group_members (group_name, person) values ('crew', $1)`, grouped)
	h.exec(t, `insert into project_access (project_key, principal_kind, principal, added_by)
		values ('INVITED', 'group', 'crew', jsonb_build_object('kind', 'user', 'id', $1::text))`, passkeyAdmin)
	h.registerMember(t, registered, "full")
	h.exec(t, `insert into projects (key, name, default_assignee) values ('OWNED', 'Owned', $1)`, owner)
	for _, email := range []string{grouped, registered} {
		t.Run(email, func(t *testing.T) {
			h.makeLink(t, email, passkeyOrigin)
			if links := h.unusedLinks(t, email); links != 1 {
				t.Fatalf("%s holds %d unused links, want the one made", email, links)
			}
		})
	}
	t.Run("an_owner_no_list_names", func(t *testing.T) {
		answer := passkeyRequest(t, h.process, passkeyOrigin, http.MethodPatch, personPath(owner), passkeyLinkBody, h.admin, "", uuid.NewString())
		requirePasskeyStatus(t, answer, http.StatusConflict, "PASSKEY_LINK_NOT_INVITED")
		if links := h.count(t, "passkey_links", owner); links != 0 {
			t.Fatalf("the refusal %s wrote %d links, want none", answer, links)
		}
	})
}

func TestAPasskeyLinkIsStoredOnlyAsItsHash(t *testing.T) {
	t.Parallel()
	h := newPasskeyHarness(t)
	const email = "hashed@outside.example"
	h.createProject(t, "INVITED", passkeyAdmin)
	h.invite(t, "INVITED", email)
	h.exec(t, `insert into people (email) values ($1)`, email)
	link := h.makeLink(t, email, passkeyOrigin)
	token, raw := linkToken(t, link)

	t.Run("the_row_holds_the_sha256_of_the_32_decoded_bytes", func(t *testing.T) {
		digest := sha256.Sum256(raw)
		if stored := h.linkHashes(t, email); len(stored) != 1 || !bytes.Equal(stored[0], digest[:]) {
			t.Fatalf("the email's link rows hold %x, want the SHA-256 %x of the token's 32 bytes alone", stored, digest)
		}
	})

	t.Run("no_row_of_request_keys_passkey_links_or_events_holds_the_token", func(t *testing.T) {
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
		h := newPasskeyHarness(t)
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
		h := newPasskeyHarness(t)
		device := enrolled(t, h, "same-answer@outside.example")
		begin, ceremony := beginPasskey(t, h.process, passkeyOrigin, "login", "{}")
		answer := device.assert(t, begin.body)
		requirePasskeyStatus(t, finishPasskey(t, h.process, passkeyOrigin, "login", answer, ceremony), http.StatusOK, "")
		requirePasskeyRefusal(t, finishPasskey(t, h.process, passkeyOrigin, "login", answer, ceremony), http.StatusBadRequest, "CEREMONY_EXPIRED")
	})

	t.Run("sign-in_second_answer_to_one_begin", func(t *testing.T) {
		h := newPasskeyHarness(t)
		device := enrolled(t, h, "second-answer@outside.example")
		begin, ceremony := beginPasskey(t, h.process, passkeyOrigin, "login", "{}")
		first, second := device.assert(t, begin.body), device.assert(t, begin.body)
		requirePasskeyStatus(t, finishPasskey(t, h.process, passkeyOrigin, "login", first, ceremony), http.StatusOK, "")
		requirePasskeyRefusal(t, finishPasskey(t, h.process, passkeyOrigin, "login", second, ceremony), http.StatusBadRequest, "CEREMONY_EXPIRED")
		if count := h.signCount(t, device); count != 1 {
			t.Fatalf("the stored counter is %d after the second answer was refused, want the first answer's 1", count)
		}
	})

	t.Run("a_begin_on_one_process_finishes_on_another", func(t *testing.T) {
		dispatchSlots.reserve(t, 2)
		h := newPasskeyHarness(t)
		other := startPasskeyProcess(t, h.database, h.issuer, "example.com", nil)
		const email = "two-processes@outside.example"
		h.createProject(t, "INVITED", passkeyAdmin)
		h.invite(t, "INVITED", email)
		link := h.makeLink(t, email, passkeyOrigin)
		begin, ceremony := beginPasskey(t, h.process, passkeyOrigin, "register", enrollmentBody(t, link))
		device := newVirtualAuthenticator(t, passkeyHost(passkeyOrigin), passkeyOrigin)
		answer := device.register(t, begin.body)
		finished := finishPasskey(t, other, passkeyOrigin, "register", answer, ceremony)
		requirePasskeyStatus(t, finished, http.StatusOK, "")
		h.requireMember(t, passkeyCookie(t, finished, "dsession"), email, "restricted")
		requirePasskeyRefusal(t, finishPasskey(t, h.process, passkeyOrigin, "register", answer, ceremony), http.StatusBadRequest, "CEREMONY_EXPIRED")

		begin, ceremony = beginPasskey(t, other, passkeyOrigin, "login", "{}")
		answer = device.assert(t, begin.body)
		finished = finishPasskey(t, h.process, passkeyOrigin, "login", answer, ceremony)
		requirePasskeyStatus(t, finished, http.StatusOK, "")
		h.requireMember(t, passkeyCookie(t, finished, "dsession"), email, "restricted")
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
		{name: "enrollment_from_another_origin", rpID: passkeyHost(passkeyOrigin), origin: elsewhereOrigin},
		{name: "enrollment_for_another_relying_party", rpID: passkeyHost(elsewhereOrigin), origin: passkeyOrigin},
	} {
		t.Run(row.name, func(t *testing.T) {
			h := newPasskeyHarness(t)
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
		h := newPasskeyHarness(t)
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
		h := newPasskeyHarness(t)
		const email = "served@outside.example"
		link := invited(t, h, email)
		begin, _ := beginPasskey(t, h.process, passkeyServedOrigin, "login", "{}")
		if options := readCeremonyOptions(t, begin.body); options.PublicKey.RPID != passkeyHost(passkeyServedOrigin) {
			t.Fatalf("the served address's login begin answered %s, want the relying party %s", begin.body, passkeyHost(passkeyServedOrigin))
		}
		device, _ := h.enroll(t, email, link, passkeyServedOrigin)
		h.requireMember(t, h.login(t, device, passkeyServedOrigin), email, "restricted")
	})

	t.Run("a_passkey_enrolled_at_the_canonical_address_is_refused_at_a_served_address", func(t *testing.T) {
		h := newPasskeyHarness(t)
		const email = "canonical-only@outside.example"
		device, _ := h.enroll(t, email, invited(t, h, email), passkeyOrigin)
		device.origin = passkeyServedOrigin
		begin, ceremony := beginPasskey(t, h.process, passkeyServedOrigin, "login", "{}")
		requirePasskeyRefusal(t, finishPasskey(t, h.process, passkeyServedOrigin, "login", device.assert(t, begin.body), ceremony),
			http.StatusBadRequest, "PASSKEY_REFUSED")
	})

	t.Run("a_former_address_answers_404", func(t *testing.T) {
		const former = "http://former.localhost"
		h := newPasskeyHarnessWith(t, map[string]string{"DISPATCH_FORMER_ORIGINS": former})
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
	h := newPasskeyHarness(t)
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
				h.requireMember(t, passkeyCookie(t, finish, "dsession"), email, "restricted")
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
		h := newPasskeyHarness(t)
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
		device.verified = true
		requirePasskeyRefusal(t, finishPasskey(t, h.process, passkeyOrigin, "register", device.register(t, begin.body), ceremony),
			http.StatusBadRequest, "CEREMONY_EXPIRED")
		h.requireNothingEnrolled(t, email, link)
		_, session := h.enroll(t, email, link, passkeyOrigin)
		h.requireMember(t, session, email, "restricted")
	})

	t.Run("sign-in", func(t *testing.T) {
		h := newPasskeyHarness(t)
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

// personPath is PATCH /api/v2/people/{email}, which takes one change in each request:
// passkeyLinkBody makes the email's enrollment link, and passkeysEndBody deletes its passkeys.
func personPath(email string) string {
	return "/api/v2/people/" + url.PathEscape(email)
}

const (
	passkeyLinkBody = `{"passkey_link":{}}`
	passkeysEndBody = `{"passkeys":null}`
)

func (h *passkeyHarness) credentials(t *testing.T, email string) [][]byte {
	t.Helper()
	return h.byteColumn(t, `select credential_id from passkeys where email = $1 order by created_at`, email)
}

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

func (h *passkeyHarness) databaseNow(t *testing.T) time.Time {
	t.Helper()
	var now time.Time
	if err := h.database.Pool.QueryRow(testwait.Context(t), `select clock_timestamp()`).Scan(&now); err != nil {
		t.Fatalf("read the database's clock: %v", err)
	}
	return now
}
