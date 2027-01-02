package sessionpath

import (
	"errors"
	"fmt"
	"math/rand/v2"
	"reflect"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/testwait"
)

const starter = "the start of example-pod"

var nativeAlone = Rules{Offer: Offered, NewSessions: Native}

func endOldPath(t *testing.T, s Store) {
	t.Helper()
	if left, err := s.EndOldPath(t.Context(), starter); err != nil || len(left) != 0 {
		t.Fatalf("EndOldPath leaves %+v, %v; want the old path ended", left, err)
	}
}

func oldPathHasEnded(t *testing.T, s Store) (ended bool) {
	t.Helper()
	scan(t, s, &ended, `select ended from old_path`)
	return ended
}

func onLegacySinceTheEnd(t *testing.T, s Store) (sessions []string) {
	t.Helper()
	scan(t, s, &sessions, `select coalesce(array_agg(p.session order by p.session), '{}') from session_paths p, old_path o where p.path = 'legacy' and p.used_at > o.changed_at`)
	return sessions
}

func longAway(t *testing.T, s Store, session string) {
	t.Helper()
	connect(t, s, session, Legacy)
	away(t, s, session, "25 hours 30 minutes")
}

func movedBack(t *testing.T, s Store, session string, id int) {
	t.Helper()
	connect(t, s, session, Legacy)
	move(t, s, offered, change(session, id, Legacy, Native))
	move(t, s, offered, change(session, id, Native, Legacy))
	endTheWindow(t, s, session)
}

func endSession(t *testing.T, s Store, session string) {
	t.Helper()
	if at, refused, err := s.EndSession(t.Context(), offered, session); err != nil || refused != nil || at.IsZero() {
		t.Fatalf("EndSession(%q) = %v, refused %+v, %v; want it ended", session, at, refused, err)
	}
}

func TestSignInsAtOnceWithTheEndOfTheOldPathLeaveNobodyOnIt(t *testing.T) {
	t.Parallel()
	s := fixture(t)
	const rounds, kinds, ofEach = 40, 6, 4
	oldProgram := []Path{Legacy}
	ended := 0
	for round := range rounds {
		exec(t, s, `truncate session_paths, session_path_changes, session_path_refusals`)
		exec(t, s, `update old_path set ended = false`)
		back := map[int]ChangeRequest{}
		for n := range kinds * ofEach {
			session := fmt.Sprintf("session-%d", n)
			switch n % kinds {
			case 0, 1:
				longAway(t, s, session)
			case 2:
				connect(t, s, session, Native)
				back[n] = asRead(t, s, change(session, round*kinds*ofEach+n+1, Native, Legacy))
			}
		}
		begin, letIn := make(chan struct{}), make(chan string, kinds*ofEach)
		var all sync.WaitGroup
		for n := range kinds * ofEach {
			all.Go(func() {
				<-begin
				time.Sleep(time.Duration(rand.IntN(4000)) * time.Microsecond)
				login := Login{Session: fmt.Sprintf("session-%d", n), Holder: owner, Told: Told{Path: Legacy}, Programs: oldProgram}
				var path string
				var err error
				switch n % kinds {
				case 0, 3:
					var admitted Admission
					admitted, _, err = s.Admit(t.Context(), offered, login)
					path = string(admitted.Path)
				case 1, 4:
					var standing Standing
					standing, err = s.Serves(t.Context(), offered, login)
					path = standing.Path
				case 2:
					var changed Changed
					changed, _, err = s.Change(t.Context(), offered, back[n])
					path = changed.Path
				case 5:
					var changed Changed
					changed, _, err = s.Change(t.Context(), offered, ChangeRequest{Session: login.Session, From: FromNone, To: string(Legacy), By: "example-operator", Operator: true})
					path = changed.Path
				}
				if err != nil {
					t.Errorf("sign-in %d: %v", n, err)
				}
				if path == string(Legacy) {
					letIn <- login.Session
				}
			})
		}
		var left []Left
		var err error
		all.Go(func() {
			<-begin
			time.Sleep(time.Duration(rand.IntN(1500)) * time.Microsecond)
			left, err = s.EndOldPath(t.Context(), starter)
		})
		close(begin)
		all.Wait()
		close(letIn)
		if err != nil {
			t.Fatalf("EndOldPath: %v", err)
		}
		if oldPathHasEnded(t, s) != (len(left) == 0) {
			t.Fatalf("round %d: the old path has ended: %t, and the start names %+v", round, oldPathHasEnded(t, s), left)
		}
		if len(left) > 0 {
			continue
		}
		ended++
		if on := onLegacySinceTheEnd(t, s); len(on) != 0 {
			t.Fatalf("round %d: the old path has ended, and %q came to it", round, on)
		}
		for session := range letIn {
			t.Fatalf("round %d: the old path has ended, and %s was let in on it", round, session)
		}
	}
	t.Logf("the old path ended in %d of %d rounds", ended, rounds)
}

