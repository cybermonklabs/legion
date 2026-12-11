// packages/envoy/internal/cipher/requests/reuse_covering_test.go
// A live grant that covers a repeat ask answers it. A session that asks for exactly the
// names, the target and the GitHub narrowing of a live grant it holds, in a request that names no
// lifetime, gets that grant back when the grant has no expiry, when the asked lifetime (the
// default Create would write on a new request) is set and ends no later than the grant's expiry,
// or when it equals the lifetime of the grant's own request. A request that names a lifetime
// (agent-secrets --ttl) gets the grant back for the equal lifetime alone, as before: the deployed
// client ends or refuses a granted answer whose lifetime is not its --ttl (cmd/cipher's
// grantedLifetime). The grant keeps its own expiry, the answer is the request the grant rests on,
// and the ask writes nothing and asks nobody. Every other check reuseLiveGrant makes still holds on
// that path.
package requests

import (
	"crypto/ecdsa"
	"errors"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/cipher/policy"
	"github.com/sjawhar/envoy/internal/cipher/policy/policytest"
	"github.com/sjawhar/envoy/internal/cipher/projectaccess"
	"github.com/sjawhar/envoy/internal/cipher/projectaccess/projectaccesstest"
	"github.com/sjawhar/envoy/internal/cipher/proxyrules"
	"github.com/sjawhar/envoy/internal/cipher/record"
	"github.com/sjawhar/envoy/internal/testwait"
)

// The lifetimes the rows below ask for and grant, in seconds. A grant of an agent-tier secret
// lasts a day, so it covers that tier's 12-hour default.
const (
	oneDay         = 24 * 60 * 60
	nineHours      = 9 * 60 * 60
	oneHour        = 60 * 60
	fifteenMinutes = 15 * 60
)

// coverReason is the reason every ask below signs, which names no project.
const coverReason = "close the books"

// signAsk signs an agent_secret request object for names whose grant lasts lifetime seconds, or
// names no lifetime when lifetime is nil, so Create gives its default. Each name's detail carries
// locations, the target of a request for one GitHub profile.
func signAsk(t *testing.T, m *Machine, key *ecdsa.PrivateKey, lifetime *int, locations []string, names ...string) string {
	t.Helper()
	details := make([]record.AuthorizationDetail, len(names))
	for i, n := range names {
		details[i] = record.AuthorizationDetail{Type: record.KindAgentSecret, Identifier: n, Actions: []string{"inject"}, Locations: locations}
	}
	compact, err := record.Sign(key, m.Audience, details, coverReason, "", lifetime, time.Now())
	if err != nil {
		t.Fatalf("record.Sign: %v", err)
	}
	return compact
}

// coverScene is one live grant a session holds: the machine it was made on, the session and the
// key it signs with, the person whose Inbox lists what that session's asks wait on, the calls the
// fake judge was handed, the request the grant rests on, the grant, and the covering ask: the
// grant's names, target and narrowing, in a request that names no lifetime, whose default the
// grant covers.
type coverScene struct {
	m        *Machine
	enr      string
	key      *ecdsa.PrivateKey
	approver string
	judged   *atomic.Int32
	request  string
	grant    string
	ask      func(t *testing.T) (Request, error)
}

// fakeJudge wires a model judge on m that only counts the requests Create hands it.
func fakeJudge(m *Machine) *atomic.Int32 {
	var calls atomic.Int32
	m.Judge = func(PendingRequest) { calls.Add(1) }
	return &calls
}

// asking is a Create on the scene's session for names, signed for lifetime (nil: none) and
// locations.
func (s *coverScene) asking(lifetime *int, locations []string, names ...string) func(t *testing.T) (Request, error) {
	m, enr, key := s.m, s.enr, s.key
	return func(t *testing.T) (Request, error) {
		t.Helper()
		return m.Create(t.Context(), enr, signAsk(t, m, key, lifetime, locations, names...), "")
	}
}

// personGrant is the live grant approver gives enr for names, narrowed to locations, after the
// request asked for lifetime: the request waits for approver, and the fake approver approves its
// record. The covering ask is the same names and target, naming no lifetime.
func personGrant(t *testing.T, m *Machine, enr string, key *ecdsa.PrivateKey, approver string, lifetime *int, locations []string, names ...string) *coverScene {
	t.Helper()
	s := &coverScene{m: m, enr: enr, key: key, approver: approver, judged: fakeJudge(m)}
	req, err := s.asking(lifetime, locations, names...)(t)
	if err != nil || req.State != "pending" || req.RecordID == nil {
		t.Fatalf("Create(%v) = %+v, %v; want it pending on %s", names, req, err, approver)
	}
	dec, err := m.ApplyDecision(t.Context(), *req.RecordID, true, approver)
	if err != nil || dec.GrantID == "" {
		t.Fatalf("the fake approver's approval of %s = %+v, %v; want a grant", *req.RecordID, dec, err)
	}
	s.request, s.grant = req.ID, dec.GrantID
	s.ask = s.asking(nil, locations, names...)
	return s
}

