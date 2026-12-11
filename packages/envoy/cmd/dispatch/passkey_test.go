package main

import (
	"net/http"
	"slices"
	"testing"

	"github.com/sjawhar/envoy/internal/testwait"
)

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
