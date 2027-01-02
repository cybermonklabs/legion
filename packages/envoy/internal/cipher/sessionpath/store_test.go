package sessionpath

import (
	"encoding/hex"
	"fmt"
	"net/url"
	"reflect"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/envoy/internal/cipher/logindb"
	"github.com/sjawhar/envoy/internal/cipher/store/storetest"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/testpool"
)

const owner = "person:example-owner"

var (
	both    = []Path{Legacy, Native}
	offered = Rules{Offer: Offered}
)

func fixture(t *testing.T, params ...string) Store {
	t.Helper()
	dsn := storetest.URL(t, params...)
	parsed, err := url.Parse(dsn)
	if err != nil {
		t.Fatal("the test database's URL does not parse")
	}
	pool, err := testpool.NewPool(t.Context(), dsn)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(pool.Close)
	return Store{Pool: pool, Schema: parsed.Query().Get("search_path")}
}

func oneConnectionThatWaitsForTheDisk(t *testing.T, s Store) Store {
	t.Helper()
	address, err := url.Parse(s.Pool.Config().ConnString())
	if err != nil {
		t.Fatal("the test database's URL does not parse")
	}
	query := address.Query()
	query.Set("pool_max_conns", "1")
	query.Set("synchronous_commit", "on")
	address.RawQuery = query.Encode()
	pool, err := testpool.NewPool(t.Context(), address.String())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(pool.Close)
	return Store{Pool: pool, Schema: s.Schema}
}

func logWrites(t *testing.T, s Store) (writes int) {
	t.Helper()
	exec(t, s, `select pg_stat_force_next_flush()`)
	scan(t, s, &writes, `select coalesce(sum(writes), 0) from pg_stat_get_backend_io(pg_backend_pid()) where object = 'wal'`)
	return writes
}

func TestTheReadOfASignInWaitsForNoDiskAndEachWriteAfterItDoes(t *testing.T) {
	t.Parallel()
	const times = 50
	beside := fixture(t)
	s := oneConnectionThatWaitsForTheDisk(t, beside)
	signIn := func(t *testing.T) { connect(t, s, "example-session", Legacy) }
	signIn(t)
	before := logWrites(t, s)
	for range times {
		signIn(t)
	}
	t.Run("the-read", func(t *testing.T) {
		if waited := logWrites(t, s) - before; waited > times/10 {
			t.Errorf("%d sign-ins on a stored path waited for the log %d times, want almost none", times, waited)
		}
	})
	stored := func(t *testing.T, session string) { connect(t, beside, session, Legacy) }
	for name, row := range map[string]struct {
		before func(t *testing.T, session string)
		write  func(t *testing.T, session string, n int)
	}{
		"a-first-path": {nil, func(t *testing.T, session string, _ int) { connect(t, s, session, Legacy) }},
		"a-move": {stored, func(t *testing.T, session string, n int) {
			move(t, s, offered, change(session, 100+n, Legacy, Native))
		}},
		"the-operators-path-for-a-session-without-one": {nil, func(t *testing.T, session string, _ int) {
			move(t, s, offered, ChangeRequest{Session: session, From: FromNone, To: string(Legacy), By: "example-operator", Operator: true})
		}},
		"the-operators-step-of-a-restore": {stored, func(t *testing.T, session string, n int) {
			move(t, s, restoring, restore(session, 200+n, 1, Native))
		}},
		"a-note-of-what-a-program-can-run": {stored, func(t *testing.T, session string, _ int) {
			admit(t, s, offered, Login{Session: session, Holder: owner, Told: Told{Path: Legacy}, Programs: []Path{Legacy}})
		}},
	} {
		t.Run(name, func(t *testing.T) {
			session := func(n int) string { return fmt.Sprintf("example-%s-%d", name, n) }
			if row.before != nil {
				for n := range times {
					row.before(t, session(n))
				}
			}
			before := logWrites(t, s)
			for n := range times {
				signIn(t)
				row.write(t, session(n), n)
			}
			if waited := logWrites(t, s) - before; waited < times/2 {
				t.Errorf("%d of them, each after a sign-in on the same connection, waited for the log %d times, want each to wait", times, waited)
			}
		})
	}
}

func exec(t *testing.T, s Store, sql string, args ...any) {
	t.Helper()
	if _, err := s.Pool.Exec(t.Context(), sql, args...); err != nil {
		t.Fatal(err)
	}
}

func scan(t *testing.T, s Store, into any, sql string, args ...any) {
	t.Helper()
	if err := s.Pool.QueryRow(t.Context(), sql, args...).Scan(into); err != nil {
		t.Fatal(err)
	}
}

func tell(t *testing.T, s Store, rules Rules, r TokenRequest) Told {
	t.Helper()
	told, err := s.Tell(t.Context(), rules, r)
	if err != nil {
		t.Fatalf("Tell(%+v): %v", r, err)
	}
	told.Place = nil
	return told
}

func admit(t *testing.T, s Store, rules Rules, l Login) Admission {
	t.Helper()
	admitted, refused, err := s.Admit(t.Context(), rules, l)
	if err != nil || refused != nil {
		t.Fatalf("Admit(%+v) = refused %+v, %v; want it admitted", l, refused, err)
	}
	checkLink(t, admitted.Link)
	return admitted
}

func refuseLogin(t *testing.T, s Store, rules Rules, l Login, want string) {
	t.Helper()
	admitted, refused, err := s.Admit(t.Context(), rules, l)
	if err != nil || refused == nil || refused.Code != want {
		t.Fatalf("Admit(%+v) = %+v, refused %+v, %v; want it refused with %s", l, admitted, refused, err, want)
	}
}

func connect(t *testing.T, s Store, session string, path Path) Admission {
	t.Helper()
	return admit(t, s, offered, Login{Session: session, Holder: owner, Told: Told{Path: path}, Programs: both})
}

func away(t *testing.T, s Store, session, span string) {
	t.Helper()
	exec(t, s, `update session_paths set used_at = clock_timestamp() - $2::text::interval where session = $1`, session, span)
}

func stored(t *testing.T, s Store, session, want string) {
	t.Helper()
	got, err := s.Stored(t.Context(), offered, Login{Session: session})
	if err != nil || got.Path != want {
		t.Fatalf("Stored(%q) = %+v, %v; want %q", session, got, err, want)
	}
}

func read(t *testing.T, s Store, session string) State {
	t.Helper()
	state, err := s.Read(t.Context(), session)
	if err != nil {
		t.Fatalf("Read(%q): %v", session, err)
	}
	return state
}

func checkLink(t *testing.T, link string) {
	t.Helper()
	raw, err := hex.DecodeString(link)
	if err != nil || len(raw) != 32 || strings.ToLower(link) != link {
		t.Fatalf("the path's id is %q; want 32 bytes in lower-case hex", link)
	}
}

