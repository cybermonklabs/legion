package sessionpath

import (
	"errors"
	"reflect"
	"testing"

	"github.com/sjawhar/envoy/internal/testwait"
)

const served = "example-served"

var newOnNative = Rules{Offer: Offered, NewSessions: Native}

func serves(t *testing.T, s Store, rules Rules, l Login) Standing {
	t.Helper()
	standing, err := s.Serves(t.Context(), rules, l)
	if err != nil {
		t.Fatalf("Serves(%+v): %v", l, err)
	}
	return standing
}

func servedOn(t *testing.T, got Standing, path string, place int64) {
	t.Helper()
	if got.Path != path || got.Place == nil || *got.Place != place {
		t.Fatalf("the listener is told %s and the place %s, want %s and %d", got.Path, shownPlace(got.Place), path, place)
	}
}

func servedByNobody(t *testing.T, got Standing) {
	t.Helper()
	servedOn(t, got, StoredNone, 0)
	if got.Problem != TryAgain {
		t.Fatalf("the listener is told the problem %q beside none, want try_again", got.Problem)
	}
}

func linkOf(t *testing.T, s Store) string {
	t.Helper()
	var link string
	scan(t, s, &link, `select link from session_paths where session = $1`, served)
	return link
}

func TestASessionThatAListenerServesKeepsTheOldPath(t *testing.T) {
	t.Parallel()
	for name, told := range map[string]Told{"told-nothing": {}, "told-legacy": {Path: Legacy}} {
		t.Run(name, func(t *testing.T) {
			s := fixture(t)
			servedOn(t, serves(t, s, offered, Login{Session: served, Holder: owner, Told: told, Programs: []Path{Legacy}}), "legacy", 0)
			checkLink(t, linkOf(t, s))
			if told := tell(t, s, newOnNative, TokenRequest{Session: served, Holder: owner, Programs: both}); told != (Told{Path: Legacy}) {
				t.Fatalf("the updated program is told %+v, want legacy until the session is moved", told)
			}
			refuseLogin(t, s, newOnNative, Login{Session: served, Holder: owner, Told: Told{Path: Native}, Programs: both}, RefusedGetNewToken)
			connect(t, s, served, Legacy)
			move(t, s, newOnNative, change(served, 1, Legacy, Native))
			connect(t, s, served, Native)
		})
	}
}

func TestAServedSessionsPathSaysWhatItsProgramCanRun(t *testing.T) {
	t.Parallel()
	for name, row := range map[string]struct {
		login Login
		want  string
	}{
		"a-program-for-both-paths": {Login{Told: Told{Path: Legacy}, Programs: both}, "{legacy,native} f"},
		"an-actor":                 {Login{Told: Told{Path: Legacy}, Actor: true}, "t"},
	} {
		t.Run(name, func(t *testing.T) {
			s := fixture(t)
			row.login.Session, row.login.Holder = served, owner
			servedOn(t, serves(t, s, Rules{}, row.login), "legacy", 0)
			var got string
			if scan(t, s, &got, `select concat_ws(' ', programs, actor) from session_paths`); got != row.want {
				t.Errorf("the programs and the actor's mark of the stored path are %q, want %q", got, row.want)
			}
		})
	}
}

func TestTheSuccessorOfAServedSessionStartsWhereItIs(t *testing.T) {
	t.Parallel()
	s := fixture(t)
	connect(t, s, "example-older", Native)
	serves(t, s, offered, Login{Session: served, Holder: owner, Programs: []Path{Legacy}})
	next := TokenRequest{Session: "example-next", Holder: owner, Programs: both, Replaces: []string{served, "example-older"}}
	if told := tell(t, s, offered, next); told != (Told{Path: Legacy}) {
		t.Fatalf("the session that replaces a served one is told %+v, want legacy", told)
	}
}

