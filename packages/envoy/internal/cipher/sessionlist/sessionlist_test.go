package sessionlist

import (
	"context"
	"errors"
	"net/url"
	"reflect"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/cipher/logindb"
	"github.com/sjawhar/envoy/internal/cipher/oauthwire"
	"github.com/sjawhar/envoy/internal/cipher/sessionpath"
	"github.com/sjawhar/envoy/internal/cipher/store/storetest"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/testpool"
)

const session = "Example-Session"

var held = List{Access: "person", Projects: []string{"ACME", "PRIV"}, Identity: "person:example-owner"}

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

func hold(t *testing.T, s Store, l List, lasts time.Duration) string {
	t.Helper()
	id, differs, err := s.Hold(testwait.Context(t), session, l, lasts)
	if err != nil || id == "" || differs != nil {
		t.Fatalf("Hold(%+v) = %q, %q, %v; want it held", l, id, differs, err)
	}
	return id
}

func refused(t *testing.T, s Store, l List, want ...string) {
	t.Helper()
	before := stored(t, s)
	id, differs, err := s.Hold(testwait.Context(t), session, l, time.Hour)
	if err != nil || id != "" || !reflect.DeepEqual(differs, want) {
		t.Fatalf("Hold(%+v) = %q, %q, %v; want it refused for %q", l, id, differs, err, want)
	}
	if after := stored(t, s); after != before {
		t.Fatalf("a refused list changed the stored one from %s to %s", before, after)
	}
	if told, err := s.Differs(testwait.Context(t), session, l); err != nil || !reflect.DeepEqual(told, want) {
		t.Fatalf("Differs(%+v) = %q, %v; want %q", l, told, err, want)
	}
}

func stored(t *testing.T, s Store) string {
	t.Helper()
	var row string
	if err := s.Pool.QueryRow(t.Context(), `select coalesce(string_agg(l::text, ' '), '') from session_lists l`).Scan(&row); err != nil {
		t.Fatal(err)
	}
	return row
}

func exec(t *testing.T, s Store, sql string, args ...any) {
	t.Helper()
	if _, err := s.Pool.Exec(t.Context(), sql, args...); err != nil {
		t.Fatal(err)
	}
}

func pass(t *testing.T, s Store, span time.Duration) {
	t.Helper()
	exec(t, s, `update session_lists set ends_at = ends_at - $1::interval`, span)
}

func TestWhileAListIsHeldOnlyTheSameOneIsTaken(t *testing.T) {
	t.Parallel()
	s := fixture(t)
	id := hold(t, s, held, 10*time.Minute)
	for name, l := range map[string]List{
		"again":            held,
		"in-another-order": {Access: held.Access, Projects: []string{"PRIV", "ACME", "PRIV"}, Identity: held.Identity},
	} {
		if again := hold(t, s, l, 10*time.Minute); again != id {
			t.Errorf("%s: the id is %s, want the stored list's %s", name, again, id)
		}
		if differs, err := s.Differs(t.Context(), session, l); err != nil || differs != nil {
			t.Errorf("%s: Differs = %q, %v; want nothing", name, differs, err)
		}
	}
	for want, l := range map[string]List{
		DiffersInProjects: {Access: held.Access, Projects: held.Projects[:1], Identity: held.Identity},
		DiffersInAccess:   {Access: "projects", Projects: held.Projects, Identity: held.Identity},
		DiffersInIdentity: {Access: held.Access, Projects: held.Projects, Identity: "person:example-other"},
	} {
		refused(t, s, l, want)
	}
	refused(t, s, List{Access: "none", Identity: "service:example"}, DiffersInProjects, DiffersInAccess, DiffersInIdentity)
}

