package sessionlist

import (
	"reflect"
	"slices"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/logindb"
	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/store/storetest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
)

var (
	servers = []string{"n1", "n2"}
	asked   = List{Access: held.Access, Projects: []string{"OTHER"}, Identity: held.Identity}
	third   = List{Access: held.Access, Projects: []string{"THIRD"}, Identity: held.Identity}
)

func lookingFixture(t *testing.T) Store {
	t.Helper()
	s := fixture(t)
	s.Looks = true
	return s
}

func turnedAway(t *testing.T, s Store, l List) {
	t.Helper()
	if id, differs, err := s.Hold(testwait.Context(t), session, l, 10*time.Minute); err != nil || id != "" || differs == nil {
		t.Fatalf("Hold(%+v) = %q, %q, %v; want it refused", l, id, differs, err)
	}
}

func openLooks(t *testing.T, s Store) []Look {
	t.Helper()
	open, err := s.OpenLooks(testwait.Context(t))
	if err != nil {
		t.Fatal(err)
	}
	return open
}

func openLook(t *testing.T, s Store) Look {
	t.Helper()
	open := openLooks(t, s)
	if len(open) != 1 || open[0].Session != session || open[0].Generation == "" {
		t.Fatalf("the open looks are %+v, want one of %s", open, session)
	}
	return open[0]
}

func absent(t *testing.T, s Store, generation string, question Question, from ...string) {
	t.Helper()
	if err := s.Absent(testwait.Context(t), generation, question, from); err != nil {
		t.Fatal(err)
	}
}

func finishLooks(t *testing.T, s Store, named []string) {
	t.Helper()
	if err := s.FinishLooks(testwait.Context(t), named); err != nil {
		t.Fatal(err)
	}
}

func age(t *testing.T, s Store, span time.Duration) {
	t.Helper()
	exec(t, s, `update session_list_looks set found_at = found_at - $1::interval`, span)
}

func finishedLook(t *testing.T, s Store) {
	t.Helper()
	look := openLook(t, s)
	absent(t, s, look.Generation, First, servers...)
	absent(t, s, look.Generation, Second, servers...)
	finishLooks(t, s, servers)
	if open := openLooks(t, s); len(open) != 0 {
		t.Fatalf("after both answers of each server the open looks are %+v, want none", open)
	}
}

func looksStored(t *testing.T, s Store) int {
	t.Helper()
	var rows int
	if err := s.Pool.QueryRow(t.Context(), `select count(*) from session_list_looks`).Scan(&rows); err != nil {
		t.Fatal(err)
	}
	return rows
}