func TestAListenersWordStoresNothingWhereTheHubWouldNotStoreTheOldPath(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name  string
		login Login
	}{
		{"told-native", Login{Told: Told{Path: Native}, Programs: both}},
		{"told-to-try-again", Login{Told: Told{Problem: TryAgain}, Programs: both}},
		{"an-actor-from-before-the-offer", Login{Actor: true}},
		{"turned-away-before-the-path", Login{Told: Told{Path: Legacy}, Programs: both, Refused: true}},
	} {
		for name, rules := range map[string]Rules{"new-sessions-on-native": newOnNative, "new-sessions-on-legacy": offered} {
			t.Run(row.name+"/"+name, func(t *testing.T) {
				s := fixture(t)
				row.login.Session, row.login.Holder = served, owner
				servedByNobody(t, serves(t, s, rules, row.login))
				if rows := everyRow(t, s); rows != "" {
					t.Fatalf("the listener's word stored %s, want nothing", rows)
				}
				connect(t, s, served, Native)
				stored(t, s, served, "native")
			})
		}
	}
}

func TestAListenersWordUnderWayBringsNoOlderLinkBack(t *testing.T) {
	t.Parallel()
	s := fixture(t)
	older := connect(t, s, served, Legacy).Link
	mine, read, _ := oneConnection(t, s, afterItsFirstRead)
	away(t, s, served, "30 days")
	type answer struct {
		standing Standing
		err      error
	}
	answered := make(chan answer, 1)
	go func() {
		standing, err := mine.Serves(t.Context(), offered, Login{Session: served, Holder: owner})
		answered <- answer{standing, err}
	}()
	testwait.Receive(t, "the listener's word to read the path", read.entered)
	away(t, s, served, "34 days")
	refuseExactly(t, s, offered, forANewLink(served, Legacy, older), RefusedNoPath)
	read.open()
	got := testwait.Receive(t, "the answer to the listener's word", answered)
	if got.err != nil {
		t.Fatal(got.err)
	}
	servedOn(t, got.standing, "legacy", 0)
	if now, err := s.Read(t.Context(), served); err != nil || now.Path != "legacy" || now.Link == older {
		t.Fatalf("after the listener's word the path is %+v, %v; want legacy with another link than %s", now, err, older)
	}
}

func TestAListenersWordAndAFirstLoginStoreOnePath(t *testing.T) {
	t.Parallel()
	word := Login{Session: served, Holder: owner}
	login := Login{Session: served, Holder: owner, Told: Told{Path: Native}, Programs: both}
	t.Run("the-login-is-first", func(t *testing.T) {
		s := fixture(t)
		mine, g, _ := oneConnection(t, s, afterItsFirstRead)
		type answer struct {
			standing Standing
			err      error
		}
		answered := make(chan answer, 1)
		go func() {
			standing, err := mine.Serves(t.Context(), offered, word)
			answered <- answer{standing, err}
		}()
		testwait.Receive(t, "the listener's word to find no path", g.entered)
		admit(t, s, offered, login)
		g.open()
		got := testwait.Receive(t, "the answer to the listener", answered)
		if got.err != nil {
			t.Fatal(got.err)
		}
		servedOn(t, got.standing, "native", 0)
		stored(t, s, served, "native")
	})
	t.Run("the-word-is-first", func(t *testing.T) {
		s := fixture(t)
		mine, g, _ := oneConnection(t, s, afterItsFirstRead)
		judged := make(chan outcome, 1)
		go func() {
			admitted, refused, err := mine.Admit(t.Context(), offered, login)
			judged <- outcome{admitted: admitted, login: refused, err: err}
		}()
		testwait.Receive(t, "the login to find no path", g.entered)
		servedOn(t, serves(t, s, offered, word), "legacy", 0)
		g.open()
		if got := testwait.Receive(t, "the hub's judgement of the login", judged); got.err != nil || got.login == nil || got.login.Code != RefusedGetNewToken {
			t.Fatalf("the login told native = %+v, refused %+v, %v; want get_new_token", got.admitted, got.login, got.err)
		}
		stored(t, s, served, "legacy")
	})
}