func TestANewSessionKeepsThePathThatItsFirstTokenTold(t *testing.T) {
	s := fixture(t)
	type program struct {
		runs  []Path
		actor bool
		away  bool
	}
	programs := map[string]program{
		"released":        {},
		"legacy-alone":    {runs: []Path{Legacy}},
		"both":            {runs: both},
		"an-unknown-word": {runs: []Path{"example-later", Native}},
		"actor":           {actor: true},
		"away":            {runs: both, away: true},
		"actor-away":      {actor: true, away: true},
	}
	settings := map[string]Rules{
		"unset":                {},
		"closed-new-native":    {NewSessions: Native},
		"offered-new-unset":    {Offer: Offered},
		"offered-new-legacy":   {Offer: Offered, NewSessions: Legacy},
		"offered-new-native":   {Offer: Offered, NewSessions: Native},
		"named-new-native":     {Offer: Offered, OfferedTo: []string{"example-named"}, NewSessions: Native},
		"not-offered-explicit": {Offer: NotOffered, NewSessions: Legacy},
	}
	native := map[string]bool{
		"offered-new-native/both":            true,
		"offered-new-native/an-unknown-word": true,
		"offered-new-unset/actor":            true,
		"offered-new-legacy/actor":           true,
		"offered-new-native/actor":           true,
		"offered-new-unset/actor-away":       true,
		"offered-new-legacy/actor-away":      true,
		"offered-new-native/actor-away":      true,
	}
	for setting, rules := range settings {
		t.Run(setting, func(t *testing.T) {
			for name, p := range programs {
				t.Run(name, func(t *testing.T) {
					row := setting + "/" + name
					want, wantTold := Legacy, Told{Path: Legacy}
					if native[row] {
						want, wantTold = Native, Told{Path: Native}
					}
					if name == "released" {
						wantTold = Told{}
					}
					request := TokenRequest{Session: row, Holder: owner, Programs: p.runs, Actor: p.actor, AwayFromHub: p.away}
					told := tell(t, s, rules, request)
					if told != wantTold {
						t.Fatalf("Tell = %+v, want %+v", told, wantTold)
					}
					stored(t, s, row, StoredNone)
					login := Login{Session: row, Holder: owner, Told: told, Programs: p.runs, Actor: p.actor}
					first := admit(t, s, rules, login)
					if first.Path != want || first.TwoSubscribes {
						t.Fatalf("the first connection = %+v, want all of %s", first, want)
					}
					later := Rules{Offer: Offered, NewSessions: Native}
					if native[row] || p.actor {
						later = Rules{}
					}
					login.Told = tell(t, s, later, request)
					if second := admit(t, s, later, login); second != first {
						t.Fatalf("after both settings changed the second connection = %+v, want %+v", second, first)
					}
					stored(t, s, row, string(want))
				})
			}
		})
	}
}

// A session that has no way to legacy starts on native on a stack that offers native at all, also where the
// stack names other sessions. Nothing but the stack's offer starts it there, and a stored path stays.
func TestASessionOfNativeAloneStartsThereWhereverTheStackOffersIt(t *testing.T) {
	s := fixture(t)
	named := []string{"example-named"}
	for name, c := range map[string]struct {
		rules Rules
		want  Path
	}{
		"offered to every session":             {Rules{Offer: Offered}, Native},
		"offered to another session":           {Rules{Offer: Offered, OfferedTo: named}, Native},
		"offered, with new sessions on legacy": {Rules{Offer: Offered, OfferedTo: named, NewSessions: Legacy}, Native},
		"not offered":                          {Rules{Offer: NotOffered, OfferedTo: named, NewSessions: Native}, Legacy},
		"unset":                                {Rules{}, Legacy},
	} {
		request := TokenRequest{Session: "example-session", Holder: owner, Programs: []Path{Native}, NativeAlone: true}
		if told := tell(t, s, c.rules, request); told.Path != c.want {
			t.Errorf("%s: Tell = %+v, want %s", name, told, c.want)
		}
		request.NativeAlone = false
		if told := tell(t, s, c.rules, request); told.Path != Legacy {
			t.Errorf("%s: for a session that can also run legacy Tell = %+v, want legacy", name, told)
		}
	}
	admit(t, s, Rules{Offer: Offered}, Login{Session: "example-stored", Holder: owner, Told: Told{Path: Legacy}, Programs: both})
	request := TokenRequest{Session: "example-stored", Holder: owner, Programs: []Path{Native}, NativeAlone: true}
	if told := tell(t, s, Rules{Offer: Offered}, request); told.Path != Legacy {
		t.Errorf("for a session that is on legacy Tell = %+v, want legacy", told)
	}
}

// A request whose token can still be refused leaves the session's row as it is. The first login by the
// token then says who holds the session and what its program can run.
func TestARequestThatStoresNothingLeavesThePathAsItIs(t *testing.T) {
	s, rules := fixture(t), Rules{Offer: Offered, NewSessions: Native}
	admit(t, s, rules, Login{Session: "example-session", Holder: "service:example-service", Told: Told{Path: Native}, Programs: both})
	row := func() (row string) {
		t.Helper()
		if err := s.Pool.QueryRow(t.Context(), `select holder || ' ' || programs::text from session_paths where session = 'example-session'`).Scan(&row); err != nil {
			t.Fatal(err)
		}
		return row
	}
	before := row()
	request := TokenRequest{Session: "example-session", Holder: owner, Programs: []Path{Native}, NativeAlone: true, StoresNothing: true}
	told := tell(t, s, rules, request)
	if after := row(); told.Path != Native || after != before {
		t.Errorf("Tell = %+v and the row is %q, want native and the row as before, %q", told, after, before)
	}
	admit(t, s, rules, Login{Session: "example-session", Holder: owner, Told: told, Programs: []Path{Native}})
	if after := row(); after != owner+" {native}" {
		t.Errorf("after the first login the row is %q, want %q", after, owner+" {native}")
	}
}

func TestATokenFromBeforeTheOfferStoresThePathThatItSays(t *testing.T) {
	s := fixture(t)
	request := TokenRequest{Session: "Example-Session", Holder: owner, Programs: both}
	told := tell(t, s, Rules{}, request)
	got := admit(t, s, Rules{Offer: Offered, NewSessions: Native}, Login{Session: request.Session, Holder: owner, Told: told, Programs: both})
	if got.Path != Legacy {
		t.Fatalf("the first connection = %+v, want legacy", got)
	}
	stored(t, s, "Example-Session", "legacy")
	stored(t, s, "example-session", StoredNone)
}