// automaticGrant is the live grant the policy gives enr at once for names, narrowed to locations,
// for lifetime. The covering ask is the same names and target, naming no lifetime.
func automaticGrant(t *testing.T, m *Machine, enr string, key *ecdsa.PrivateKey, lifetime *int, locations []string, names ...string) *coverScene {
	t.Helper()
	s := &coverScene{m: m, enr: enr, key: key, judged: fakeJudge(m)}
	req, err := s.asking(lifetime, locations, names...)(t)
	if err != nil || req.State != "granted" || req.GrantID == nil || req.RecordID != nil {
		t.Fatalf("Create(%v) = %+v, %v; want a grant at once", names, req, err)
	}
	s.request, s.grant = req.ID, *req.GrantID
	s.ask = s.asking(nil, locations, names...)
	return s
}

// deelGrant is newFixture's operator approving DEEL_API_KEY, their own human-tier secret, whose
// default lifetime is DefaultHumanGrantLifetime, for the operator's session that asked for
// lifetime. With sessionLength DEEL_API_KEY is tagged default-grant=session, so an ask that names
// no lifetime asks for none.
func deelGrant(t *testing.T, lifetime *int, sessionLength bool) *coverScene {
	t.Helper()
	m, enr, key, approver := newFixture(t)
	if sessionLength {
		sessionDefaultFixture(t, m)
	}
	return personGrant(t, m, enr, key, approver, lifetime, nil, "DEEL_API_KEY")
}

// aged is s with its grant's creation and expiry moved back by elapsed (age), so the grant has its
// lifetime less elapsed left.
func aged(t *testing.T, s *coverScene, elapsed time.Duration) *coverScene {
	t.Helper()
	age(t, s.m, s.grant, elapsed)
	return s
}

// written counts the rows an ask can write: requests, credential-request records, their events,
// audit rows and grants. storetest gives each test a database of its own, so they are the
// scene's alone.
type written struct{ requests, records, events, audits, grants int }

func writtenRows(t *testing.T, m *Machine) written {
	t.Helper()
	var w written
	if err := m.Store.Pool.QueryRow(t.Context(), `select (select count(*) from requests), (select count(*) from credential_requests),
		(select count(*) from credential_request_events), (select count(*) from audit), (select count(*) from grants)`).
		Scan(&w.requests, &w.records, &w.events, &w.audits, &w.grants); err != nil {
		t.Fatalf("count the written rows: %v", err)
	}
	return w
}

// grantRow reads grant's expiry, nil for none, and whether it is revoked.
func grantRow(t *testing.T, m *Machine, grant string) (*time.Time, bool) {
	t.Helper()
	var expires *time.Time
	var revoked bool
	if err := m.Store.Pool.QueryRow(t.Context(), `select expires_at, revoked_at is not null from grants where id=$1`, grant).Scan(&expires, &revoked); err != nil {
		t.Fatalf("read grant %s: %v", grant, err)
	}
	return expires, revoked
}

// inbox is every record the fake approver would be handed: the records approver's Inbox lists.
func inbox(t *testing.T, m *Machine, approver string) []PendingSummary {
	t.Helper()
	listed, err := m.PendingForApprover(t.Context(), approver, PendingStates{})
	if err != nil {
		t.Fatalf("PendingForApprover(%s): %v", approver, err)
	}
	return listed
}

// atExpiry is where an ask's boundary row puts the grant's expiry: lifetime seconds, the asked
// lifetime, from the instant the ask's reuse reads as now(), less short.
type atExpiry struct {
	lifetime int
	short    time.Duration
}