const holdBeforeTheStamp = `insert into session_lists as held (session, id, access, projects, identity, ends_at)
	values ($1, $2, $3, $4, $5, clock_timestamp() + $6::interval)
	on conflict (session) do update set
		id = case when (held.access = excluded.access and held.projects = excluded.projects and held.identity = excluded.identity) then held.id else excluded.id end,
		access = excluded.access, projects = excluded.projects, identity = excluded.identity,
		ends_at = case when (held.access = excluded.access and held.projects = excluded.projects and held.identity = excluded.identity)
			then greatest(held.ends_at, excluded.ends_at) else excluded.ends_at end
	where (held.access = excluded.access and held.projects = excluded.projects and held.identity = excluded.identity) or held.ends_at <= clock_timestamp()
	returning id`

func TestEachAdmissionToAListAloneMovesItsStamp(t *testing.T) {
	t.Parallel()
	other := List{Access: held.Access, Projects: []string{"OTHER"}, Identity: held.Identity}
	for name, admit := range map[string]func(t *testing.T, s Store, l List, lasts time.Duration) string{
		"this-release": func(t *testing.T, s Store, l List, lasts time.Duration) string {
			id, _, err := s.Hold(testwait.Context(t), session, l, lasts)
			if err != nil {
				t.Fatal(err)
			}
			return id
		},
		"an-older-release": func(t *testing.T, s Store, l List, lasts time.Duration) string {
			var id string
			err := s.Pool.QueryRow(t.Context(), holdBeforeTheStamp, session, logindb.NewID(), l.Access, l.projects(), l.Identity, lasts+reserve).Scan(&id)
			if err != nil && !errors.Is(err, pgx.ErrNoRows) {
				t.Fatal(err)
			}
			return id
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			s := fixture(t)
			type row struct {
				id, stamp string
				ends      time.Time
			}
			read := func() (r row) {
				t.Helper()
				if err := s.Pool.QueryRow(t.Context(), `select id, stamp::text, ends_at from session_lists where session = $1`, session).Scan(&r.id, &r.stamp, &r.ends); err != nil {
					t.Fatal(err)
				}
				return r
			}
			first := admit(t, s, held, 10*time.Minute)

			before := read()
			inserted := before.stamp
			if id := admit(t, s, other, time.Hour); id != "" {
				t.Fatalf("another list got in with the id %s while the first was held", id)
			}
			if after := read(); after != before {
				t.Errorf("a refused login changed the row from %+v to %+v", before, after)
			}

			admit(t, s, held, time.Minute)
			if after := read(); after.id != first || !after.ends.Equal(before.ends) || after.stamp == before.stamp {
				t.Errorf("a login by the same list that ends sooner changed the row from %+v to %+v, want another stamp alone", before, after)
			}

			pass(t, s, time.Hour)
			before = read()
			admit(t, s, held, 10*time.Minute)
			if after := read(); after.id != first || after.stamp == before.stamp {
				t.Errorf("a login by the same list after its end changed the row from %+v to %+v, want the same id and another stamp", before, after)
			}

			pass(t, s, time.Hour)
			before = read()
			admit(t, s, other, 10*time.Minute)
			if after := read(); after.id == first || after.stamp == before.stamp {
				t.Errorf("the other list changed the row from %+v to %+v, want another id and another stamp", before, after)
			}

			pass(t, s, time.Hour)
			before = read()
			if err := s.Sweep(t.Context()); err != nil {
				t.Fatal(err)
			}
			admit(t, s, other, 10*time.Minute)
			if after := read(); after.stamp == before.stamp || after.stamp == inserted {
				t.Errorf("the row after a sweep has the stamp %s, which an earlier row of the session had", after.stamp)
			}
		})
	}
}