func TestASignInThatReadAnOldPathBeforeTheEndIsNotLetInOnIt(t *testing.T) {
	t.Parallel()
	for name, ask := range map[string]func(*testing.T, Store) outcome{
		"a sign-in": func(t *testing.T, s Store) outcome {
			admitted, refused, err := s.Admit(t.Context(), offered, Login{Session: "example-session", Holder: owner})
			return outcome{admitted: admitted, login: refused, err: err}
		},
		"a listener's word": func(t *testing.T, s Store) outcome {
			standing, err := s.Serves(t.Context(), offered, Login{Session: "example-session", Holder: owner})
			return outcome{admitted: Admission{Path: Path(standing.Path), TwoSubscribes: standing.Problem == ProgramTooOld}, err: err}
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			s := fixture(t)
			longAway(t, s, "example-session")
			mine, read, _ := oneConnection(t, s, afterItsFirstRead)
			answered := make(chan outcome, 1)
			go func() { answered <- ask(t, mine) }()
			testwait.Receive(t, name+" to read the path", read.entered)
			endOldPath(t, s)
			read.open()
			got := testwait.Receive(t, name, answered)
			if got.err != nil || got.login != nil || got.admitted.Path == Legacy || !got.admitted.TwoSubscribes {
				t.Errorf("%s = %+v, refused %+v, %v; want no mail on the old path", name, got.admitted, got.login, got.err)
			}
			if on := onLegacySinceTheEnd(t, s); len(on) != 0 {
				t.Errorf("the old path has ended, and %q came to it", on)
			}
		})
	}
}