// askAtExpiry asks compact on s's session while the test holds the policy head for update
// (heldHead), so the first transaction of the ask that reads the head, the reuse's fenced one
// where the grant is a candidate (beginFenced), waits on it at that read. Once that transaction
// waits (storetest.AwaitLockWaiters, through pg_blocking_pids), the grant's expiry is set to the
// start pg_stat_activity reads for it, which is the now() every statement of that transaction
// reads, plus b.lifetime seconds less b.short, and the head is let go: the reuse's lookup then
// compares the expiry with the very instant it was set from, so no clock of the test's runs
// between the two. It answers the ask and the expiry it set.
func askAtExpiry(t *testing.T, s *coverScene, compact string, b atExpiry) (Request, time.Time, error) {
	t.Helper()
	ctx := t.Context()
	holder, waiting := heldHead(t, s.m)
	answered := onItsOwn(func() (Request, error) { return s.m.Create(ctx, s.enr, compact, "") })
	waiter := waiting()
	var expiry time.Time
	if err := s.m.Store.Pool.QueryRow(ctx, `update grants g set expires_at = a.xact_start + make_interval(secs => $3) - $4::bigint * interval '1 microsecond'
		from pg_stat_activity a where a.pid = $2 and g.id = $1 returning g.expires_at`, s.grant, int32(waiter), b.lifetime, b.short.Microseconds()).Scan(&expiry); err != nil {
		t.Fatalf("set the grant's expiry from the waiting transaction's start: %v", err)
	}
	if err := holder.Rollback(ctx); err != nil {
		t.Fatalf("let the policy head go: %v", err)
	}
	answer := testwait.Receive(t, "the ask the policy head held", answered)
	return answer.value, expiry, answer.err
}