func TestAHeldListHasTheAuthorityOfTheSignIn(t *testing.T) {
	t.Parallel()
	for name, answer := range map[string]oauthwire.Introspection{
		"a person":                     {Person: "ada@example.com", ProjectScope: "person", Projects: []string{"P", "Q"}},
		"the own service of a machine": {Service: "example-fleet", ProjectScope: "named", Projects: []string{"P"}},
		"a pod's account":              {Service: "system:serviceaccount:example-ns:example-job", ProjectScope: "public", Projects: []string{"P"}},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			if got, want := Of(answer).Subject(), sessionpath.RightOf(t.Context(), answer, nil).Subject; !reflect.DeepEqual(got, want) {
				t.Errorf("the held list has the authority %+v, and the sign-in %+v", got, want)
			}
		})
	}
}

func TestAnEmptyListIsAList(t *testing.T) {
	t.Parallel()
	s := fixture(t)
	empty := List{Access: held.Access, Identity: held.Identity}
	id := hold(t, s, empty, time.Minute)
	if again := hold(t, s, List{Access: held.Access, Projects: []string{}, Identity: held.Identity}, time.Minute); again != id {
		t.Fatalf("the same empty list has the id %s and then %s", id, again)
	}
	refused(t, s, held, DiffersInProjects)
}

func TestAnotherListIsTakenOnceTheLastLoginAndTheReserveAreOver(t *testing.T) {
	t.Parallel()
	other := List{Access: held.Access, Projects: []string{"OTHER"}, Identity: held.Identity}
	const login, oneLoginHolds, shortLoginHolds = 10 * time.Minute, 12 * time.Minute, 5 * time.Minute
	for _, row := range []struct {
		name   string
		logins func(t *testing.T, s Store)
		left   time.Duration
	}{
		{"one-login", func(t *testing.T, s Store) { hold(t, s, held, login) }, oneLoginHolds},
		{"a-second-login-five-minutes-later", func(t *testing.T, s Store) {
			hold(t, s, held, login)
			pass(t, s, 5*time.Minute)
			hold(t, s, held, login)
		}, oneLoginHolds},
		{"a-login-with-a-token-that-ends-sooner", func(t *testing.T, s Store) { hold(t, s, held, 3*time.Minute) }, shortLoginHolds},
		{"such-a-login-after-a-longer-one", func(t *testing.T, s Store) {
			hold(t, s, held, login)
			hold(t, s, held, 3*time.Minute)
		}, oneLoginHolds},
	} {
		t.Run(row.name, func(t *testing.T) {
			s := fixture(t)
			row.logins(t, s)
			first := hold(t, s, held, time.Nanosecond)
			pass(t, s, row.left-time.Minute)
			refused(t, s, other, DiffersInProjects)
			pass(t, s, time.Minute)
			second := hold(t, s, other, login)
			if second == first {
				t.Fatal("the next list has the id of the one before")
			}
			refused(t, s, held, DiffersInProjects)
		})
	}
}

type answer struct {
	id      string
	differs []string
	err     error
}

func start(t *testing.T, s Store, l List) <-chan answer {
	t.Helper()
	done := make(chan answer, 1)
	go func() {
		id, differs, err := s.Hold(t.Context(), session, l, time.Minute)
		done <- answer{id, differs, err}
	}()
	return done
}

func lock(t *testing.T, s Store, sql string) pgx.Tx {
	t.Helper()
	tx, err := s.Pool.Begin(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = tx.Rollback(context.Background()) })
	if _, err := tx.Exec(t.Context(), sql); err != nil {
		t.Fatal(err)
	}
	return tx
}