func TestATokenFromWhileTheOfferStoodStoresThePathThatItSays(t *testing.T) {
	s := fixture(t)
	request := TokenRequest{Session: "example-session", Holder: owner, Programs: both}
	told := tell(t, s, Rules{Offer: Offered, NewSessions: Native}, request)
	got := admit(t, s, Rules{}, Login{Session: request.Session, Holder: owner, Told: told, Programs: both})
	if got.Path != Native {
		t.Fatalf("the first connection = %+v, want native", got)
	}
}

// TestWhatIsToldOfALoginIsWhatTheLoginGets holds the two readers of a login's judgement together: the
// hub's own (Store.Admit) and the one that tells the others beside the stored path (Store.Stored).
func TestWhatIsToldOfALoginIsWhatTheLoginGets(t *testing.T) {
	const none = Path("")
	program := func(path Path, problem Problem, programs ...Path) Login {
		return Login{Holder: owner, Told: Told{Path: path, Problem: problem}, Programs: programs}
	}
	actor := func(path Path, problem Problem) Login {
		return Login{Holder: owner, Told: Told{Path: path, Problem: problem}, Actor: true}
	}
	for _, row := range []struct {
		name    string
		stored  Path
		rules   Rules
		login   Login
		refused string
		two     bool
		problem Problem
	}{
		{"on-legacy", Legacy, offered, program(Legacy, "", both...), "", false, ""},
		{"on-native", Native, offered, program(Native, "", both...), "", false, ""},
		{"new-on-legacy", none, offered, program(Legacy, "", Legacy), "", false, ""},
		{"new-on-native", none, offered, program(Native, "", both...), "", false, ""},
		{"new-on-a-path-that-it-cannot-run", none, offered, program(Native, ProgramTooOld, Legacy), RefusedGetNewToken, false, ""},
		{"silent-on-legacy", Legacy, offered, program("", ""), "", false, ""},
		{"silent-on-native", Native, offered, program("", ""), "", true, ProgramTooOld},
		{"too-old-on-native", Native, offered, program(Native, ProgramTooOld, Legacy), "", true, ProgramTooOld},
		{"moved-since-its-token", Native, offered, program(Legacy, "", both...), RefusedGetNewToken, false, ""},
		{"too-old-and-moved-since-its-token", Native, offered, program(Legacy, "", Legacy), RefusedGetNewToken, false, ""},
		{"moved-back-since-its-token", Legacy, offered, program(Native, "", both...), RefusedGetNewToken, false, ""},
		{"told-to-ask-again", Legacy, offered, program("", TryAgain, both...), RefusedGetNewToken, false, TryAgain},
		{"told-a-path-of-a-later-release", Legacy, offered, program("example-later", "", both...), RefusedGetNewToken, false, ""},
		{"told-a-path-of-a-later-release-and-new", none, offered, program("example-later", "", both...), RefusedGetNewToken, false, ""},
		{"actor-before-the-offer", Legacy, Rules{}, actor(Legacy, ""), "", false, ""},
		{"actor-with-a-token-from-before-the-offer", Legacy, offered, actor(Legacy, ""), RefusedGetNewToken, false, ""},
		{"actor-not-moved", Legacy, offered, actor(Native, NotMoved), RefusedNotMoved, false, NotMoved},
		{"actor-moved-since-its-token", Native, offered, actor(Native, NotMoved), "", false, ""},
		{"actor-with-a-token-that-says-nothing", Native, Rules{}, actor("", ""), RefusedGetNewToken, false, ""},
	} {
		t.Run(row.name, func(t *testing.T) {
			s := fixture(t)
			row.login.Session = "example-session"
			if row.stored != none {
				connect(t, s, row.login.Session, row.stored)
			}
			told, err := s.Stored(t.Context(), row.rules, row.login)
			told.Place = nil
			if err != nil || told != (Standing{Path: word(row.stored), Problem: row.problem, Refused: row.refused != ""}) {
				t.Errorf("Stored = %+v, %v; want %s with the problem %q, refused %t", told, err, word(row.stored), row.problem, row.refused != "")
			}
			if row.refused != "" {
				refuseLogin(t, s, row.rules, row.login, row.refused)
				return
			}
			if got := admit(t, s, row.rules, row.login); got.TwoSubscribes != row.two {
				t.Errorf("Admit = %+v, want the two subscribes alone: %t", got, row.two)
			}
		})
	}
}

func TestOnlyARequestThatNamesProgramsChangesThem(t *testing.T) {
	s := fixture(t)
	admit(t, s, offered, Login{Session: "example-session", Holder: owner})
	if got := read(t, s, "example-session").Programs; !reflect.DeepEqual(got, []Path{Legacy}) {
		t.Fatalf("a released program's connection stored the programs %v, want legacy alone", got)
	}
	tell(t, s, offered, TokenRequest{Session: "example-session", Holder: owner, Programs: []Path{Legacy, "example-later", Native}})
	tell(t, s, offered, TokenRequest{Session: "example-session", Holder: owner})
	if got := read(t, s, "example-session").Programs; !reflect.DeepEqual(got, both) {
		t.Fatalf("after a second token without the fields the programs are %v, want %v", got, both)
	}
	move(t, s, offered, change("example-session", 1, Legacy, Native))
}

func TestAPathThatCannotBeToldRefusesUntilItCanBeRead(t *testing.T) {
	for name, row := range map[string]struct{ spoil, mend string }{
		"no-table":        {`alter table session_paths rename to session_paths_away`, `alter table session_paths_away rename to session_paths`},
		"no-change-table": {`alter table session_path_changes rename to session_path_changes_away`, `alter table session_path_changes_away rename to session_path_changes`},
		"unknown-word": {`insert into session_paths (session, path, link, set_at, used_at)
			select session, 'example-later', repeat('ab', 32), now(), now() from unnest(array['example-program', 'example-released']) session`,
			`update session_paths set path = case session when 'example-program' then 'native' else 'legacy' end`},
		"unknown-word-of-a-change": {`insert into session_path_changes (session, place, transfer, from_path, to_path, link, at, from_path_ends, changed_by)
			select session, 1, session, 'legacy', 'example-later', repeat('ab', 32), now(), now(), 'example-operator'
				from unnest(array['example-program', 'example-released']) session`,
			`update session_path_changes set to_path = case session when 'example-program' then 'native' else 'legacy' end`},
	} {
		t.Run(name, func(t *testing.T) {
			s := fixture(t)
			rules := Rules{Offer: Offered, NewSessions: Native}
			request := TokenRequest{Session: "example-program", Holder: owner, Programs: both}
			exec(t, s, row.spoil)
			if told, err := s.Tell(t.Context(), rules, request); err == nil {
				t.Fatalf("Tell = %+v, want an error", told)
			}
			for _, l := range []Login{
				{Session: "example-program", Holder: owner, Told: Told{Path: Legacy}, Programs: both},
				{Session: "example-program", Holder: owner, Told: Told{Path: Native}, Programs: both},
				{Session: "example-released", Holder: owner},
			} {
				if admitted, refused, err := s.Admit(t.Context(), rules, l); err == nil {
					t.Fatalf("Admit(%+v) = %+v, refused %+v; want an error", l, admitted, refused)
				}
			}
			if got, err := s.Stored(t.Context(), rules, Login{Session: "example-program"}); err == nil {
				t.Fatalf("Stored = %+v, want an error", got)
			}
			state, err := s.Read(t.Context(), "example-program")
			if strings.HasPrefix(name, "unknown-word") {
				if err != nil || state.Path != StoredUnknown {
					t.Fatalf("Read = %+v, %v; want the path %q", state, err, StoredUnknown)
				}
			} else if err == nil {
				t.Fatalf("Read = %+v, want an error", state)
			}
			there := change("example-program", 1, Legacy, Native)
			there.After = logindb.NewID()
			for _, r := range []ChangeRequest{there, forANewLink("example-program", Legacy, there.After)} {
				if changed, refused, err := s.Change(t.Context(), offered, r); err == nil {
					t.Fatalf("Change(%+v) = %+v, refused %+v; want an error", r, changed, refused)
				}
			}
			exec(t, s, row.mend)
			told := tell(t, s, rules, request)
			if told != (Told{Path: Native}) {
				t.Fatalf("once the path can be read Tell = %+v, want native", told)
			}
			admit(t, s, rules, Login{Session: "example-program", Holder: owner, Told: told, Programs: both})
			if got := admit(t, s, rules, Login{Session: "example-released", Holder: owner}); got.Path != Legacy {
				t.Fatalf("a released client's token = %+v, want legacy", got)
			}
		})
	}
}