// TestALiveGrantThatCoversTheAskedLifetimeAnswersIt: each row's session holds one live grant and
// asks again. Where the grant answers the ask, the answer is the grant's own request and grant,
// the grant keeps its expiry, and the ask writes no request, record, event or audit row and hands
// nothing to the fake judge or the fake approver. Where it does not, the ask is a new request
// beside a grant left as it was. Every granted answer to an ask that names a lifetime carries
// exactly that lifetime, the one answer the deployed client's grantedLifetime accepts.
//
// The default_ and session_default_ rows name no lifetime; the named_ rows name one. Every grant
// but other_target's and other_narrowing's is the operator's approval of DEEL_API_KEY, their own
// human-tier secret, whose default lifetime is DefaultHumanGrantLifetime, fifteen minutes. A row
// that ages its grant moves its creation and expiry back together (age), so the grant has the
// time left the row names: an ask that ends after the grant ends a second after the time the grant
// had left when it was aged, which the clock only shortens. The rows that end at the grant's
// expiry take no allowance of time at all: their ask runs while the test holds the policy head,
// and the grant's expiry is set from the database's own
// now() of the transaction that waits on it, the one the reuse's lookup reads (askAtExpiry).
//
// A github_app-narrowed request is never pending: Create refuses one that would wait for a person
// (gitHubAppFieldRefused in createChecked) and gitHubAppProfile serves only a profile the policy
// grants at once. So other_narrowing's grant is a narrowed one the policy gave at once, for a day,
// and the plain ask beside it, whose 12-hour default the grant covers, is a new request the policy
// grants at once with a grant of its own.
func TestALiveGrantThatCoversTheAskedLifetimeAnswersIt(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name  string
		scene func(t *testing.T) *coverScene
		// signs is the lifetime the ask's signed request names, nil for none; names and locations
		// are what it asks for, DEEL_API_KEY with no target when names is nil.
		signs     *int
		names     []string
		locations []string
		// state is "" where the live grant answers, and otherwise the new request's state.
		state string
		// boundary, when set, moves the grant's expiry during the ask to the asked lifetime from
		// the database instant the ask's lookup reads as now(), less its short (askAtExpiry).
		boundary *atExpiry
	}{
		{
			name:  "default_fifteen_minutes_beside_nine_hours",
			scene: func(t *testing.T) *coverScene { return deelGrant(t, new(nineHours), false) },
		},
		{
			name:     "default_ends_at_grant_expiry",
			scene:    func(t *testing.T) *coverScene { return deelGrant(t, new(nineHours), false) },
			boundary: &atExpiry{lifetime: fifteenMinutes},
		},
		{
			name:     "default_ends_a_microsecond_before_the_asked_lifetime",
			scene:    func(t *testing.T) *coverScene { return deelGrant(t, new(nineHours), false) },
			boundary: &atExpiry{lifetime: fifteenMinutes, short: time.Microsecond},
			state:    "pending",
		},
		{
			name:  "session_default_beside_grant_without_expiry",
			scene: func(t *testing.T) *coverScene { return deelGrant(t, nil, true) },
		},
		{
			name: "named_same_lifetime_with_less_time_left",
			scene: func(t *testing.T) *coverScene {
				return aged(t, deelGrant(t, new(nineHours), false), nineHours*time.Second-10*time.Minute)
			},
			signs: new(nineHours),
		},
		{
			name:  "named_fifteen_minutes_beside_nine_hours",
			scene: func(t *testing.T) *coverScene { return deelGrant(t, new(nineHours), false) },
			signs: new(fifteenMinutes),
			state: "pending",
		},
		{
			name:     "named_ends_at_grant_expiry",
			scene:    func(t *testing.T) *coverScene { return deelGrant(t, new(nineHours), false) },
			boundary: &atExpiry{lifetime: oneHour},
			signs:    new(oneHour),
			state:    "pending",
		},
		{
			name:  "session_default_beside_expiring_grant",
			scene: func(t *testing.T) *coverScene { return deelGrant(t, new(nineHours), true) },
			state: "pending",
		},
		{
			name: "default_ends_after_grant",
			scene: func(t *testing.T) *coverScene {
				return aged(t, deelGrant(t, new(nineHours), false), (nineHours-fifteenMinutes+1)*time.Second)
			},
			state: "pending",
		},
		{
			name: "other_target",
			scene: func(t *testing.T) *coverScene {
				m, enr, key := targetFixture(t, policy.TierHuman, "")
				return personGrant(t, m, enr, key, fixtureOperator, new(nineHours), []string{"https://github.com/ada"}, "APP_KEY")
			},
			names:     []string{"APP_KEY"},
			locations: []string{"https://github.com/acme"},
			state:     "pending",
		},
		{
			name: "other_narrowing",
			scene: func(t *testing.T) *coverScene {
				m, enr, key := targetFixture(t, policy.TierAgent, "")
				m.GitHubAppFieldSecrets = []string{"APP_KEY"}
				s := &coverScene{m: m, enr: enr, key: key, approver: fixtureOperator, judged: fakeJudge(m)}
				req, err := m.CreateNarrowed(t.Context(), enr, signAsk(t, m, key, new(oneDay), nil, "APP_KEY"), "", GitHubAppNarrowing{Owner: "ada", ReadOnly: true})
				if err != nil || req.State != "granted" || req.GrantID == nil {
					t.Fatalf("CreateNarrowed(APP_KEY, ada, read-only) = %+v, %v; want a grant at once", req, err)
				}
				s.request, s.grant = req.ID, *req.GrantID
				return s
			},
			names:     []string{"APP_KEY"},
			locations: []string{"https://github.com/ada"},
			state:     "granted",
		},
		{
			name:  "other_names",
			scene: func(t *testing.T) *coverScene { return deelGrant(t, new(nineHours), false) },
			names: []string{"DEEL_API_KEY", "AUTO_TOKEN"},
			state: "pending",
		},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			s := row.scene(t)
			names := row.names
			if names == nil {
				names = []string{"DEEL_API_KEY"}
			}
			before := writtenRows(t, s.m)
			expires, _ := grantRow(t, s.m, s.grant)

			var got Request
			var err error
			if row.boundary == nil {
				got, err = s.asking(row.signs, row.locations, names...)(t)
			} else {
				var expiry time.Time
				got, expiry, err = askAtExpiry(t, s, signAsk(t, s.m, s.key, row.signs, row.locations, names...), *row.boundary)
				expires = &expiry
			}
			if err != nil {
				t.Fatalf("the ask = %+v, %v; want an answer", got, err)
			}
			if row.signs != nil && got.State == "granted" && (got.LifetimeSeconds == nil || *got.LifetimeSeconds != *row.signs) {
				var given any = "no lifetime"
				if got.LifetimeSeconds != nil {
					given = *got.LifetimeSeconds
				}
				t.Fatalf("the ask named %d seconds and was granted request %s (the live grant's own: %v) for %v seconds; want exactly the lifetime it named, the one answer the deployed client's grantedLifetime accepts",
					*row.signs, got.ID, got.ID == s.request, given)
			}
			after, revoked := grantRow(t, s.m, s.grant)
			if revoked || (expires == nil) != (after == nil) || (expires != nil && !expires.Equal(*after)) {
				t.Fatalf("the live grant %s now expires %v (revoked %v); want it live with its own expiry %v", s.grant, after, revoked, expires)
			}
			if calls := s.judged.Load(); calls != 0 {
				t.Fatalf("the fake judge was handed %d requests; want none", calls)
			}
			waiting := inbox(t, s.m, s.approver)
			if row.state == "" {
				if got.ID != s.request || got.GrantID == nil || *got.GrantID != s.grant || got.State != "granted" || got.Coalesced {
					t.Fatalf("the ask = %+v; want request %s and its live grant %s back", got, s.request, s.grant)
				}
				if now := writtenRows(t, s.m); now != before {
					t.Fatalf("the ask wrote rows: %+v before, %+v after; want none", before, now)
				}
				if len(waiting) != 0 {
					t.Fatalf("the fake approver's Inbox lists %+v; want nothing for it to be handed", waiting)
				}
				return
			}
			if got.ID == s.request || (got.GrantID != nil && *got.GrantID == s.grant) || got.State != row.state {
				t.Fatalf("the ask = %+v; want a new %s request, not request %s's grant %s", got, row.state, s.request, s.grant)
			}
			if now := writtenRows(t, s.m); now.requests != before.requests+1 {
				t.Fatalf("the broker holds %d requests after the ask, %d before; want one new", now.requests, before.requests)
			}
			switch row.state {
			case "pending":
				if got.RecordID == nil || len(waiting) != 1 || waiting[0].RecordID != *got.RecordID {
					t.Fatalf("the fake approver's Inbox lists %+v; want the new request's record %v alone", waiting, got.RecordID)
				}
			case "granted":
				if got.GrantID == nil || len(waiting) != 0 {
					t.Fatalf("the new request = %+v and the Inbox lists %+v; want a grant of its own and nothing waiting", got, waiting)
				}
			}
		})
	}
}