func TestOfTwoFirstLoginsAtOnceOneListIsHeld(t *testing.T) {
	t.Parallel()
	other := List{Access: held.Access, Projects: []string{"OTHER"}, Identity: held.Identity}
	for name, second := range map[string]List{"another": other, "the-same": held} {
		t.Run(name, func(t *testing.T) {
			s := fixture(t)
			table := lock(t, s, `lock table session_lists in share mode`)
			logins := []<-chan answer{start(t, s, held), start(t, s, second)}
			storetest.AwaitLockWaiters(t, s.Pool, table, 2)
			if err := table.Rollback(t.Context()); err != nil {
				t.Fatal(err)
			}
			var ids []string
			var differs [][]string
			for _, login := range logins {
				got := testwait.Receive(t, "a first login", login)
				if got.err != nil {
					t.Fatal(got.err)
				}
				if got.id != "" {
					ids = append(ids, got.id)
				} else {
					differs = append(differs, got.differs)
				}
			}
			if name == "the-same" {
				if len(ids) != 2 || ids[0] != ids[1] {
					t.Fatalf("two logins with one list have the ids %q, and %q differ; want one id for both", ids, differs)
				}
				return
			}
			if len(ids) != 1 || !reflect.DeepEqual(differs, [][]string{{DiffersInProjects}}) {
				t.Fatalf("the ids are %q and %q differ, want one list held and the other refused", ids, differs)
			}
		})
	}
}

func TestTheSweepDeletesTheListsThatAreOverAlone(t *testing.T) {
	t.Parallel()
	s := fixture(t)
	hold(t, s, held, time.Minute)
	if err := s.Sweep(t.Context()); err != nil {
		t.Fatal(err)
	}
	refused(t, s, List{Access: held.Access, Identity: held.Identity}, DiffersInProjects)
	pass(t, s, time.Hour)

	login := lock(t, s, `update session_lists set ends_at = now() + interval '1 hour'`)
	if err := s.Sweep(testwait.Context(t)); err != nil {
		t.Fatalf("a sweep while a login renews its list: %v, want it to wait for nothing", err)
	}
	if err := login.Commit(t.Context()); err != nil {
		t.Fatal(err)
	}
	refused(t, s, List{Access: held.Access, Identity: held.Identity}, DiffersInProjects)

	pass(t, s, 2*time.Hour)
	if err := s.Sweep(t.Context()); err != nil {
		t.Fatal(err)
	}
	if rows := stored(t, s); rows != "" {
		t.Fatalf("after the sweep the table holds %s, want nothing", rows)
	}
}

func TestTheSweepDeletesNoMoreAtATimeThanItAsksFor(t *testing.T) {
	t.Parallel()
	s := fixture(t, storetest.SubqueryAgainForEachRow...)
	exec(t, s, `insert into session_lists (session, id, access, projects, identity, ends_at)
		select 'ses_' || n, n::text, 'person', '{ACME}', 'person:example-owner', now() - interval '1 hour' from generate_series(1, 1500) n`)
	deleted := storetest.CountDeletes(t, s.Pool, "session_lists")
	if err := s.Sweep(testwait.Context(t)); err != nil {
		t.Fatal(err)
	}
	if each, want := deleted(), []int{1000, 500}; !reflect.DeepEqual(each, want) {
		t.Fatalf("of 1500 lists that are over the sweep deleted %v at a time, want %v", each, want)
	}
}

func TestAListThatCannotBeReadOrWrittenIsAnError(t *testing.T) {
	t.Parallel()
	s := fixture(t)
	exec(t, s, `alter table session_lists rename to session_lists_away`)
	if id, differs, err := s.Hold(t.Context(), session, held, time.Minute); err == nil || id != "" || differs != nil {
		t.Errorf("Hold = %q, %q, %v; want an error alone", id, differs, err)
	}
	if differs, err := s.Differs(t.Context(), session, held); err == nil || differs != nil {
		t.Errorf("Differs = %q, %v; want an error alone", differs, err)
	}
}

func TestTheLinkerSetsTheReserveOfATestBuild(t *testing.T) {
	t.Parallel()
	if got := reserveAfterALogin("3s"); got != 3*time.Second {
		t.Fatalf("a build's 3s is %s", got)
	}
	for _, build := range []string{"0s", "-1s", "example"} {
		func() {
			defer func() {
				if recover() == nil {
					t.Errorf("a build's %q is taken", build)
				}
			}()
			reserveAfterALogin(build)
		}()
	}
}