func TestAMoveStandsWhateverAListenerSaysBesideIt(t *testing.T) {
	t.Parallel()
	servedTwoDaysAgo := func(t *testing.T) Store {
		s := fixture(t)
		connect(t, s, served, Legacy)
		away(t, s, served, "2 days")
		return s
	}
	word := func(t *testing.T, s Store) <-chan outcome {
		said := make(chan outcome, 1)
		go func() {
			standing, err := s.Serves(t.Context(), offered, Login{Session: served, Holder: owner})
			if err == nil && (standing.Path != "native" || standing.Place == nil || *standing.Place != 1) {
				err = errors.New("the listener is told " + standing.Path + " and the place " + shownPlace(standing.Place) + ", want native and 1")
			}
			said <- outcome{err: err}
		}()
		return said
	}
	stands := func(t *testing.T, s Store, said <-chan outcome, link string) {
		if got := testwait.Receive(t, "the answer to the listener", said); got.err != nil {
			t.Error(got.err)
		}
		stored(t, s, served, "native")
		if got := linkOf(t, s); got != link {
			t.Errorf("the path has the id %s, want the change's, %s", got, link)
		}
	}
	t.Run("the-word-has-read-the-path", func(t *testing.T) {
		s := servedTwoDaysAgo(t)
		mine, g, _ := oneConnection(t, s, afterItsFirstRead)
		said := word(t, mine)
		testwait.Receive(t, "the listener's word to read legacy", g.entered)
		moved := move(t, s, offered, change(served, 1, Legacy, Native))
		g.open()
		stands(t, s, said, moved.Change.Link)
	})
	t.Run("the-move-holds-the-row", func(t *testing.T) {
		s := servedTwoDaysAgo(t)
		moving, g, movePID := startChange(t, s, offered, change(served, 1, Legacy, Native), beforeItsCommit)
		testwait.Receive(t, "the move to come to its commit", g.entered)
		mine, _, wordPID := oneConnection(t, s, "")
		said := word(t, mine)
		waitsBehind(t, s, "the listener's word", said, wordPID, movePID)
		g.open()
		moved := testwait.Receive(t, "the move", moving)
		if moved.err != nil || moved.change != nil {
			t.Fatalf("the move = refused %+v, %v", moved.change, moved.err)
		}
		stands(t, s, said, moved.changed.Change.Link)
	})
}

func TestAListenersWordOverAPathThatIsGone(t *testing.T) {
	t.Parallel()
	t.Run("lapsed-and-told-nothing", func(t *testing.T) {
		s := fixture(t)
		connect(t, s, served, Legacy)
		away(t, s, served, "34 days")
		before := linkOf(t, s)
		servedOn(t, serves(t, s, offered, Login{Session: served, Holder: owner}), "legacy", 0)
		if linkOf(t, s) == before {
			t.Fatal("the path stored over a lapsed one kept its id")
		}
	})
	t.Run("lapsed-and-told-native", func(t *testing.T) {
		s := fixture(t)
		connect(t, s, served, Legacy)
		away(t, s, served, "34 days")
		before := everyRow(t, s)
		servedByNobody(t, serves(t, s, offered, Login{Session: served, Holder: owner, Told: Told{Path: Native}, Programs: both}))
		if after := everyRow(t, s); after != before {
			t.Fatalf("the rows are %s, want them as they were, %s", after, before)
		}
	})
	t.Run("moved-to-native", func(t *testing.T) {
		s := fixture(t)
		connect(t, s, served, Legacy)
		move(t, s, offered, change(served, 1, Legacy, Native))
		exec(t, s, `delete from session_paths`)
		before := everyRow(t, s)
		servedOn(t, serves(t, s, offered, Login{Session: served, Holder: owner}), "native", 1)
		if after := everyRow(t, s); after != before {
			t.Fatalf("the rows are %s, want them as they were, %s", after, before)
		}
	})
}