func TestTheEndOfTheOldPathAndASignInWaitForEachOther(t *testing.T) {
	t.Parallel()
	for name, store := range map[string]func(*testing.T, Store) outcome{
		"a first connection": func(t *testing.T, s Store) outcome {
			admitted, refused, err := s.Admit(t.Context(), offered, Login{Session: "example-session", Holder: owner, Told: Told{Path: Legacy}, Programs: []Path{Legacy}})
			return outcome{admitted: admitted, login: refused, err: err}
		},
		"a listener's word": func(t *testing.T, s Store) outcome {
			_, err := s.Serves(t.Context(), offered, Login{Session: "example-session", Holder: owner})
			return outcome{err: err}
		},
		"the operator's path for a session without one": func(t *testing.T, s Store) outcome {
			changed, refused, err := s.Change(t.Context(), offered, ChangeRequest{Session: "example-session", From: FromNone, To: string(Legacy), By: "example-operator", Operator: true})
			return outcome{changed: changed, change: refused, err: err}
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			s := fixture(t)
			ending, gate, holder := oneConnection(t, s, beforeItsCommit)
			ended := make(chan error, 1)
			go func() {
				_, err := ending.EndOldPath(t.Context(), starter)
				ended <- err
			}()
			testwait.Receive(t, "the end of the old path to come to its commit", gate.entered)
			mine, _, waiter := oneConnection(t, s, "")
			answered := make(chan outcome, 1)
			go func() { answered <- store(t, mine) }()
			waitsBehind(t, s, name, answered, waiter, holder)
			gate.open()
			if err := testwait.Receive(t, "the end of the old path", ended); err != nil {
				t.Fatal(err)
			}
			if got := testwait.Receive(t, name, answered); got.err != nil {
				t.Errorf("%s = %+v", name, got)
			}
			if on := onLegacySinceTheEnd(t, s); len(on) != 0 {
				t.Errorf("the old path has ended, and %q are on it", on)
			}
		})
	}
	t.Run("a sign-in that is not committed holds the end", func(t *testing.T) {
		t.Parallel()
		s := fixture(t)
		signing, err := s.Pool.Begin(t.Context())
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = signing.Rollback(t.Context()) }()
		if _, err := signing.Exec(t.Context(), s.insertPath(), "example-session", Legacy, strings.Repeat("ab", 32), owner, []Path{Legacy}, false); err != nil {
			t.Fatal(err)
		}
		mine, _, waiter := oneConnection(t, s, "")
		answered := make(chan outcome, 1)
		var left []Left
		go func() {
			var err error
			left, err = mine.EndOldPath(t.Context(), starter)
			answered <- outcome{err: err}
		}()
		waitsBehind(t, s, "the end of the old path", answered, waiter, signing.Conn().PgConn().PID())
		if err := signing.Commit(t.Context()); err != nil {
			t.Fatal(err)
		}
		if got := testwait.Receive(t, "the end of the old path", answered); got.err != nil || len(left) != 1 || left[0].Session != "example-session" {
			t.Errorf("EndOldPath leaves %+v, %v; want the session that signed in", left, got.err)
		}
		if oldPathHasEnded(t, s) {
			t.Error("the old path has ended although a session is on it")
		}
	})
}

func TestTheOldPathDoesNotEndWhileASessionIsOnIt(t *testing.T) {
	t.Parallel()
	s := fixture(t)
	connect(t, s, "example-native", Native)
	admit(t, s, offered, Login{Session: "example-old", Holder: owner, Told: Told{Path: Legacy}, Programs: []Path{Legacy}})
	connect(t, s, "example-can-move", Legacy)
	move(t, s, offered, ChangeRequest{Session: "example-stopped", From: FromNone, To: string(Legacy), By: "example-operator", Operator: true})
	connect(t, s, "example-lapsed", Legacy)
	away(t, s, "example-lapsed", "34 days")
	longAway(t, s, "example-long-away")
	connect(t, s, "example-almost", Legacy)
	away(t, s, "example-almost", "24 hours 30 minutes")
	movedBack(t, s, "example-moved-back", 1)
	away(t, s, "example-moved-back", "30 days")
	exec(t, s, `insert into session_paths (session, path, link, set_at, used_at) values ('example-unknown', 'example-later', repeat('ab', 32), now(), now())`)

	left, err := s.EndOldPath(t.Context(), starter)
	if err != nil {
		t.Fatal(err)
	}
	for i := range left {
		if left[i].UsedAt.IsZero() {
			t.Errorf("nobody is told when %s last connected", left[i].Session)
		}
		left[i].UsedAt = time.Time{}
	}
	want := []Left{
		{Session: "example-almost", Path: Legacy, Holder: owner, Programs: both},
		{Session: "example-can-move", Path: Legacy, Holder: owner, Programs: both},
		{Session: "example-moved-back", Path: Legacy, Holder: owner, Programs: both, MovedBack: true},
		{Session: "example-old", Path: Legacy, Holder: owner, Programs: []Path{Legacy}},
		{Session: "example-stopped", Path: Legacy},
		{Session: "example-unknown", Path: "example-later"},
	}
	if !reflect.DeepEqual(left, want) {
		t.Errorf("EndOldPath leaves\n%+v, want\n%+v", left, want)
	}
	if oldPathHasEnded(t, s) {
		t.Fatal("the old path has ended although sessions are on it")
	}
	admit(t, s, offered, Login{Session: "example-new", Holder: owner})
	stored(t, s, "example-new", "legacy")
}