// coverCheck is one check of reuseLiveGrant's inventory: set makes a live grant and its covering
// ask, which the grant answers while the check passes, and answers moveCheck, which makes the
// check refuse that grant (it may set s.ask to the ask the check is about); want holds the answer
// to s.ask afterwards to what today's code answers.
type coverCheck struct {
	name string
	set  func(t *testing.T) (s *coverScene, moveCheck func(t *testing.T))
	want func(t *testing.T, s *coverScene, got Request, err error)
}

// anew is the answer of a check that refuses the grant before anything is decided again: a new
// request of state, not the grant's.
func anew(state string) func(t *testing.T, s *coverScene, got Request, err error) {
	return func(t *testing.T, s *coverScene, got Request, err error) {
		t.Helper()
		if err != nil || got.State != state || got.ID == "" || got.ID == s.request || (got.GrantID != nil && *got.GrantID == s.grant) {
			t.Fatalf("the covering ask once the check refuses the grant = %+v, %v; want a new %s request, not request %s's grant %s", got, err, state, s.request, s.grant)
		}
	}
}

// deniedNaming is anew("denied") whose detail names name and reason.
func deniedNaming(name, reason string) func(t *testing.T, s *coverScene, got Request, err error) {
	return func(t *testing.T, s *coverScene, got Request, err error) {
		t.Helper()
		anew("denied")(t, s, got, err)
		if got.Detail == nil || !strings.Contains(*got.Detail, name+": "+reason) {
			t.Fatalf("the denied request's detail = %v; want it to name %s: %s", got.Detail, name, reason)
		}
	}
}