func TestATokenThatSaysTryAgainIsNeverAdmitted(t *testing.T) {
	s := fixture(t)
	login := Login{Session: "example-session", Holder: owner, Told: Told{Problem: TryAgain}, Programs: both}
	refuseLogin(t, s, offered, login, RefusedGetNewToken)
	stored(t, s, "example-session", StoredNone)
	connect(t, s, "example-session", Legacy)
	refuseLogin(t, s, offered, login, RefusedGetNewToken)
	refuseLogin(t, s, offered, Login{Session: "example-session", Holder: owner, Told: Told{Path: "example-later"}, Programs: both}, RefusedGetNewToken)
}

func TestAProgramThatCannotRunNativeGetsTheTwoSubscribesThere(t *testing.T) {
	s := fixture(t)
	native := connect(t, s, "example-session", Native)
	request := TokenRequest{Session: "example-session", Holder: owner, Programs: []Path{Legacy}}
	told := tell(t, s, offered, request)
	if told != (Told{Path: Native, Problem: ProgramTooOld}) {
		t.Fatalf("Tell = %+v, want native and program_too_old", told)
	}
	for name, l := range map[string]Login{
		"told":     {Session: "example-session", Holder: owner, Told: told, Programs: []Path{Legacy}},
		"released": {Session: "example-session", Holder: owner},
	} {
		if got := admit(t, s, offered, l); got != (Admission{Path: Native, Link: native.Link, TwoSubscribes: true}) {
			t.Fatalf("%s: Admit = %+v, want the two subscribes on native", name, got)
		}
	}
	stored(t, s, "example-session", "native")
	if got := connect(t, s, "example-session", Native); got != native {
		t.Fatalf("a program that can run native = %+v, want %+v", got, native)
	}
	refuseLogin(t, s, offered, Login{Session: "example-new", Holder: owner, Told: told, Programs: []Path{Legacy}}, RefusedGetNewToken)
	stored(t, s, "example-new", StoredNone)
}

func TestALoginIsAdmittedOnlyOnThePathThatItWasTold(t *testing.T) {
	s := fixture(t)
	connect(t, s, "example-session", Legacy)
	refuseLogin(t, s, offered, Login{Session: "example-session", Holder: owner, Told: Told{Path: Native}, Programs: both}, RefusedGetNewToken)
	move(t, s, offered, change("example-session", 1, Legacy, Native))
	refuseLogin(t, s, offered, Login{Session: "example-session", Holder: owner, Told: Told{Path: Legacy}, Programs: both}, RefusedGetNewToken)
	if told := tell(t, s, offered, TokenRequest{Session: "example-session", Holder: owner, Programs: both}); told != (Told{Path: Native}) {
		t.Fatalf("the next token says %+v, want native", told)
	}
	connect(t, s, "example-session", Native)
}

func TestAnActorIsRefusedOnLegacyWhereNativeIsOffered(t *testing.T) {
	s := fixture(t)
	request := TokenRequest{Session: "example-actor", Holder: "service:example-actor", Actor: true}
	login := func(told Told) Login {
		return Login{Session: request.Session, Holder: request.Holder, Told: told, Actor: true}
	}
	before := tell(t, s, Rules{}, request)
	if before != (Told{Path: Legacy}) {
		t.Fatalf("before the offer Tell = %+v, want legacy", before)
	}
	admit(t, s, Rules{}, login(before))
	admit(t, s, Rules{}, login(Told{}))
	told := tell(t, s, offered, request)
	if told != (Told{Path: Native, Problem: NotMoved}) {
		t.Fatalf("after the offer Tell = %+v, want native and not_moved", told)
	}
	refuseLogin(t, s, offered, login(told), RefusedNotMoved)
	refuseLogin(t, s, offered, login(before), RefusedGetNewToken)
	refuseLogin(t, s, offered, login(Told{}), RefusedGetNewToken)
	move(t, s, offered, change("example-actor", 1, Legacy, Native))
	if got := admit(t, s, offered, login(told)); got.Path != Native || got.TwoSubscribes {
		t.Fatalf("the same token after the move = %+v, want all of native", got)
	}
	for name, rules := range map[string]Rules{"offered": offered, "no longer offered": {}} {
		if got := tell(t, s, rules, request); got != (Told{Path: Native}) {
			t.Fatalf("%s: Tell = %+v, want native", name, got)
		}
		admit(t, s, rules, login(Told{Path: Native}))
		refuseLogin(t, s, rules, login(Told{}), RefusedGetNewToken)
	}
}

func TestANewActorsTokenFromBeforeTheOfferStoresNoPath(t *testing.T) {
	s := fixture(t)
	for _, told := range []Told{{Path: Legacy}, {}} {
		refuseLogin(t, s, offered, Login{Session: "example-actor", Told: told, Actor: true}, RefusedGetNewToken)
	}
	stored(t, s, "example-actor", StoredNone)
}