func TestWhoKeepsTheOldPathFromEnding(t *testing.T) {
	t.Parallel()
	for name, row := range map[string]struct {
		has   func(*testing.T, Store)
		keeps bool
	}{
		"a session that was seen of late": {func(t *testing.T, s Store) { connect(t, s, "example-session", Legacy) }, true},
		"a session that was long away":    {func(t *testing.T, s Store) { longAway(t, s, "example-session") }, false},
		"a moved-back one that was long away": {func(t *testing.T, s Store) {
			movedBack(t, s, "example-session", 1)
			away(t, s, "example-session", "25 hours 30 minutes")
		}, true},
		"a moved-back one whose row is gone": {func(t *testing.T, s Store) {
			movedBack(t, s, "example-session", 1)
			away(t, s, "example-session", "34 days")
		}, false},
		"a session that the operator ended": {func(t *testing.T, s Store) {
			connect(t, s, "example-session", Legacy)
			endSession(t, s, "example-session")
		}, false},
		"a session on the new path": {func(t *testing.T, s Store) { connect(t, s, "example-session", Native) }, false},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			s := fixture(t)
			row.has(t, s)
			left, err := s.EndOldPath(t.Context(), starter)
			if err != nil || (len(left) == 1) != row.keeps || oldPathHasEnded(t, s) == row.keeps {
				t.Errorf("EndOldPath leaves %+v, %v, and the old path has ended: %t; want the session to keep it: %t", left, err, oldPathHasEnded(t, s), row.keeps)
			}
		})
	}
}

func TestTheOldPathEndsOnceAndReadsNoPathAgain(t *testing.T) {
	t.Parallel()
	s := fixture(t)
	endOldPath(t, s)
	exec(t, s, `insert into session_paths (session, path, link, set_at, used_at) values ('example-session', 'legacy', repeat('ab', 32), now(), now())`)
	if left, err := s.EndOldPath(t.Context(), "another start"); err != nil || len(left) != 0 {
		t.Errorf("a later start leaves %+v, %v; want no path read", left, err)
	}
	var by string
	scan(t, s, &by, `select changed_by from old_path where ended and changed_at > now() - interval '1 hour'`)
	if by != starter {
		t.Errorf("the old path was ended by %q, want %q", by, starter)
	}
	stored(t, s, "example-session", string(Ended))
}

func TestAnEndThatCannotReadThePathsIsAnError(t *testing.T) {
	t.Parallel()
	s := fixture(t)
	exec(t, s, `alter table session_paths rename to session_paths_away`)
	if left, err := s.EndOldPath(t.Context(), starter); err == nil {
		t.Errorf("EndOldPath leaves %+v, want an error", left)
	}
	if oldPathHasEnded(t, s) {
		t.Error("the old path has ended although nobody could read who is on it")
	}
}

// whatItGets is what a program's token request, its connection and a listener's question give for a session
// that has no path of its own any more.
type whatItGets struct {
	told     Told
	path     Path
	two      bool
	standing Standing
	stays    string
}