func TestAnotherListConsumesOnlyAnUnchangedFinishedLook(t *testing.T) {
	t.Parallel()
	const login = 10 * time.Minute
	olderLogin := func(t *testing.T, s Store) {
		exec(t, s, holdBeforeTheStamp, session, logindb.NewID(), held.Access, held.projects(), held.Identity, time.Minute)
	}
	for name, run := range map[string]func(t *testing.T, s Store){
		"a-finished-look-admits-one-list": func(t *testing.T, s Store) {
			turnedAway(t, s, asked)
			finishedLook(t, s)
			hold(t, s, asked, login)
			turnedAway(t, s, held)
			turnedAway(t, s, third)
		},
		"a-login-by-the-first-list-after-both-answers": func(t *testing.T, s Store) {
			turnedAway(t, s, asked)
			finishedLook(t, s)
			hold(t, s, held, time.Minute)
			turnedAway(t, s, asked)
			finishedLook(t, s)
			hold(t, s, asked, login)
		},
		"such-a-login-at-an-older-release": func(t *testing.T, s Store) {
			turnedAway(t, s, asked)
			finishedLook(t, s)
			olderLogin(t, s)
			turnedAway(t, s, asked)
		},
		"a-login-between-the-two-questions": func(t *testing.T, s Store) {
			turnedAway(t, s, asked)
			look := openLook(t, s)
			absent(t, s, look.Generation, First, servers...)
			hold(t, s, held, time.Minute)
			absent(t, s, look.Generation, Second, servers...)
			finishLooks(t, s, servers)
			turnedAway(t, s, asked)
			if next := openLook(t, s); next.Generation == look.Generation || len(next.First) > 0 {
				t.Errorf("after the login the look is %+v, want a new one without an answer", next)
			}
		},
		"a-login-that-commits-while-the-other-list-waits": func(t *testing.T, s Store) {
			turnedAway(t, s, asked)
			finishedLook(t, s)
			renewal := lock(t, s, `update session_lists set ends_at = ends_at`)
			answered := make(chan []string, 1)
			go func() {
				_, differs, err := s.Hold(testwait.Context(t), session, asked, login)
				if err != nil {
					t.Error(err)
				}
				answered <- differs
			}()
			storetest.AwaitLockWaiters(t, s.Pool, renewal, 1)
			if err := renewal.Commit(t.Context()); err != nil {
				t.Fatal(err)
			}
			if differs := testwait.Receive(t, "the other list's answer", answered); differs == nil {
				t.Error("the other list got in by a look from before the first list's newest login")
			}
		},
		"two-lists-at-once": func(t *testing.T, s Store) {
			turnedAway(t, s, asked)
			finishedLook(t, s)
			first := lock(t, s, `select from session_lists for update`)
			answered := make(chan string, 2)
			for _, l := range []List{asked, third} {
				go func() {
					id, _, err := s.Hold(testwait.Context(t), session, l, login)
					if err != nil {
						t.Error(err)
					}
					answered <- id
				}()
			}
			storetest.AwaitLockWaiters(t, s.Pool, first, 2)
			if err := first.Commit(t.Context()); err != nil {
				t.Fatal(err)
			}
			ids := []string{testwait.Receive(t, "the first answer", answered), testwait.Receive(t, "the second answer", answered)}
			slices.Sort(ids)
			if ids[0] != "" || ids[1] == "" {
				t.Errorf("the two lists got the ids %q, want one of them in", ids)
			}
		},
		"answers-to-a-look-that-is-over": func(t *testing.T, s Store) {
			turnedAway(t, s, asked)
			over := openLook(t, s)
			if err := s.EndLook(t.Context(), over.Generation); err != nil {
				t.Fatal(err)
			}
			turnedAway(t, s, asked)
			next := openLook(t, s)
			absent(t, s, over.Generation, First, servers...)
			absent(t, s, over.Generation, Second, servers...)
			if err := s.EndLook(t.Context(), over.Generation); err != nil {
				t.Fatal(err)
			}
			finishLooks(t, s, servers)
			turnedAway(t, s, asked)
			if still := openLook(t, s); still.Generation != next.Generation || len(still.First)+len(still.Second) != 0 {
				t.Errorf("answers to the look before made %+v of %+v", still, next)
			}
		},
		"a-connection-that-shows-late": func(t *testing.T, s Store) {
			turnedAway(t, s, asked)
			look := openLook(t, s)
			finishedLook(t, s)
			if err := s.EndLook(t.Context(), look.Generation); err != nil {
				t.Fatal(err)
			}
			turnedAway(t, s, asked)
		},
		"a-server-that-answers-late": func(t *testing.T, s Store) {
			turnedAway(t, s, asked)
			look := openLook(t, s)
			absent(t, s, look.Generation, First, "n1")
			age(t, s, time.Minute)
			absent(t, s, look.Generation, Second, "n1")
			finishLooks(t, s, servers)
			turnedAway(t, s, asked)
			late := openLook(t, s)
			if first, second := late.Owed(servers); late.Generation != look.Generation || late.Age < time.Minute || !slices.Equal(first, []string{"n2"}) || second != nil {
				t.Fatalf("after a minute the look %+v is %+v and owes %q and %q, want the same look with the first question of n2 alone", look, late, first, second)
			}
			absent(t, s, look.Generation, First, "n2")
			finishLooks(t, s, servers)
			turnedAway(t, s, asked)
			if first, second := openLook(t, s).Owed(servers); first != nil || !slices.Equal(second, []string{"n2"}) {
				t.Fatalf("after its first answer n2 owes %q and %q, want the second question alone", first, second)
			}
			absent(t, s, look.Generation, Second, "n2")
			finishLooks(t, s, servers)
			hold(t, s, asked, login)
		},
		"a-server-that-is-taken-out-of-the-setting": func(t *testing.T, s Store) {
			turnedAway(t, s, asked)
			look := openLook(t, s)
			absent(t, s, look.Generation, First, "n1")
			absent(t, s, look.Generation, Second, "n1")
			finishLooks(t, s, servers)
			turnedAway(t, s, asked)
			finishLooks(t, s, servers[:1])
			hold(t, s, asked, login)
		},
		"no-look-is-needed-once-the-first-list-is-over": func(t *testing.T, s Store) {
			turnedAway(t, s, asked)
			openLook(t, s)
			pass(t, s, 13*time.Minute)
			hold(t, s, asked, login)
			if open := openLooks(t, s); len(open) != 0 || looksStored(t, s) != 0 {
				t.Errorf("once the other list is in the open looks are %+v, want none stored", open)
			}
		},
		"a-token-request-asks-for-no-look": func(t *testing.T, s Store) {
			if differs, err := s.Differs(t.Context(), session, asked); err != nil || !reflect.DeepEqual(differs, []string{DiffersInProjects}) {
				t.Fatalf("Differs = %q, %v; want projects", differs, err)
			}
			if rows := looksStored(t, s); rows != 0 {
				t.Errorf("a token request stored %d looks, want none", rows)
			}
		},
		"without-the-cut": func(t *testing.T, s Store) {
			s.Looks = false
			turnedAway(t, s, asked)
			if rows := looksStored(t, s); rows != 0 {
				t.Errorf("a refused login stored %d looks where nothing looks, want none", rows)
			}
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			s := lookingFixture(t)
			hold(t, s, held, login)
			run(t, s)
		})
	}
}