func TestAnActorIsMovedWhateverItsProgramSaid(t *testing.T) {
	s := fixture(t)
	for i, row := range []struct {
		name string
		says []Path
	}{{"nothing", nil}, {"legacy-alone", []Path{Legacy}}} {
		t.Run(row.name, func(t *testing.T) {
			move(t, s, Rules{}, ChangeRequest{Session: row.name, From: FromNone, To: string(Legacy), By: "example-operator", Operator: true})
			refuseChange(t, s, offered, change(row.name, i+1, Legacy, Native), RefusedProgramTooOld)
			tell(t, s, offered, TokenRequest{Session: row.name, Holder: "service:example-actor", Programs: row.says, Actor: true})
			refuseChange(t, s, Rules{}, change(row.name, i+3, Legacy, Native), RefusedNotOffered)
			move(t, s, offered, change(row.name, i+5, Legacy, Native))
			if got := read(t, s, row.name).Programs; !reflect.DeepEqual(got, both) {
				t.Fatalf("Read says that the actor can run %v, want %v", got, both)
			}
			var said []Path
			scan(t, s, &said, `select programs from session_paths where session = '`+row.name+`'`)
			if !reflect.DeepEqual(said, row.says) {
				t.Fatalf("the stored programs are %v, want what the program said, %v", said, row.says)
			}
		})
	}
	t.Run("a-login", func(t *testing.T) {
		admit(t, s, Rules{}, Login{Session: "example-login", Told: Told{Path: Legacy}, Programs: []Path{Legacy}, Actor: true})
		tell(t, s, offered, TokenRequest{Session: "example-login", Programs: []Path{Legacy}})
		move(t, s, offered, change("example-login", 9, Legacy, Native))
	})
}

func TestALegacyPathLapsesAfter33DaysAndANativeOneNever(t *testing.T) {
	opened := Rules{Offer: Offered, NewSessions: Native}
	t.Run("legacy-away-34-days", func(t *testing.T) {
		s := fixture(t)
		first := connect(t, s, "example-session", Legacy)
		away(t, s, "example-session", "32 days")
		stored(t, s, "example-session", "legacy")
		away(t, s, "example-session", "34 days")
		stored(t, s, "example-session", StoredNone)
		if told := tell(t, s, opened, TokenRequest{Session: "example-session", Holder: owner, Programs: both}); told != (Told{Path: Native}) {
			t.Fatalf("Tell = %+v, want the path of a new session, native", told)
		}
		if got := connect(t, s, "example-session", Native); got.Link == first.Link {
			t.Fatal("the new path kept the id of the lapsed one")
		}
		stored(t, s, "example-session", "native")
	})
	t.Run("legacy-connected-daily", func(t *testing.T) {
		s := fixture(t)
		first := connect(t, s, "example-session", Legacy)
		for day := range 40 {
			exec(t, s, `update session_paths set used_at = used_at - interval '25 hours'`)
			if got := connect(t, s, "example-session", Legacy); got != first {
				t.Fatalf("day %d: %+v, want the same path, %+v", day, got, first)
			}
		}
		stored(t, s, "example-session", "legacy")
		var before, after time.Time
		away(t, s, "example-session", "23 hours")
		scan(t, s, &before, `select used_at from session_paths`)
		connect(t, s, "example-session", Legacy)
		scan(t, s, &after, `select used_at from session_paths`)
		if !after.Equal(before) {
			t.Fatalf("a connection within a day renewed the time of use from %s to %s", before, after)
		}
	})
	t.Run("native-away-40-days", func(t *testing.T) {
		s := fixture(t)
		first := connect(t, s, "example-session", Native)
		away(t, s, "example-session", "40 days")
		stored(t, s, "example-session", "native")
		if got := connect(t, s, "example-session", Native); got != first {
			t.Fatalf("Admit = %+v, want %+v", got, first)
		}
	})
	t.Run("deleted-after-a-change-to-native", func(t *testing.T) {
		s := fixture(t)
		connect(t, s, "example-session", Legacy)
		moved := move(t, s, offered, change("example-session", 1, Legacy, Native))
		exec(t, s, `delete from session_paths`)
		stored(t, s, "example-session", "native")
		if told := tell(t, s, Rules{}, TokenRequest{Session: "example-session", Holder: owner, Programs: both}); told != (Told{Path: Native}) {
			t.Fatalf("Tell = %+v, want native", told)
		}
		refuseLogin(t, s, offered, Login{Session: "example-session", Holder: owner, Told: Told{Path: Legacy}, Programs: both}, RefusedGetNewToken)
		if got := connect(t, s, "example-session", Native); got.Link != moved.Change.Link {
			t.Fatalf("the path's id is %s, want the change's, %s", got.Link, moved.Change.Link)
		}
	})
	t.Run("moved-back-and-lapsed", func(t *testing.T) {
		s := fixture(t)
		connect(t, s, "example-session", Legacy)
		move(t, s, offered, change("example-session", 1, Legacy, Native))
		move(t, s, offered, change("example-session", 1, Native, Legacy))
		stored(t, s, "example-session", "legacy")
		away(t, s, "example-session", "34 days")
		stored(t, s, "example-session", StoredNone)
		if told := tell(t, s, opened, TokenRequest{Session: "example-session", Holder: owner, Programs: both}); told != (Told{Path: Native}) {
			t.Fatalf("Tell = %+v, want the path of a new session, native", told)
		}
	})
}