func TestWhatASessionGetsThatHasNoPathAnyMore(t *testing.T) {
	t.Parallel()
	tooOld := whatItGets{Told{Path: Native, Problem: ProgramTooOld}, Native, true, Standing{Path: string(Ended), Problem: ProgramTooOld}, ""}
	onNative := whatItGets{told: Told{Path: Native}, path: Native}
	nothing := whatItGets{Told{Problem: OldPathEnded}, Native, true, Standing{Path: string(Ended), Problem: OldPathEnded}, ""}
	silent := tooOld
	silent.told = Told{}
	for name, row := range map[string]struct {
		session string
		rules   Rules
		runs    []Path
		actor   bool
		ended   bool
		isAway  bool
		isBack  bool
		isOver  bool
		want    whatItGets
	}{
		"after the end, a new program":                                                      {rules: nativeAlone, runs: both, isOver: true, want: onNative},
		"after the end, a new program at a copy with the older setting":                     {rules: Rules{}, runs: both, isOver: true, want: onNative},
		"after the end, an old program":                                                     {rules: nativeAlone, runs: []Path{Legacy}, isOver: true, want: tooOld},
		"after the end, a program that says nothing":                                        {rules: nativeAlone, isOver: true, want: silent},
		"after the end, an actor":                                                           {rules: Rules{}, actor: true, isOver: true, want: onNative},
		"after the end, a session that native cannot name":                                  {session: "example.session", rules: nativeAlone, runs: both, isOver: true, want: nothing},
		"after the end, a new program that was long away":                                   {rules: nativeAlone, runs: both, isAway: true, isOver: true, want: onNative},
		"after the end, an old program that was long away":                                  {rules: nativeAlone, runs: []Path{Legacy}, isAway: true, isOver: true, want: tooOld},
		"ended by a person, a program that was moved back":                                  {rules: nativeAlone, runs: both, isBack: true, ended: true, want: nothing},
		"ended by a person, an old program that was moved back":                             {rules: nativeAlone, runs: []Path{Legacy}, isBack: true, ended: true, want: nothing},
		"ended by a person, an actor that was moved back":                                   {rules: nativeAlone, actor: true, isBack: true, ended: true, want: nothing},
		"ended by a person, a moved-back program after the end":                             {rules: nativeAlone, runs: both, isBack: true, ended: true, isOver: true, want: nothing},
		"ended by a person, a new program where new sessions get native":                    {rules: nativeAlone, runs: both, ended: true, want: onNative},
		"ended by a person, a new program where new sessions get legacy":                    {rules: offered, runs: both, ended: true, want: nothing},
		"ended by a person, an old program where new sessions get legacy":                   {rules: offered, runs: []Path{Legacy}, ended: true, want: tooOld},
		"ended by a person, a program that says nothing":                                    {rules: offered, ended: true, want: silent},
		"ended by a person, an actor":                                                       {rules: offered, actor: true, ended: true, want: onNative},
		"ended by a person, a new program after the end at a copy with the older setting":   {rules: Rules{}, runs: both, ended: true, isOver: true, want: onNative},
		"ended by a person, an old program after the end at a copy with the older settings": {rules: Rules{}, runs: []Path{Legacy}, ended: true, isOver: true, want: tooOld},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			s := fixture(t)
			session := "example-session"
			if row.session != "" {
				session = row.session
			}
			switch {
			case row.isBack:
				movedBack(t, s, session, 1)
			case row.isAway:
				longAway(t, s, session)
			case row.ended:
				connect(t, s, session, Legacy)
			}
			if row.ended {
				endSession(t, s, session)
			}
			if row.isOver {
				endOldPath(t, s)
			}
			request := TokenRequest{Session: session, Holder: owner, Programs: row.runs, Actor: row.actor}
			told := tell(t, s, row.rules, request)
			if told != row.want.told {
				t.Fatalf("Tell = %+v, want %+v", told, row.want.told)
			}
			login := Login{Session: session, Holder: owner, Told: told, Programs: row.runs, Actor: row.actor}
			if row.want.two {
				for call, ask := range map[string]func() (Standing, error){
					"Stored": func() (Standing, error) { return s.Stored(t.Context(), row.rules, login) },
					"Serves": func() (Standing, error) { return s.Serves(t.Context(), row.rules, login) },
				} {
					got, err := ask()
					got.Place = nil
					if err != nil || got != row.want.standing {
						t.Errorf("%s = %+v, %v; want %+v", call, got, err, row.want.standing)
					}
				}
			}
			admitted, refused, err := s.Admit(t.Context(), row.rules, login)
			if err != nil || refused != nil || admitted.Path != row.want.path || admitted.TwoSubscribes != row.want.two {
				t.Fatalf("Admit = %+v, refused %+v, %v; want %s, the two subscribes alone: %t", admitted, refused, err, row.want.path, row.want.two)
			}
			stays := StoredNone
			switch {
			case !row.want.two:
				stays = string(Native)
			case row.ended || row.isAway:
				stays = string(Ended)
			}
			if got := read(t, s, session); got.Path != stays {
				t.Errorf("afterwards the session reads %+v, want %q", got, stays)
			}
			if again := tell(t, s, row.rules, request); again != told {
				t.Errorf("the next token is told %+v, want %+v again", again, told)
			}
		})
	}
}

