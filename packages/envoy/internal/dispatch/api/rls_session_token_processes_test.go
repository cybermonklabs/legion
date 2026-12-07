package api

// rls_session_token_processes_test.go holds the token list and listed reach a session's
// broker-issued tokens record (recordSessionToken, session_token_projects,
// session_reached_projects): the token that expires last decides the list, whichever Dispatch
// process each request reaches and in whatever order, so a request still made under an older token
// puts no older list back, even where the process it reaches remembers nothing of the session or
// remembers a list another process has replaced since. A token whose introspection answer names no
// expiry records no list and changes none, and still ties its session to its person and records
// its listed private projects as reached. An approve-only token records no reach and no list and
// changes none, and still ties its session to its person. Each private project any
// non-approve-only token lists is recorded as one the session reached and stays so, whether or not
// that token's list is the one recorded (T6, T7), and a project that was public when first listed
// and later became private is skipped while the process keeps its reach memory and recorded as
// reached from the session's next token once the access change forgets that memory (T8).

import (
	"context"
	"net/http"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/ciphertoken/ciphertokentest"
	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

// The sessions T4's tokens that name no expiry prove beside writesTokenListed. No listener lists
// either.
const (
	// tokenUndatedMember is a session whose only token acts for rlsMember, who sees rlsHush.
	tokenUndatedMember = "ses_token_undated_member"
	// tokenUndatedLimited is a session whose only token acts for rlsListed, a limited member
	// whom rlsOpen's list does not name.
	tokenUndatedLimited = "ses_token_undated_limited"
)

// latestTokenWorld is a row's world: the people of rls_world_test.go, rlsOpen, public, and
// rlsHush, private, whose list names rlsMember, a full member, so he sees both; servers, each one
// Dispatch process, on one database and asking one stub broker; and the caller whose key every
// token is bound to. The listener's answer lists no session the rows name, so a session's
// recorded token list decides which private projects it sees.
type latestTokenWorld struct {
	servers []*writesWorld
	broker  *ciphertokentest.StubBroker
	caller  *brokerCaller
}

// newLatestTokenWorld builds the world with processes servers, the first of which made the
// projects and their issues. The sessions the rows name have acted in rlsOpen, so rlsOwner, the
// rows' writer, sees each of them (placeSessions): a write naming a session its writer cannot see
// is refused nothing (TestAWriteJudgedWhenItIsSentIsRefusedNothing). A pair in a public project
// decides nothing the rows judge: the session's sight does not read session_projects
// (access.SessionSeesProjectClause), and the content rule is bounded by the reach of rlsHush.
func newLatestTokenWorld(t *testing.T, processes int) *latestTokenWorld {
	t.Helper()
	database := storetest.Open(t)
	seedRLSPeople(t, database)
	broker := ciphertokentest.NewStubBroker(t)
	first := newWritesServer(t, database, rlsServerConfig{broker: broker}, rlsOpen, rlsHush)
	placeSessions(t, database, rlsOpen, writesTokenListed, tokenUndatedMember, tokenUndatedLimited)
	makeRLSPrivate(t, database, first.deps.Events, rlsHush)
	listOnProject(t, database, rlsHush, "person", rlsMember)
	first.awaitWork(t)
	world := &latestTokenWorld{servers: []*writesWorld{first}, broker: broker, caller: newBrokerCaller(t)}
	for range processes - 1 {
		other := newWritesServer(t, database, rlsServerConfig{broker: broker})
		other.issue = first.issue
		world.servers = append(world.servers, other)
	}
	return world
}

// says has the broker answer token as a token of person's own naming session and listing
// projects, bound to the world's caller, that expires life from now, or, where life is 0, whose
// answer names no expiry.
func (w *latestTokenWorld) says(token, session, person string, life time.Duration, projects ...string) string {
	answer := personScopedTokenAnswer(w.caller.jkt)
	answer.Session, answer.Person, answer.Projects = session, person, projects
	answer.ExpiresAt = 0
	if life != 0 {
		answer.ExpiresAt = time.Now().Add(life).Unix()
	}
	w.broker.Says(token, answer)
	return token
}

// bobsTokens are rlsMember's two live tokens of writesTokenListed: older, which lists rlsHush and
// expires in half an hour, and its renewal, which lists rlsOpen alone and expires in an hour.
func (w *latestTokenWorld) bobsTokens() (older, renewal string) {
	return w.says("a-broker-token-of-bobs-listing-hush", writesTokenListed, rlsMember, 30*time.Minute, rlsHush),
		w.says("a-broker-token-of-bobs-listing-open", writesTokenListed, rlsMember, time.Hour, rlsOpen)
}

// listed is the list session_token_projects holds for session, or "no row" where it holds none.
func (w *latestTokenWorld) listed(t *testing.T, session string) string {
	t.Helper()
	return w.servers[0].text(t, `select coalesce((select projects::text from session_token_projects where session_id = $1), 'no row')`, session)
}

// reached is the comma-separated sorted keys session_reached_projects holds for session, or ""
// where it holds none.
func (w *latestTokenWorld) reached(t *testing.T, session string) string {
	t.Helper()
	return w.servers[0].text(t, `select coalesce(string_agg(project_key, ',' order by project_key), '') from session_reached_projects where session_id = $1`, session)
}

// requireListed fails t unless session_token_projects holds want for writesTokenListed once the
// requests after names were made.
func (w *latestTokenWorld) requireListed(t *testing.T, after, want string) {
	t.Helper()
	if listed := w.listed(t, writesTokenListed); listed != want {
		t.Errorf("after %s, session_token_projects holds %s for %s, want %s", after, listed, writesTokenListed, want)
	}
}

// requireReachedHush fails t unless session_reached_projects holds rlsHush alone for
// writesTokenListed once the requests after names were made, and unless access.SessionContentClause
// then refuses writesTokenListed's agent view to an open viewer who does not see rlsHush and allows
// it to one who does, once the deployment's pairs are filled and the listener lists the session
// with rlsOpen alone.
func (w *latestTokenWorld) requireReachedHush(t *testing.T, after string) {
	t.Helper()
	a := w.servers[0]
	if reached := w.reached(t, writesTokenListed); reached != rlsHush {
		t.Errorf("after %s, session_reached_projects holds %q for %s, want %s", after, reached, writesTokenListed, rlsHush)
	}
	// The listener now lists the session's credential as the renewal's, and the deployment's
	// pairs are filled, so the content rule's listed arm would relay the session to every open
	// viewer that sees rlsOpen: only the reach of rlsHush bounds it.
	if _, err := a.database.Pool.Exec(context.Background(), `insert into session_projects_filled default values`); err != nil {
		t.Fatalf("mark the deployment's pairs filled: %v", err)
	}
	if _, err := a.database.Pool.Exec(context.Background(), `
		insert into route_roster (answered, sessions, sent_at, expires_at)
		values (true, jsonb_build_array(jsonb_build_object('session_id', $1::text, 'projects', jsonb_build_array($2::text))), now(), now() + interval '1 hour')
		on conflict (id) do update set answered = excluded.answered, sessions = excluded.sessions, sent_at = excluded.sent_at, expires_at = excluded.expires_at
	`, writesTokenListed, rlsOpen); err != nil {
		t.Fatalf("store the listener's answer listing %s with [%s]: %v", writesTokenListed, rlsOpen, err)
	}
	for _, viewer := range []struct {
		name, sees string
		relayed    bool
	}{
		{name: "an open viewer who does not see " + rlsHush, sees: `["` + rlsOpen + `"]`},
		{name: "an open viewer who sees " + rlsHush + " (the control)", sees: `["` + rlsOpen + `", "` + rlsHush + `"]`, relayed: true},
	} {
		var relayed bool
		if err := a.database.Pool.QueryRow(context.Background(), `select `+access.SessionContentClause("$2::text", "$1"),
			`{"person": "`+rlsOwner+`", "sees": `+viewer.sees+`, "open": true, "all": false, "private": true}`, writesTokenListed,
		).Scan(&relayed); err != nil {
			t.Fatalf("ask the content rule of %s for %s: %v", writesTokenListed, viewer.name, err)
		}
		if relayed != viewer.relayed {
			t.Errorf("the content rule relays %s to %s: %t, want %t", writesTokenListed, viewer.name, relayed, viewer.relayed)
		}
	}
}

// TestTheRecordedTokenListIsTheLatestExpiringTokens: rlsMember's session writesTokenListed holds
// two live tokens, an older one that lists rlsHush and expires first, and its renewal, which
// lists rlsOpen alone. The listener's answer does not list the session, so its recorded list
// decides, and after the renewal's request the session sees no private project: a route of
// rlsHush's issue to it is refused, with nothing written, however the older token's requests fall
// around the renewal's and whichever process they reach (T1, T2), while in one process the older
// token alone records its list and the renewal then replaces it (T3). A token whose answer names
// no expiry records no list, beside a later token's list or for a session with no other, and
// still ties its session to its person, which bounds what the session is shown, and records its
// listed private projects as reached (T4). An approve-only token of the session, which carries no
// list and outlives the renewal, records no reach and no list and changes nothing (T5). The older
// token's rlsHush stays a project the session reached once the renewal drops it, so the session's
// transcript is relayed to no viewer that does not see rlsHush (T6), and the same holds when the
// renewal arrives first in one server and the older token arrives after it, leaving the recorded
// list rlsOpen while still recording rlsHush as reached (T7). A project that was public when a
// session's token first listed it and later became private is skipped while the process keeps its
// reach memory (the control: another request under the same token records nothing), and is
// recorded as reached from the session's next token once the access change forgets that memory
// (T8).
func TestTheRecordedTokenListIsTheLatestExpiringTokens(t *testing.T) {
	t.Parallel()
	hush, open := "{"+rlsHush+"}", "{"+rlsOpen+"}"
	t.Run("T1_two_processes_keep_the_renewals_list", func(t *testing.T) {
		t.Parallel()
		// Two processes of one deployment share the database and the broker. The renewal reaches
		// process A, then a request still under the older token reaches process B, which has
		// recorded nothing of the session, and then the renewal reaches process A again, which
		// remembers recording it.
		w := newLatestTokenWorld(t, 2)
		a, b := w.servers[0], w.servers[1]
		older, renewal := w.bobsTokens()
		a.whoamiUnder(t, w.caller, renewal)
		b.whoamiUnder(t, w.caller, older)
		a.whoamiUnder(t, w.caller, renewal)
		w.requireListed(t, "the renewal listing "+rlsOpen+" reached A, the older token listing "+rlsHush+
			" reached B and the renewal reached A again", open)
		a.requireRefused(t, a.writeOf(t, writeRoute), writesTokenListed, rlsHush)
	})
	t.Run("T2_an_older_tokens_request_changes_nothing", func(t *testing.T) {
		t.Parallel()
		// The renewal is recorded, and the older token's request comes last: in the process that
		// recorded the renewal, and in another process, which remembers nothing of the session.
		for _, arm := range []struct {
			name      string
			processes int
		}{
			{name: "in_the_renewals_process", processes: 1},
			{name: "in_another_process", processes: 2},
		} {
			t.Run(arm.name, func(t *testing.T) {
				w := newLatestTokenWorld(t, arm.processes)
				first, last := w.servers[0], w.servers[arm.processes-1]
				older, renewal := w.bobsTokens()
				first.whoamiUnder(t, w.caller, renewal)
				last.whoamiUnder(t, w.caller, older)
				w.requireListed(t, "the renewal listing "+rlsOpen+" and then the older token listing "+rlsHush+" "+arm.name, open)
				first.requireRefused(t, first.writeOf(t, writeRoute), writesTokenListed, rlsHush)
			})
		}
	})
	t.Run("T3_one_process_takes_the_later_token", func(t *testing.T) {
		t.Parallel()
		w := newLatestTokenWorld(t, 1)
		a := w.servers[0]
		older, renewal := w.bobsTokens()
		a.whoamiUnder(t, w.caller, older)
		w.requireListed(t, "the older token's request alone", hush)
		a.whoamiUnder(t, w.caller, renewal)
		w.requireListed(t, "the older token's request and then the renewal's", open)
		a.whoamiUnder(t, w.caller, older)
		w.requireListed(t, "the older token's request, the renewal's and the older token's again", open)
		a.requireRefused(t, a.writeOf(t, writeRoute), writesTokenListed, rlsHush)
	})
	t.Run("T4_a_token_with_no_expiry_records_nothing", func(t *testing.T) {
		t.Parallel()
		w := newLatestTokenWorld(t, 1)
		a := w.servers[0]
		route := a.writeOf(t, writeRoute)
		// (a) After the renewal is recorded, a token whose answer names no expiry and lists rlsHush
		// leaves the renewal's list.
		_, renewal := w.bobsTokens()
		a.whoamiUnder(t, w.caller, renewal)
		a.whoamiUnder(t, w.caller, w.says("a-broker-token-of-bobs-naming-no-expiry", writesTokenListed, rlsMember, 0, rlsHush))
		w.requireListed(t, "the renewal listing "+rlsOpen+" and then a token naming no expiry listing "+rlsHush, open)
		a.requireRefused(t, route, writesTokenListed, rlsHush)
		// (b) A session whose only token names no expiry has no recorded list, though that token
		// lists rlsHush and its person sees rlsHush: it is shown the public projects alone.
		a.whoamiUnder(t, w.caller, w.says("a-broker-token-of-bobs-other-session-naming-no-expiry", tokenUndatedMember, rlsMember, 0, rlsHush))
		if listed := w.listed(t, tokenUndatedMember); listed != "no row" {
			t.Errorf("after a request under %s's only token, which names no expiry, session_token_projects holds %s for it, want no row", tokenUndatedMember, listed)
		}
		if reached := w.reached(t, tokenUndatedMember); reached != rlsHush {
			t.Errorf("after a request under %s's only token, which names no expiry and lists %s, session_reached_projects holds %q for %s, want %s", tokenUndatedMember, rlsHush, reached, tokenUndatedMember, rlsHush)
		}
		a.requireRefused(t, route, tokenUndatedMember, rlsHush)
		// (c) Such a token still ties its session to its person: rlsListed, a limited member whom
		// rlsOpen's list does not name, so a route of rlsOpen's issue to the session is refused,
		// where a session tied to nobody would be shown every public project.
		a.whoamiUnder(t, w.caller, w.says("a-broker-token-of-liams-naming-no-expiry", tokenUndatedLimited, rlsListed, 0))
		if tied := a.text(t, `select count(*)::text from session_owners where session_id = $1 and login = $2`, tokenUndatedLimited, rlsListed); tied != "1" {
			t.Errorf("after a request under %s's token, which names no expiry, session_owners ties it to %s %s times, want once", tokenUndatedLimited, rlsListed, tied)
		}
		a.requireRefused(t, route, tokenUndatedLimited, rlsOpen)
	})
	t.Run("T5_an_approve_only_token_records_no_list", func(t *testing.T) {
		t.Parallel()
		w := newLatestTokenWorld(t, 1)
		a := w.servers[0]
		_, renewal := w.bobsTokens()
		a.whoamiUnder(t, w.caller, renewal)
		// The token the broker's proxy spends for rlsMember's approve grant: the session's own
		// name, no project list, and a life past the renewal's.
		approve := approveOnlyAnswer(w.caller.jkt)
		approve.Session, approve.Person, approve.Projects = writesTokenListed, rlsMember, nil
		approve.ExpiresAt = time.Now().Add(90 * time.Minute).Unix()
		w.broker.Says("a-broker-token-of-bobs-approve-grant", approve)
		answered := a.serve(t, w.caller.presenting(t, http.MethodGet, "/api/v1/whoami", "a-broker-token-of-bobs-approve-grant", nil))
		if answered.Code != http.StatusOK && !refusedAsApproveOnly(answered) {
			t.Fatalf("whoami under the approve-only token: %d %s, want 200 or the approve-only refusal, either after the token was verified", answered.Code, cutBody(answered.Body.String()))
		}
		w.requireListed(t, "the renewal listing "+rlsOpen+" and then an approve-only token of the session", open)
		if tied := a.text(t, `select count(*)::text from session_owners where session_id = $1 and login = $2`, writesTokenListed, rlsMember); tied != "1" {
			t.Errorf("after the renewal and the approve-only token, session_owners ties %s to %s %s times, want once", writesTokenListed, rlsMember, tied)
		}
		a.requireRefused(t, a.writeOf(t, writeRoute), writesTokenListed, rlsHush)
	})
	t.Run("T6_a_listed_private_project_is_recorded_as_reached", func(t *testing.T) {
		t.Parallel()
		w := newLatestTokenWorld(t, 1)
		a := w.servers[0]
		older, renewal := w.bobsTokens()
		a.whoamiUnder(t, w.caller, older)
		a.whoamiUnder(t, w.caller, renewal)
		w.requireListed(t, "the older token listing "+rlsHush+" and then the renewal listing "+rlsOpen, open)
		w.requireReachedHush(t, "the older token listing "+rlsHush+" and the renewal")
	})
	t.Run("T7_an_older_tokens_list_records_its_reach", func(t *testing.T) {
		t.Parallel()
		w := newLatestTokenWorld(t, 1)
		a := w.servers[0]
		older, renewal := w.bobsTokens()
		a.whoamiUnder(t, w.caller, renewal)
		a.whoamiUnder(t, w.caller, older)
		w.requireListed(t, "the renewal listing "+rlsOpen+" and then the older token listing "+rlsHush, open)
		w.requireReachedHush(t, "the renewal listing "+rlsOpen+" and then the older token listing "+rlsHush)
	})
	t.Run("T8_a_switch_to_private_is_recorded_as_reach_from_the_next_token", func(t *testing.T) {
		t.Parallel()
		w := newLatestTokenWorld(t, 1)
		a := w.servers[0]
		first := w.says("a-broker-token-of-bobs-listing-open-while-public", writesTokenListed, rlsMember, time.Hour, rlsOpen)
		a.whoamiUnder(t, w.caller, first)
		if reached := w.reached(t, writesTokenListed); reached != "" {
			t.Errorf("while %s is public, session_reached_projects holds %q for %s, want empty", rlsOpen, reached, writesTokenListed)
		}
		makeRLSPrivate(t, a.database, a.deps.Events, rlsOpen)
		// Without the forget, another request under the same token records nothing: the control
		// that shows the process's reach memory skips the project it saw while public.
		a.whoamiUnder(t, w.caller, first)
		if reached := w.reached(t, writesTokenListed); reached != "" {
			t.Errorf("after %s became private and before the forget, another request under the same token left session_reached_projects with %q for %s, want empty (the memory skips it)", rlsOpen, reached, writesTokenListed)
		}
		// The test server runs without cmd/dispatch's shared listener hub, so deliver the
		// store.AccessChangedChannel handler's forget call directly as main.go does.
		a.served.forgetSessionReach()
		next := w.says("a-broker-token-of-bobs-listing-open-after-private", writesTokenListed, rlsMember, 2*time.Hour, rlsOpen)
		a.whoamiUnder(t, w.caller, next)
		if reached := w.reached(t, writesTokenListed); reached != rlsOpen {
			t.Errorf("after %s became private and the session's next token listed it, session_reached_projects holds %q for %s, want %s", rlsOpen, reached, writesTokenListed, rlsOpen)
		}
	})
}