func TestWhoeverIsToldThePathIsToldThePlaceOfTheNewestChange(t *testing.T) {
	const session = "example-session"
	there, back := change(session, 1, Legacy, Native), change(session, 1, Native, Legacy)
	asks, actor := TokenRequest{Session: session, Holder: owner, Programs: both}, TokenRequest{Session: session, Holder: owner, Actor: true}
	kept := func(*testing.T, Store) {}
	gone := func(t *testing.T, s Store) { exec(t, s, `delete from session_paths`) }
	lapsed := func(t *testing.T, s Store) { away(t, s, session, "34 days") }
	restored := func(t *testing.T, s Store) { move(t, s, restoring, restore(session, 5, 5, Native)) }
	for _, row := range []struct {
		name    string
		changes []ChangeRequest
		then    func(*testing.T, Store)
		rules   Rules
		request TokenRequest
		told    Told
		stands  string
		place   *int64
	}{
		{"never-moved", nil, kept, offered, asks, Told{Path: Legacy, Place: new(int64(0))}, "legacy", new(int64(0))},
		{"no-path-yet", nil, gone, offered, asks, Told{Path: Legacy, Place: new(int64(0))}, StoredNone, new(int64(0))},
		{"moved-there", []ChangeRequest{there}, kept, offered, asks, Told{Path: Native, Place: new(int64(1))}, "native", new(int64(1))},
		{"moved-there-and-back", []ChangeRequest{there, back}, kept, offered, asks, Told{Path: Legacy, Place: new(int64(2))}, "legacy", new(int64(2))},
		{"moved-there-and-its-row-is-gone", []ChangeRequest{there}, gone, offered, asks, Told{Path: Native, Place: new(int64(1))}, "native", new(int64(1))},
		{"moved-there-and-back-and-its-row-lapsed", []ChangeRequest{there, back}, lapsed, offered, asks, Told{Path: Legacy, Place: new(int64(2))}, StoredNone, new(int64(2))},
		{"restored-with-its-fifth-change-alone", nil, restored, offered, asks, Told{Path: Native, Place: new(int64(5))}, "native", new(int64(5))},
		{"an-actor-that-is-not-moved", nil, kept, offered, actor, Told{Path: Native, Problem: NotMoved}, "legacy", new(int64(0))},
		{"an-actor-that-moved-there-and-back", []ChangeRequest{there, back}, kept, offered, actor, Told{Path: Native, Problem: NotMoved}, "legacy", new(int64(2))},
		{"an-actor-that-moved-there-and-back-where-native-is-not-offered", []ChangeRequest{there, back}, kept, Rules{}, actor, Told{Path: Legacy, Place: new(int64(2))}, "legacy", new(int64(2))},
		{"a-request-that-says-nothing-of-its-program", []ChangeRequest{there}, kept, offered, TokenRequest{Session: session, Holder: owner}, Told{}, "native", new(int64(1))},
		{"a-restore", []ChangeRequest{there}, kept, restoring, asks, Told{Problem: TryAgain}, StoredUnknown, nil},
	} {
		t.Run(row.name, func(t *testing.T) {
			s := fixture(t)
			connect(t, s, session, Legacy)
			for _, r := range row.changes {
				move(t, s, offered, r)
			}
			row.then(t, s)
			told, err := s.Tell(t.Context(), row.rules, row.request)
			if err != nil || !reflect.DeepEqual(told, row.told) {
				t.Errorf("Tell = %+v with the place %s, %v; want %+v with %s", told, shownPlace(told.Place), err, row.told, shownPlace(row.told.Place))
			}
			stands, err := s.Stored(t.Context(), row.rules, Login{Session: session})
			if err != nil || stands.Path != row.stands || !reflect.DeepEqual(stands.Place, row.place) {
				t.Errorf("Stored = %q with the place %s, %v; want %q with %s", stands.Path, shownPlace(stands.Place), err, row.stands, shownPlace(row.place))
			}
		})
	}
}

func shownPlace(place *int64) string {
	if place == nil {
		return "not known"
	}
	return strconv.FormatInt(*place, 10)
}

func inAZoneWhoseSummerTimeEndedTenDaysAgo(t *testing.T, s Store) Store {
	t.Helper()
	dayWithoutLeapDay := func(ago time.Duration) int {
		at := time.Now().Add(-ago)
		return time.Date(2001, at.Month(), min(at.Day(), 28), 0, 0, 0, 0, time.UTC).YearDay()
	}
	config := s.Pool.Config()
	config.ConnConfig.RuntimeParams["timezone"] = fmt.Sprintf("WWW0SSS,J%d,J%d", dayWithoutLeapDay(120*24*time.Hour), dayWithoutLeapDay(10*24*time.Hour))
	pool, err := pgxpool.NewWithConfig(t.Context(), config)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(pool.Close)
	there := Store{Pool: pool, Schema: s.Schema}
	var longer bool
	scan(t, there, &longer, `select now() - interval '33 days' = now() - interval '793 hours'`)
	if !longer {
		t.Fatal("33 days are 792 hours in this zone, so this run shows nothing")
	}
	return there
}

func TestAnOldPathLapsesAfterTheSameTimeInEachTimeZone(t *testing.T) {
	const session = "example-session"
	s := fixture(t)
	link := connect(t, s, session, Legacy).Link
	there := inAZoneWhoseSummerTimeEndedTenDaysAgo(t, s)
	for span, want := range map[string]string{"791:30:00": string(Legacy), "792:30:00": StoredNone} {
		away(t, s, session, span)
		if got := read(t, there, session); got.Path != want {
			t.Errorf("%s after its last use the path is read as %q, want %q", span, got.Path, want)
		}
		if got, err := there.Stored(t.Context(), offered, Login{Session: session}); err != nil || got.Path != want {
			t.Errorf("%s after its last use the path is told as %q (%v), want %q", span, got.Path, err, want)
		}
	}
	away(t, s, session, "792:30:00")
	refuseExactly(t, there, offered, forANewLink(session, Legacy, link), RefusedNoPath)
}

func TestTheSweepLeavesEveryPathThatCounts(t *testing.T) {
	s := fixture(t)
	for session, path := range map[string]Path{"example-lapsed": Legacy, "example-live": Legacy, "example-native": Native} {
		connect(t, s, session, path)
	}
	away(t, s, "example-lapsed", "34 days")
	away(t, s, "example-live", "32 days")
	away(t, s, "example-native", "40 days")
	if err := s.Sweep(t.Context()); err != nil {
		t.Fatal(err)
	}
	var left []string
	scan(t, s, &left, `select array_agg(session order by session) from session_paths`)
	if want := []string{"example-live", "example-native"}; !reflect.DeepEqual(left, want) {
		t.Fatalf("the sweep left %v, want %v", left, want)
	}
}

func TestTheSweepDeletesNoMoreAtATimeThanItAsksFor(t *testing.T) {
	s := fixture(t, storetest.SubqueryAgainForEachRow...)
	exec(t, s, `insert into session_paths (session, path, link, set_at, used_at)
		select 'ses_' || n, 'legacy', n::text, now(), now() - interval '34 days' from generate_series(1, 1500) n`)
	deleted := storetest.CountDeletes(t, s.Pool, "session_paths")
	if err := s.Sweep(testwait.Context(t)); err != nil {
		t.Fatal(err)
	}
	if each, want := deleted(), []int{1000, 500}; !reflect.DeepEqual(each, want) {
		t.Fatalf("of 1500 paths that count as none the sweep deleted %v at a time, want %v", each, want)
	}
}