func TestAMovedBackSessionWithoutARowGetsNoNewPathByItself(t *testing.T) {
	t.Parallel()
	s := fixture(t)
	movedBack(t, s, "example-session", 1)
	movedBack(t, s, "example-actor", 2)
	lapses := func() {
		away(t, s, "example-session", "34 days")
		away(t, s, "example-actor", "34 days")
	}
	lapses()
	request := TokenRequest{Session: "example-session", Holder: owner, Programs: both}
	login := Login{Session: request.Session, Holder: owner, Programs: both}
	for name, rules := range map[string]Rules{"new sessions get native": nativeAlone, "new sessions get legacy": offered} {
		if login.Told = tell(t, s, rules, request); login.Told != (Told{Path: Legacy}) {
			t.Errorf("before the end, where %s, its token is told %+v, want legacy", name, login.Told)
		}
		refuseLogin(t, s, rules, Login{Session: request.Session, Holder: owner, Told: Told{Path: Native}, Programs: both}, RefusedGetNewToken)
		if got := admit(t, s, rules, login); got.Path != Legacy || got.TwoSubscribes {
			t.Errorf("before the end, where %s, its connection = %+v, want all of legacy", name, got)
		}
		lapses()
	}
	actor := TokenRequest{Session: "example-actor", Holder: owner, Actor: true}
	if told := tell(t, s, nativeAlone, actor); told != (Told{Path: Native, Problem: NotMoved}) {
		t.Errorf("before the end the actor's token is told %+v, want that it is not moved", told)
	}
	refuseLogin(t, s, nativeAlone, Login{Session: actor.Session, Holder: owner, Told: Told{Path: Native, Problem: NotMoved}, Actor: true}, RefusedNotMoved)

	endOldPath(t, s)
	before := login
	if login.Told = tell(t, s, nativeAlone, request); login.Told != (Told{Problem: OldPathEnded}) {
		t.Errorf("after the end its token is told %+v, want that the old path has ended", login.Told)
	}
	refuseLogin(t, s, nativeAlone, before, RefusedGetNewToken)
	if got, refused, err := s.Admit(t.Context(), nativeAlone, login); err != nil || refused != nil || got != (Admission{Path: Native, TwoSubscribes: true}) {
		t.Errorf("after the end its connection = %+v, refused %+v, %v; want the two subscribes alone and no path's id", got, refused, err)
	}
	if got := serves(t, s, nativeAlone, login); got.Path != string(Ended) || got.Problem != OldPathEnded {
		t.Errorf("after the end a listener is told %+v, want that the session has ended", got)
	}
	if told := tell(t, s, nativeAlone, TokenRequest{Session: "example-successor", Holder: owner, Programs: both, Replaces: []string{request.Session}}); told != (Told{Path: Native}) {
		t.Errorf("after the end its successor is told %+v, want native", told)
	}
}

func TestATokenFromBeforeTheEndOfTheOldPathStoresNothing(t *testing.T) {
	t.Parallel()
	s := fixture(t)
	endOldPath(t, s)
	for session, programs := range map[string][]Path{"example-capable": both, "example-old": {Legacy}} {
		login := Login{Session: session, Holder: owner, Told: Told{Path: Legacy}, Programs: programs}
		refuseLogin(t, s, nativeAlone, login, RefusedGetNewToken)
		if got, err := s.Stored(t.Context(), nativeAlone, login); err != nil || got.Path != StoredNone || got.Problem != "" || !got.Refused {
			t.Errorf("of %s is told %+v, %v; want no path, and that the hub refuses its token", session, got, err)
		}
		if got := serves(t, s, nativeAlone, login); got.Path != StoredNone || got.Problem != TryAgain {
			t.Errorf("a listener that serves %s is told %+v, want to try again", session, got)
		}
		if got := read(t, s, session).Path; got != StoredNone {
			t.Errorf("%s has the path %q, want none", session, got)
		}
	}
}