// TestEveryCoveringReuseRetainsTheExistingChecks holds the inventory of reuseLiveGrant's checks to
// the covering path: names, target and GitHub narrowing; a live enrollment and grant, a moved
// session's included; the approval chain; the requesters list and a restricted member; a service's
// account; a group's membership and its freshness; a project's visibility; a withheld name; the
// profile's fingerprint; the kind's hosts; and the grant's own lifetime under today's max-grant and
// judge tags. Each case's covering ask names no lifetime, the one ask a grant covers rather than
// equals, and a grant of an agent-tier secret lasts a day, so it covers that tier's 12-hour
// default. Each case first shows its grant answers the covering ask, writing no request; then
// moves the one check; then requires, for the same covering ask, the refusal or the new request
// today's code answers, the grant handed back to nobody.
func TestEveryCoveringReuseRetainsTheExistingChecks(t *testing.T) {
	t.Parallel()
	nine, day := new(nineHours), new(oneDay)
	for _, c := range []coverCheck{
		{
			name: "names",
			set: func(t *testing.T) (*coverScene, func(*testing.T)) {
				m, enr, key, approver := newFixture(t)
				s := personGrant(t, m, enr, key, approver, nine, nil, "AUTO_TOKEN", "DEEL_API_KEY")
				return s, func(*testing.T) { s.ask = s.asking(nil, nil, "DEEL_API_KEY") }
			},
			want: anew("pending"),
		},
		{
			name: "target",
			set: func(t *testing.T) (*coverScene, func(*testing.T)) {
				m, enr, key := targetFixture(t, policy.TierHuman, "")
				s := personGrant(t, m, enr, key, fixtureOperator, nine, []string{"https://github.com/ada"}, "APP_KEY")
				return s, func(*testing.T) { s.ask = s.asking(nil, nil, "APP_KEY") }
			},
			want: anew("pending"),
		},
		{
			name: "github_narrowing",
			set: func(t *testing.T) (*coverScene, func(*testing.T)) {
				m, enr, key := targetFixture(t, policy.TierAgent, "")
				m.GitHubAppFieldSecrets = []string{"APP_KEY"}
				s := automaticGrant(t, m, enr, key, day, []string{"https://github.com/ada"}, "APP_KEY")
				return s, func(*testing.T) {
					s.ask = func(t *testing.T) (Request, error) {
						return m.CreateNarrowed(t.Context(), enr, signAsk(t, m, key, nil, nil, "APP_KEY"), "", GitHubAppNarrowing{Owner: "ada"})
					}
				}
			},
			want: anew("granted"),
		},
		{
			name: "live_grant_revoked",
			set: func(t *testing.T) (*coverScene, func(*testing.T)) {
				s := deelGrant(t, nine, false)
				return s, func(t *testing.T) {
					if err := s.m.RevokeGrant(t.Context(), s.grant, s.enr); err != nil {
						t.Fatalf("RevokeGrant: %v", err)
					}
				}
			},
			want: anew("pending"),
		},
		{
			name: "live_grant_expired",
			set: func(t *testing.T) (*coverScene, func(*testing.T)) {
				s := deelGrant(t, nine, false)
				return s, func(t *testing.T) { age(t, s.m, s.grant, nineHours*time.Second+time.Minute) }
			},
			want: anew("pending"),
		},
		{
			name: "live_enrollment_ended",
			set: func(t *testing.T) (*coverScene, func(*testing.T)) {
				s := deelGrant(t, nine, false)
				return s, func(t *testing.T) {
					if _, err := s.m.Store.Pool.Exec(t.Context(), `update enrollments set revoked_at=now() where id=$1`, s.enr); err != nil {
						t.Fatalf("end the session's enrollment: %v", err)
					}
				}
			},
			want: func(t *testing.T, s *coverScene, got Request, err error) {
				t.Helper()
				if !errors.Is(err, pgx.ErrNoRows) || got.ID != "" {
					t.Fatalf("the covering ask of an ended enrollment = %+v, %v; want pgx.ErrNoRows and no request", got, err)
				}
			},
		},
		{
			name: "moved_enrollment_the_box_it_left",
			set: func(t *testing.T) (*coverScene, func(*testing.T)) {
				s := deelGrant(t, nine, false)
				return s, func(t *testing.T) {
					second, secondKey := nextBox(t, s.m)
					moveSession(t, s.m, s.enr, second)
					left := s.ask
					s.ask = func(t *testing.T) (Request, error) {
						got, err := left(t)
						moved, movedErr := s.m.Create(t.Context(), second, signAsk(t, s.m, secondKey, nil, nil, "DEEL_API_KEY"), "")
						if movedErr != nil || moved.ID != s.request || moved.GrantID == nil || *moved.GrantID != s.grant {
							t.Fatalf("the moved session's covering ask = %+v, %v; want request %s's grant %s, which moved with it", moved, movedErr, s.request, s.grant)
						}
						return got, err
					}
				}
			},
			want: anew("pending"),
		},
		{
			name: "moved_enrollment_rows_disagree",
			set: func(t *testing.T) (*coverScene, func(*testing.T)) {
				s := deelGrant(t, nine, false)
				return s, func(t *testing.T) {
					second, secondKey := nextBox(t, s.m)
					if _, err := s.m.Store.Pool.Exec(t.Context(), `update grants set enrollment_id=$2 where id=$1`, s.grant, second); err != nil {
						t.Fatalf("move the grant's own row: %v", err)
					}
					s.ask = func(t *testing.T) (Request, error) {
						return s.m.Create(t.Context(), second, signAsk(t, s.m, secondKey, nil, nil, "DEEL_API_KEY"), "")
					}
				}
			},
			want: anew("pending"),
		},
		{
			name: "approval_chain",
			set: func(t *testing.T) (*coverScene, func(*testing.T)) {
				s := deelGrant(t, nine, false)
				return s, func(t *testing.T) {
					tag, err := s.m.Store.Pool.Exec(t.Context(), `update credential_request_events set login='mallory'
						where event='approved' and record_id=(select record_id from requests where id=$1)`, s.request)
					if err != nil || tag.RowsAffected() != 1 {
						t.Fatalf("rewrite the approval to another login: %d rows, %v", tag.RowsAffected(), err)
					}
				}
			},
			want: anew("pending"),
		},
		{
			// The listed secret carries no max-grant, which would refuse the 12-hour default of
			// the covering ask before any grant is looked for.
			name: "requesters_list",
			set: func(t *testing.T) (*coverScene, func(*testing.T)) {
				m, enr, key, _ := newFixture(t)
				listing := func(requesters string) {
					s := listedSecret("LISTED_KEY", fixtureOperator, policy.TierAgent, requesters)
					delete(s.Tags, policy.TagMaxGrant)
					retag(t, m, s)
				}
				listing(fixtureOperator)
				s := automaticGrant(t, m, enr, key, day, nil, "LISTED_KEY")
				return s, func(*testing.T) { listing(otherPerson) }
			},
			want: deniedNaming("LISTED_KEY", policy.ReasonRequesterNotListed),
		},
		{
			name: "restricted_member",
			set: func(t *testing.T) (*coverScene, func(*testing.T)) {
				const restricted = "outsider@outside.example"
				m, _, _, _ := newFixture(t)
				retag(t, m, policytest.Secret("SHARED_TOKEN", policy.OwnerShared, policy.TierAgent, "shared-token-v1"))
				session, key := newEnrollment(t, m.Store, "session", "restricted-laptop-"+t.Name(), new(restricted), nil)
				s := automaticGrant(t, m, session, key, day, nil, "SHARED_TOKEN")
				return s, func(t *testing.T) {
					dispatch := projectaccesstest.NewServer(t, nil, map[string]string{restricted: projectaccess.MemberRestricted})
					m.Projects = projectaccess.New(dispatch.URL, dispatch.Account, nil)
				}
			},
			want: deniedNaming("SHARED_TOKEN", policy.ReasonRestrictedMember),
		},
		{
			name: "service_ownership",
			set: func(t *testing.T) (*coverScene, func(*testing.T)) {
				m, _, _, _ := newFixture(t)
				pod, podKey := newServiceEnrollment(t, m.Store, fixtureService, fixtureSubject, "pod-"+t.Name())
				s := automaticGrant(t, m, pod, podKey, day, nil, "SERVICE_KEY")
				return s, func(*testing.T) {
					m.ServicesByAccount = map[string]string{"system:serviceaccount:example:other-sa": fixtureService}
				}
			},
			want: anew("denied"),
		},
		{
			name: "group_membership",
			set: func(t *testing.T) (*coverScene, func(*testing.T)) {
				f := newGroupFixture(t)
				s := personGrant(t, f.m, f.asker, f.askerKey, groupMember, nine, nil, "TEAM_KEY")
				return s, func(*testing.T) { f.directory.Drop(approversGroup, groupMember) }
			},
			want: anew("pending"),
		},
		{
			name: "group_freshness",
			set: func(t *testing.T) (*coverScene, func(*testing.T)) {
				f := newGroupFixture(t)
				s := automaticGrant(t, f.m, f.member, f.memberKey, day, nil, "TEAM_TOKEN")
				return s, f.staleUnderTheSamePolicy
			},
			want: anew("pending"),
		},
		{
			name: "project_visibility",
			set: func(t *testing.T) (*coverScene, func(*testing.T)) {
				m, enr, key, _ := newProjectFixture(t, proxyrules.Rules{}, publicTeam)
				s := automaticGrant(t, m, enr, key, day, nil, "TEAM_TOKEN")
				return s, func(t *testing.T) { answerFrom(t, m, dispatchRows(privateTeam(fixtureOperator))) }
			},
			want: deniedNaming("TEAM_TOKEN", policy.ReasonProjectNotNamed),
		},
		{
			// The operator withholds AUTO_TOKEN by revoking an older automatic grant of it, and
			// the withhold ends the covering grant too.
			name: "withheld_name",
			set: func(t *testing.T) (*coverScene, func(*testing.T)) {
				m, enr, key, operator := newFixture(t)
				older := automaticGrant(t, m, enr, key, day, nil, "AUTO_TOKEN")
				s := automaticGrant(t, m, enr, key, new(oneDay+6*oneHour), nil, "AUTO_TOKEN")
				return s, func(t *testing.T) {
					if err := m.RevokeByApprover(t.Context(), older.grant, operator, record.HumanActor(operator)); err != nil {
						t.Fatalf("RevokeByApprover: %v", err)
					}
				}
			},
			want: anew("pending"),
		},
		{
			name: "profile_fingerprint",
			set: func(t *testing.T) (*coverScene, func(*testing.T)) {
				ada := func(permissions string) string {
					return `{"name": "APP_KEY_ADA", "source": "APP_KEY", "github": {"accounts": ["ada"], "permissions": ` + permissions + `}}`
				}
				m, enr, key := targetFixture(t, policy.TierAgent, policytest.ProfilesFile(policytest.AppProfile("APP_KEY"), ada(`{"metadata": "read"}`)))
				s := automaticGrant(t, m, enr, key, day, []string{"https://github.com/ada"}, "APP_KEY_ADA")
				return s, func(t *testing.T) {
					rollProfiles(t, m, policytest.ProfilesFile(policytest.AppProfile("APP_KEY"), ada(`{"contents": "read", "metadata": "read"}`)))
				}
			},
			want: anew("granted"),
		},
		{
			name: "kind_narrowing",
			set: func(t *testing.T) (*coverScene, func(*testing.T)) {
				m, enr, key := newAirlockFixture(t, kindFile(baseKind, "AUTO_TOKEN"))
				m.AirlockProxyURL, m.ProxyRoots = testProxyURL, func() string { return testCACertificate }
				s := automaticGrant(t, m, enr, key, day, nil, "AUTO_TOKEN")
				return s, func(t *testing.T) { rollProfiles(t, m, kindFile(lostHostKind, "AUTO_TOKEN")) }
			},
			want: anew("granted"),
		},
		{
			// DEEL_API_KEY's fifteen-minute default fits under the new max-grant of an hour, so
			// Create's own max-grant check, which reads the asked lifetime, passes it; the
			// nine-hour grant does not fit, and today's answer to the default is a new request.
			name: "max_grant_under_the_grants_lifetime",
			set: func(t *testing.T) (*coverScene, func(*testing.T)) {
				s := deelGrant(t, nine, false)
				return s, func(t *testing.T) {
					capped := policytest.Secret("DEEL_API_KEY", fixtureOperator, policy.TierHuman, "deel-v1")
					capped.Tags[policy.TagMaxGrant] = "1h"
					retag(t, s.m, capped)
				}
			},
			want: func(t *testing.T, s *coverScene, got Request, err error) {
				t.Helper()
				anew("pending")(t, s, got, err)
				if got.LifetimeSeconds == nil || *got.LifetimeSeconds != fifteenMinutes {
					t.Fatalf("the new request asks %v seconds; want the %d of DEEL_API_KEY's default", got.LifetimeSeconds, fifteenMinutes)
				}
			},
		},
		{
			// The judge gave the grant 900 seconds, which Create's default for the judge key
			// equals while its judge-tier max-grant is 900 seconds. The cap then drops to 600,
			// under the grant's lifetime: the default becomes 600, which the grant covers.
			name: "judge_tag_under_the_grants_lifetime",
			set: func(t *testing.T) (*coverScene, func(*testing.T)) {
				m, enr, key := newJudgeFixture(t)
				s := &coverScene{m: m, enr: enr, key: key, judged: new(atomic.Int32)}
				s.grant = judgedGrant(t, m, enr, key, 900, "DEEL_API_KEY")
				if err := m.Store.Pool.QueryRow(t.Context(), `select request_id::text from grants where id=$1`, s.grant).Scan(&s.request); err != nil {
					t.Fatalf("read the judged grant's request: %v", err)
				}
				s.ask = func(t *testing.T) (Request, error) {
					compact, err := record.Sign(key, m.Audience, []record.AuthorizationDetail{{Type: record.KindAgentSecret, Identifier: "DEEL_API_KEY", Actions: []string{"inject"}}},
						"INFRA-1353 wants it again", "", nil, time.Now())
					if err != nil {
						t.Fatalf("record.Sign: %v", err)
					}
					return m.Create(t.Context(), enr, compact, "")
				}
				return s, func(t *testing.T) {
					retag(t, m, policytest.Judged(policytest.Secret("DEEL_API_KEY", fixtureOperator, policy.TierHuman, "deel-v1"), 600, ""))
				}
			},
			want: anew("pending"),
		},
		{
			// A person's nine-hour grant of DEEL_API_KEY, whose key then turns judge tier with a
			// max-grant of 600 seconds. Create's default for the key is then the judge's 600
			// seconds, and the cap, under the grant's lifetime, refuses the grant as
			// max_grant_under_the_grants_lifetime's does: a judge tier is a max-grant of its own,
			// so no live grant longer than it covers the default.
			name: "judge_tier_under_the_grants_lifetime",
			set: func(t *testing.T) (*coverScene, func(*testing.T)) {
				s := deelGrant(t, nine, false)
				return s, func(t *testing.T) {
					policytest.JudgeTags(t, fixtureStore(s.m), s.m.Policy, "DEEL_API_KEY", 600, "")
				}
			},
			want: func(t *testing.T, s *coverScene, got Request, err error) {
				t.Helper()
				anew("pending")(t, s, got, err)
				if got.LifetimeSeconds == nil || *got.LifetimeSeconds != 600 {
					t.Fatalf("the new request asks %v seconds; want the 600 of DEEL_API_KEY's judge default", got.LifetimeSeconds)
				}
			},
		},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			s, moveCheck := c.set(t)
			before := writtenRows(t, s.m)
			got, err := s.ask(t)
			if err != nil || got.ID != s.request || got.GrantID == nil || *got.GrantID != s.grant {
				t.Fatalf("control: the covering ask while the check passes = %+v, %v; want request %s's live grant %s back", got, err, s.request, s.grant)
			}
			if now := writtenRows(t, s.m); now.requests != before.requests || now.records != before.records || now.grants != before.grants {
				t.Fatalf("control: the covering ask wrote rows: %+v before, %+v after; want no request, record or grant", before, now)
			}
			moveCheck(t)
			got, err = s.ask(t)
			c.want(t, s, got, err)
		})
	}
}