func TestAnotherTryKeepsTheOpenLook(t *testing.T) {
	t.Parallel()
	s := lookingFixture(t)
	hold(t, s, held, 10*time.Minute)
	turnedAway(t, s, asked)
	turnedAway(t, s, asked)
	look := openLook(t, s)
	absent(t, s, look.Generation, First, "n1")
	age(t, s, 3*time.Second)
	turnedAway(t, s, asked)
	if again := openLook(t, s); again.Generation != look.Generation || again.Age < 3*time.Second || !slices.Equal(again.First, []string{"n1"}) {
		t.Errorf("another try made %+v of %+v, want the same look with its find and its answer", again, look)
	}
}

func TestALookOwesTheSecondQuestionFiveSecondsAfterTheFind(t *testing.T) {
	t.Parallel()
	for name, row := range map[string]struct {
		look          Look
		first, second []string
	}{
		"at-the-find":                         {Look{}, servers, nil},
		"the-first-answers-are-there":         {Look{Age: 4999 * time.Millisecond, First: servers}, nil, nil},
		"five-seconds-later":                  {Look{Age: 5 * time.Second, First: servers}, nil, servers},
		"a-first-answer-is-missing":           {Look{Age: 7 * time.Second, First: servers[:1]}, servers[1:], servers[:1]},
		"no-first-answer-after-five-seconds":  {Look{Age: 7 * time.Second}, servers, nil},
		"a-second-answer-is-missing":          {Look{Age: time.Minute, First: servers, Second: servers[1:]}, nil, servers[:1]},
		"every-answer-is-there":               {Look{Age: time.Minute, First: servers, Second: servers}, nil, nil},
		"an-answer-of-a-server-not-named-now": {Look{Age: time.Minute, First: []string{"n3"}}, servers, nil},
	} {
		t.Run(name, func(t *testing.T) {
			if first, second := row.look.Owed(servers); !slices.Equal(first, row.first) || !slices.Equal(second, row.second) {
				t.Errorf("Owed = %q and %q, want %q and %q", first, second, row.first, row.second)
			}
		})
	}
}