func TestAnEndedSessionKeepsItsTokenOfBeforeToNoUse(t *testing.T) {
	t.Parallel()
	s := fixture(t)
	connect(t, s, "example-session", Legacy)
	endSession(t, s, "example-session")
	for _, told := range []Told{{Path: Legacy}, {Path: Native}, {Problem: TryAgain}, {Path: "example-later"}} {
		refuseLogin(t, s, offered, Login{Session: "example-session", Holder: owner, Told: told, Programs: both}, RefusedGetNewToken)
	}
	stored(t, s, "example-session", string(Ended))
}

func TestASuccessorOfANativeSessionIsOnNativeAfterTheEnd(t *testing.T) {
	t.Parallel()
	s := fixture(t)
	connect(t, s, "example-before", Native)
	connect(t, s, "example-ended", Legacy)
	endSession(t, s, "example-ended")
	endOldPath(t, s)
	for _, replaces := range []string{"example-before", "example-ended"} {
		told := tell(t, s, Rules{}, TokenRequest{Session: "example-after-" + replaces, Holder: owner, Programs: both, Replaces: []string{replaces}})
		if told != (Told{Path: Native}) {
			t.Errorf("the successor of %s is told %+v, want native", replaces, told)
		}
	}
}

func TestASessionIsEndedByAPersonOnlyOnTheOldPath(t *testing.T) {
	t.Parallel()
	s := fixture(t)
	refuse := func(rules Rules, session, want, path string) {
		t.Helper()
		before := everyRow(t, s)
		at, refused, err := s.EndSession(t.Context(), rules, session)
		if err != nil || refused == nil || refused.Code != want || refused.Path != path {
			t.Errorf("EndSession(%q) = %v, refused %+v, %v; want %s with the path %q", session, at, refused, err, want, path)
		}
		if after := everyRow(t, s); after != before {
			t.Errorf("a refused end changed\n%s to\n%s", before, after)
		}
	}
	connect(t, s, "example-native", Native)
	refuse(offered, "example-native", RefusedOtherPath, "native")
	refuse(offered, "example-nobody", RefusedNoPath, StoredNone)
	connect(t, s, "example-session", Legacy)
	refuse(restoring, "example-session", RefusedTryAgain, "")
	link := read(t, s, "example-session").Link

	first, _, err := s.EndSession(t.Context(), offered, "example-session")
	if err != nil {
		t.Fatal(err)
	}
	ended := read(t, s, "example-session")
	if ended.Path != string(Ended) || ended.Link == link || !slices.Equal(ended.Programs, both) || len(ended.Changes) != 0 {
		t.Errorf("the ended session reads %+v, want %q with a new link, its programs and no change", ended, string(Ended))
	}
	if cuts := cutRows(t, s); !strings.Contains(cuts, link) {
		t.Errorf("the connections by the old path are not cut: %s", cuts)
	}
	again, refused, err := s.EndSession(t.Context(), offered, "example-session")
	if err != nil || refused != nil || !again.Equal(first) || read(t, s, "example-session").Link != ended.Link {
		t.Errorf("the second end = %v, refused %+v, %v; want the first one, %v", again, refused, err, first)
	}
	refuseChange(t, s, offered, change("example-session", 1, Legacy, Native), RefusedOtherPath)
	away(t, s, "example-session", "400 days")
	if err := s.Sweep(t.Context()); err != nil {
		t.Fatal(err)
	}
	endOldPath(t, s)
	stored(t, s, "example-session", string(Ended))

	exec(t, s, `insert into session_paths (session, path, link, set_at, used_at) values ('example-unknown', 'example-later', repeat('ab', 32), now(), now())`)
	if at, refused, err := s.EndSession(t.Context(), offered, "example-unknown"); !errors.Is(err, ErrUnknownPath) {
		t.Errorf("EndSession over an unknown word = %v, refused %+v, %v; want an error", at, refused, err)
	}
}