func TestTheOperatorsStepStoresLegacyOnlyWhereNoPathCounts(t *testing.T) {
	s := fixture(t)
	connect(t, s, "example-legacy", Legacy)
	connect(t, s, "example-native", Native)
	connect(t, s, "example-lapsed", Legacy)
	away(t, s, "example-lapsed", "34 days")
	connect(t, s, "example-moved", Legacy)
	move(t, s, offered, change("example-moved", 1, Legacy, Native))
	exec(t, s, `delete from session_paths where session = 'example-moved'`)
	connect(t, s, "example-moved-back", Legacy)
	move(t, s, offered, change("example-moved-back", 2, Legacy, Native))
	move(t, s, offered, change("example-moved-back", 2, Native, Legacy))
	exec(t, s, `delete from session_paths where session = 'example-moved-back'`)
	for session, want := range map[string]Path{
		"example-unknown": Legacy, "example-legacy": Legacy, "example-native": Native,
		"example-lapsed": Legacy, "example-moved": Native, "example-moved-back": Legacy,
	} {
		t.Run(session, func(t *testing.T) {
			changes := read(t, s, session).Changes
			var link string
			for turn := range 2 {
				got := move(t, s, Rules{}, ChangeRequest{Session: session, From: FromNone, To: string(Legacy), By: "example-operator", Operator: true})
				if !reflect.DeepEqual(got, Changed{Path: string(want)}) {
					t.Fatalf("step %d = %+v, want %s and no change", turn+1, got, want)
				}
				stored(t, s, session, string(want))
				if session == "example-moved" {
					continue
				}
				last := link
				scan(t, s, &link, `select link from session_paths where session = $1`, session)
				checkLink(t, link)
				if turn == 1 && link != last {
					t.Fatal("the second step stored the path again")
				}
			}
			if got := read(t, s, session).Changes; !reflect.DeepEqual(got, changes) {
				t.Fatalf("the step changed the record from %+v to %+v", changes, got)
			}
		})
	}
}

func TestASuccessorStartsWhereTheSessionThatItReplacesIs(t *testing.T) {
	s := fixture(t)
	const other, service = "person:example-other", "service:example-fleet"
	connect(t, s, "example-native", Native)
	connect(t, s, "example-legacy", Legacy)
	admit(t, s, offered, Login{Session: "example-others", Holder: other, Told: Told{Path: Native}, Programs: both})
	admit(t, s, offered, Login{Session: "example-others-legacy", Holder: other, Told: Told{Path: Legacy}, Programs: both})
	admit(t, s, offered, Login{Session: "example-services", Holder: service, Told: Told{Path: Native}, Programs: both})
	move(t, s, Rules{}, ChangeRequest{Session: "example-stepped", From: FromNone, To: string(Legacy), By: "example-operator", Operator: true})
	tell(t, s, offered, TokenRequest{Session: "example-stepped", Holder: owner, Programs: both})
	move(t, s, offered, change("example-stepped", 1, Legacy, Native))
	exec(t, s, `insert into oauth_session_bindings (session, principal, expires_at) values ('example-native', 'account:example-shared-machine', now() + interval '1 day')`)
	names := func(before int) []string {
		var out []string
		for i := range before {
			out = append(out, "example-never-connected-"+string(rune('a'+i)))
		}
		return append(out, "example-native")
	}
	for _, row := range []struct {
		name     string
		replaces []string
		holder   string
		programs []Path
		rules    Rules
		want     Path
	}{
		{"same-person", names(0), owner, both, offered, Native},
		{"same-person-by-another-sign-in", names(0), HolderOf("example-owner", "example-service"), both, offered, Native},
		{"same-person-in-other-capitals", names(0), HolderOf("Example-Owner", ""), both, offered, Native},
		{"behind-one-that-never-connected", names(1), owner, both, offered, Native},
		{"behind-another-persons", []string{"example-others", "example-native"}, owner, both, offered, Native},
		{"behind-another-persons-on-legacy", []string{"example-others-legacy", "example-native"}, owner, both, offered, Native},
		{"behind-a-newer-one-on-legacy", []string{"example-legacy", "example-native"}, owner, both, offered, Legacy},
		{"the-sixteenth-name", names(15), owner, both, offered, Native},
		{"the-seventeenth-name", names(16), owner, both, offered, Legacy},
		{"after-the-operators-step", []string{"example-stepped"}, owner, both, offered, Native},
		{"no-longer-offered", names(0), owner, both, Rules{}, Native},
		{"a-program-that-cannot-run-it", names(0), owner, []Path{Legacy}, offered, Legacy},
		{"another-person", names(0), other, both, offered, Legacy},
		{"same-service", []string{"example-services"}, service, both, offered, Native},
		{"another-service", []string{"example-services"}, "service:example-other", both, offered, Legacy},
		{"an-unknown-session", []string{"example-unknown"}, other, both, offered, Legacy},
		{"a-request-without-a-person", names(0), "", both, offered, Legacy},
		{"legacy-and-the-setting-at-native", []string{"example-legacy"}, owner, both, Rules{Offer: Offered, NewSessions: Native}, Native},
	} {
		t.Run(row.name, func(t *testing.T) {
			request := TokenRequest{Session: "successor-" + row.name, Holder: row.holder, Programs: row.programs, Replaces: row.replaces}
			for range 2 {
				if told := tell(t, s, row.rules, request); told != (Told{Path: row.want}) {
					t.Fatalf("Tell = %+v, want %s", told, row.want)
				}
			}
			stored(t, s, request.Session, StoredNone)
			got := admit(t, s, row.rules, Login{Session: request.Session, Holder: row.holder, Told: Told{Path: row.want}, Programs: row.programs})
			if got.Path != row.want || got.TwoSubscribes {
				t.Fatalf("Admit = %+v, want all of %s", got, row.want)
			}
		})
	}
}

func TestAPersonTakesThePlaceOfAServiceBehindASession(t *testing.T) {
	const machine, other = "service:example-fleet", "person:example-other"
	startsNative := Rules{Offer: Offered, NewSessions: Native}
	for _, row := range []struct {
		name          string
		holders       []string
		same, another string
	}{
		{"a-person-after-the-machine", []string{machine, owner}, owner, machine},
		{"the-machine-again-after-the-person", []string{machine, owner, machine}, owner, machine},
		{"another-person-after-the-person", []string{owner, other}, owner, other},
	} {
		t.Run(row.name, func(t *testing.T) {
			s := fixture(t)
			for i, holder := range row.holders {
				if told := tell(t, s, startsNative, TokenRequest{Session: "example-session", Holder: holder, Programs: both}); told != (Told{Path: Native}) {
					t.Fatalf("token request %d is told %+v, want native", i+1, told)
				}
				admit(t, s, startsNative, Login{Session: "example-session", Holder: holder, Told: Told{Path: Native}, Programs: both})
			}
			for holder, want := range map[string]Path{row.same: Native, row.another: Legacy} {
				told := tell(t, s, offered, TokenRequest{Session: "example-successor", Holder: holder, Programs: both, Replaces: []string{"example-session"}})
				if told != (Told{Path: want}) {
					t.Errorf("the next session of %s is told %+v, want %s", holder, told, want)
				}
			}
		})
	}
}