func TestAStoredOldPathIsServedWhateverTheTokenSays(t *testing.T) {
	t.Parallel()
	const kept = `select concat_ws(' ', path, link, set_at, holder, programs, actor) from session_paths`
	for name, login := range map[string]Login{
		"told-to-try-again":  {Holder: "person:example-other", Told: Told{Problem: TryAgain}, Programs: both},
		"told-native":        {Holder: "person:example-other", Told: Told{Path: Native}, Programs: both},
		"an-actor-not-moved": {Holder: "person:example-other", Told: Told{Path: Native, Problem: NotMoved}, Actor: true},
		"turned-away":        {Holder: "person:example-other", Told: Told{Path: Legacy}, Programs: both, Refused: true},
	} {
		t.Run(name, func(t *testing.T) {
			s := fixture(t)
			admit(t, s, offered, Login{Session: served, Told: Told{Path: Legacy}, Programs: []Path{Legacy}})
			away(t, s, served, "2 days")
			var before, after string
			scan(t, s, &before, kept)
			login.Session = served
			got := serves(t, s, offered, login)
			servedOn(t, got, "legacy", 0)
			if want, err := s.Stored(t.Context(), offered, login); err != nil || !reflect.DeepEqual(got, want) {
				t.Errorf("the listener is told %+v, want what the question alone is told, %+v (%v)", got, want, err)
			}
			if scan(t, s, &after, kept); after != before {
				t.Errorf("the path is %s, want it as it was, %s", after, before)
			}
			var renewed bool
			if scan(t, s, &renewed, `select used_at > clock_timestamp() - interval '1 hour' from session_paths`); !renewed {
				t.Error("the last use is not renewed")
			}
		})
	}
}

func TestAListenersWordStoresNothingOverAnotherPathOrOneThatIsNotKnown(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name, prepare string
		rules         Rules
		want          string
	}{
		{"on-native", `update session_paths set path = 'native', used_at = now() - interval '2 days'`, offered, "native"},
		{"a-stored-word-of-a-later-release", `update session_paths set path = 'example-later'`, offered, StoredUnknown},
		{"moved-to-a-word-of-a-later-release", `with gone as (delete from session_paths returning session, link)
			insert into session_path_changes (session, place, link, transfer, from_path, to_path, at, from_path_ends, changed_by)
			select session, 1, link, '` + transfer(1) + `', 'legacy', 'example-later', now(), now(), 'example-operator' from gone`, offered, StoredUnknown},
		{"during-a-restore", `update session_paths set used_at = now() - interval '2 days'`, restoring, StoredUnknown},
	} {
		t.Run(row.name, func(t *testing.T) {
			s := fixture(t)
			connect(t, s, served, Legacy)
			exec(t, s, row.prepare)
			before := everyRow(t, s)
			got, err := s.Serves(t.Context(), row.rules, Login{Session: served, Holder: owner})
			if errors.Is(err, ErrUnknownPath) {
				got, err = Standing{Path: StoredUnknown}, nil
			}
			if err != nil || got.Path != row.want {
				t.Errorf("Serves = %+v, %v; want %s", got, err, row.want)
			}
			if after := everyRow(t, s); after != before {
				t.Errorf("the rows are %s, want them as they were, %s", after, before)
			}
		})
	}
}

func TestAPathThatAListenerServesDoesNotLapse(t *testing.T) {
	t.Parallel()
	t.Run("said-each-day", func(t *testing.T) {
		s := fixture(t)
		login := Login{Session: served, Holder: owner}
		serves(t, s, offered, login)
		first := linkOf(t, s)
		for day := range 40 {
			exec(t, s, `update session_paths set used_at = used_at - interval '24 hours'`)
			if servedOn(t, serves(t, s, offered, login), "legacy", 0); linkOf(t, s) != first {
				t.Fatalf("on day %d the path has the id %s, want the first one, %s", day, linkOf(t, s), first)
			}
		}
		if err := s.Sweep(t.Context()); err != nil {
			t.Fatal(err)
		}
		stored(t, s, served, "legacy")
	})
	t.Run("stopped-just-before-the-next-word-and-back-30-days-later", func(t *testing.T) {
		s := fixture(t)
		login := Login{Session: served, Holder: owner}
		serves(t, s, offered, login)
		first := linkOf(t, s)
		away(t, s, served, "23 hours 59 minutes")
		serves(t, s, offered, login)
		exec(t, s, `update session_paths set used_at = used_at - interval '30 days 23 hours 59 minutes'`)
		if servedOn(t, serves(t, s, offered, login), "legacy", 0); linkOf(t, s) != first {
			t.Fatalf("the path has the id %s, want the first one, %s", linkOf(t, s), first)
		}
	})
}