func TestNobodyGoesBackOnceTheOldPathHasEnded(t *testing.T) {
	t.Parallel()
	s := fixture(t)
	connect(t, s, "example-session", Legacy)
	there := change("example-session", 1, Legacy, Native)
	move(t, s, offered, there)
	endTheWindow(t, s, "example-session")
	connect(t, s, "example-was-back", Legacy)
	move(t, s, offered, change("example-was-back", 2, Legacy, Native))
	wasBack := asRead(t, s, change("example-was-back", 2, Native, Legacy))
	move(t, s, offered, wasBack)
	endTheWindow(t, s, "example-was-back")
	move(t, s, offered, change("example-was-back", 3, Legacy, Native))
	endTheWindow(t, s, "example-was-back")
	endOldPath(t, s)

	for _, rules := range []Rules{offered, nativeAlone, {}} {
		for _, r := range []ChangeRequest{
			change("example-session", 1, Native, Legacy), change("example-session", 4, Native, Legacy),
			{Session: "example-new", From: FromNone, To: string(Legacy), By: "example-operator", Operator: true},
			{Session: "example-session", From: FromNone, To: string(Legacy), By: "example-operator", Operator: true},
		} {
			refused := refuseChange(t, s, rules, r, RefusedOldPathEnded)
			if r.Session == "example-session" && (refused.Path != string(Native) || refused.Change == nil) {
				t.Errorf("the refusal of %+v names %+v, want the session's path and its newest change", r, refused.Changed)
			}
		}
	}
	for _, r := range []ChangeRequest{restore("example-session", 5, 9, Legacy), {Session: "example-session", From: FromAny, To: string(Legacy), By: "example-operator", Operator: true}} {
		refuseChange(t, s, restoring, r, RefusedOldPathEnded)
	}
	if got := move(t, s, offered, wasBack); got.Path != string(Native) || got.Change == nil || got.Change.To != Legacy {
		t.Errorf("a repeated way back from before the end = %+v, want its own change, and the path native", got)
	}
	connect(t, s, "example-other", Native)
	if on := onLegacySinceTheEnd(t, s); len(on) != 0 {
		t.Errorf("the old path has ended, and %q are on it", on)
	}

	if state, err := s.ResumeOldPath(t.Context(), "example-operator"); err != nil || state.Ended || state.By != "example-operator" || state.At.IsZero() {
		t.Fatalf("ResumeOldPath = %+v, %v; want it taken back by the operator", state, err)
	}
	move(t, s, offered, change("example-session", 1, Native, Legacy))
	stored(t, s, "example-session", "legacy")
	if state, err := s.ResumeOldPath(t.Context(), "another-operator"); err != nil || state.Ended || state.By != "example-operator" {
		t.Errorf("a second ResumeOldPath = %+v, %v; want nothing changed", state, err)
	}
}

func TestARestoreAfterTheEndMendsNoPathToLegacy(t *testing.T) {
	t.Parallel()
	s := fixture(t)
	movedBack(t, s, "example-session", 1)
	endSession(t, s, "example-session")
	endOldPath(t, s)
	exec(t, s, `update session_paths set path = 'example-later'`)
	if got := move(t, s, restoring, restore("example-session", 5, 1, Native)); got.Path != string(Ended) {
		t.Errorf("a late request of the restore = %+v, want the path of the newest change, which has ended", got)
	}
	exec(t, s, `delete from session_path_changes`)
	exec(t, s, `update session_paths set path = 'example-later'`)
	_, refused, err := s.Change(t.Context(), restoring, ChangeRequest{Session: "example-session", From: FromNone, To: string(Legacy), By: "example-operator", Operator: true})
	if err != nil || refused == nil || refused.Code != RefusedOldPathEnded {
		t.Errorf("a request for legacy = refused %+v, %v; want %s", refused, err, RefusedOldPathEnded)
	}
	stored(t, s, "example-session", string(Ended))
	if on := onLegacySinceTheEnd(t, s); len(on) != 0 {
		t.Errorf("the old path has ended, and %q came to it", on)
	}
}