func TestASuccessorReadsNoPathOfAnotherPersonsSession(t *testing.T) {
	s := fixture(t)
	connect(t, s, "example-session", Native)
	exec(t, s, `update session_paths set path = 'example-later'`)
	request := TokenRequest{Session: "example-successor", Holder: "person:example-other", Programs: both, Replaces: []string{"example-session"}}
	if told := tell(t, s, offered, request); told != (Told{Path: Legacy}) {
		t.Fatalf("Tell = %+v, want the answer for an unknown name, legacy", told)
	}
	request.Holder = owner
	for _, word := range []string{"", "example-later"} {
		exec(t, s, `update session_paths set path = $1`, word)
		if told, err := s.Tell(t.Context(), offered, request); err == nil {
			t.Fatalf("for its own person and the stored word %q Tell = %+v, want an error", word, told)
		}
	}
	alone := request
	alone.Programs = []Path{Legacy}
	if told := tell(t, s, offered, alone); told != (Told{Path: Legacy}) {
		t.Fatalf("for a program that can run legacy alone Tell = %+v, want legacy", told)
	}
	stored(t, s, "example-successor", StoredNone)
	exec(t, s, `update session_paths set path = 'native'`)
	if told := tell(t, s, offered, request); told != (Told{Path: Native}) {
		t.Fatalf("once the older session's path is known Tell = %+v, want native", told)
	}
}

func TestASessionThatNativeCannotNameStaysOnLegacy(t *testing.T) {
	s := fixture(t)
	connect(t, s, "example-native", Native)
	for _, row := range []struct {
		name    string
		rules   Rules
		request TokenRequest
	}{
		{"a-new-session", Rules{Offer: Offered, NewSessions: Native}, TokenRequest{Session: "example:new", Holder: owner, Programs: both}},
		{"an-actor", offered, TokenRequest{Session: "example@actor", Holder: "service:example-actor", Actor: true}},
		{"a-successor-of-one-on-native", offered, TokenRequest{Session: "example+successor", Holder: owner, Programs: both, Replaces: []string{"example-native"}}},
	} {
		t.Run(row.name, func(t *testing.T) {
			session := row.request.Session
			told := tell(t, s, row.rules, row.request)
			if told != (Told{Path: Legacy}) {
				t.Fatalf("Tell = %+v, want legacy", told)
			}
			got := admit(t, s, row.rules, Login{Session: session, Holder: row.request.Holder, Told: told, Programs: row.request.Programs, Actor: row.request.Actor})
			if got.Path != Legacy || got.TwoSubscribes {
				t.Fatalf("Admit = %+v, want all of legacy", got)
			}
			refuseChange(t, s, row.rules, change(session, 1, Legacy, Native), RefusedNotOffered)
		})
	}
	t.Run("a-restore", func(t *testing.T) {
		restoring := Rules{Offer: Restoring}
		refuseExactly(t, s, restoring, restore("example:restored", 0, 0, Native), RefusedInvalid)
		refuseExactly(t, s, restoring, restore("example:restored", 1, 1, Native), RefusedInvalid)
		move(t, s, restoring, restore("example:restored", 0, 0, Legacy))
	})
}

func TestAnOfferHoldsForTheSessionsThatItNames(t *testing.T) {
	s := fixture(t)
	rules := Rules{Offer: Offered, OfferedTo: []string{"example-first", "Example-Named"}}
	connect(t, s, "Example-Named", Legacy)
	connect(t, s, "example-named", Legacy)
	move(t, s, rules, change("Example-Named", 1, Legacy, Native))
	refuseChange(t, s, rules, change("example-named", 2, Legacy, Native), RefusedNotOffered)
	for range 2 {
		told := tell(t, s, rules, TokenRequest{Session: "example-actor", Holder: "service:example-actor", Actor: true})
		if told != (Told{Path: Legacy}) {
			t.Fatalf("an actor that the offer does not name is told %+v, want legacy", told)
		}
		admit(t, s, rules, Login{Session: "example-actor", Holder: "service:example-actor", Told: told, Actor: true})
	}
	told := tell(t, s, rules, TokenRequest{Session: "example-successor", Holder: owner, Programs: both, Replaces: []string{"Example-Named"}})
	if told != (Told{Path: Native}) {
		t.Fatalf("a successor of the named session is told %+v, want native", told)
	}
}

func TestARestoreAdmitsNobodyAndStillLearnsOfEachSession(t *testing.T) {
	s := fixture(t)
	restoring := Rules{Offer: Restoring, OfferedTo: []string{"example-session"}, NewSessions: Native}
	step := func(session string) {
		move(t, s, restoring, ChangeRequest{Session: session, From: FromNone, To: string(Legacy), By: "example-operator", Operator: true})
	}
	step("example-session")
	step("example-actor")
	step("example-released")
	for _, row := range []struct {
		request TokenRequest
		want    Told
	}{
		{TokenRequest{Session: "example-session", Holder: owner, Programs: both}, Told{Problem: TryAgain}},
		{TokenRequest{Session: "example-new", Holder: owner, Programs: both}, Told{Problem: TryAgain}},
		{TokenRequest{Session: "example-actor", Holder: owner, Actor: true}, Told{Problem: TryAgain}},
		{TokenRequest{Session: "example-released", Holder: owner}, Told{}},
	} {
		if told := tell(t, s, restoring, row.request); told != row.want {
			t.Fatalf("Tell(%+v) = %+v, want %+v", row.request, told, row.want)
		}
		for _, told := range []Told{{}, {Path: Legacy}, {Path: Native}, {Problem: TryAgain}} {
			refuseLogin(t, s, restoring, Login{Session: row.request.Session, Holder: owner, Told: told, Programs: row.request.Programs, Actor: row.request.Actor}, RefusedTryAgain)
		}
		if got, err := s.Stored(t.Context(), restoring, Login{Session: row.request.Session, Told: row.want}); err != nil || got != (Standing{Path: StoredUnknown, Problem: TryAgain}) {
			t.Fatalf("Stored(%s) = %+v, %v; want %q with try_again", row.request.Session, got, err, StoredUnknown)
		}
	}
	stored(t, s, "example-new", StoredNone)
	if got := read(t, s, "example-session"); got.Path != "legacy" || !reflect.DeepEqual(got.Programs, both) {
		t.Fatalf("Read = %+v, want legacy and what the program said", got)
	}
	var known int
	scan(t, s, &known, `select count(*) from session_paths where holder = $1`, owner)
	if known != 3 {
		t.Fatalf("%d sessions have their person, want 3", known)
	}
}

func TestTheDatabaseHasOneKeyForTheLabels(t *testing.T) {
	s := fixture(t)
	var sizes []int
	scan(t, s, &sizes, `select array_agg(octet_length(key)) from connection_label_key`)
	if !reflect.DeepEqual(sizes, []int{32}) {
		t.Fatalf("the keys have the sizes %v, want one of 32 bytes", sizes)
	}
	if _, err := s.Pool.Exec(t.Context(), `insert into connection_label_key (id, key) values (true, sha256('example'))`); err == nil {
		t.Fatal("the database took a second key")
	}
}
