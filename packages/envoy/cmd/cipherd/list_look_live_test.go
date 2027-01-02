//go:build unix

package main

import (
	"errors"
	"fmt"
	"slices"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/cipher/natslogin"
	"github.com/sjawhar/envoy/internal/testwait"
)

const (
	otherListIsInWithin   = 20 * time.Second
	secondQuestionIsOver  = 5*time.Second + natslogin.LookEvery + 2*time.Second
	aRefusedProgramsPause = time.Second
)

type listLook struct {
	generation    string
	finished      bool
	first, second []string
}

func (s *cutStand) lookOf(t *testing.T, session string) *listLook {
	t.Helper()
	var look listLook
	err := s.db.QueryRow(t.Context(), `select generation::text, finished_at is not null, first_absent, second_absent from session_list_looks where session = $1`, session).
		Scan(&look.generation, &look.finished, &look.first, &look.second)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil
	}
	if err != nil {
		t.Fatal(err)
	}
	slices.Sort(look.first)
	slices.Sort(look.second)
	return &look
}

type twoListed struct {
	pathSession
	stand             *cutStand
	url               string
	token, otherToken string
	conn              *nats.Conn
}

func (s *cutStand) twoListed(t *testing.T, name, url string) *twoListed {
	t.Helper()
	l := &twoListed{pathSession: s.session(t, name), stand: s, url: url}
	token, told, problem := l.pathSession.token(t, s.brokers[0])
	if told != "native" || problem != "" {
		t.Fatalf("the first token of %s names the path %q and the problem %q, want native and none", name, told, problem)
	}
	l.token = token
	l.signInAgain(t)
	l.otherToken = l.tokenWithAnotherList(t, s.brokers[1], "projects")
	return l
}

func (l *twoListed) signInAgain(t *testing.T) {
	t.Helper()
	l.conn = l.stand.in(t, l.pathSession, l.url, l.token)
}

func (l *twoListed) finished(t *testing.T) []string {
	t.Helper()
	return valueOf[[]string](t, l.stand, `select coalesce(array_agg(generation), '{}') from finished_looks where session = $1`, l.name)
}

func (l *twoListed) tryOther(t *testing.T) *nats.Conn {
	t.Helper()
	conn, err := l.signInAt(l.url, l.otherToken)
	if err == nil {
		t.Cleanup(conn.Close)
		return conn
	}
	if !l.stand.wasRefused(err) {
		t.Fatalf("the sign-in of %s with another list ended with %v, want in or refused", l.name, err)
	}
	return nil
}

func (l *twoListed) requireOtherRefused(t *testing.T, when string) {
	t.Helper()
	if conn := l.tryOther(t); conn != nil {
		t.Fatalf("the other list of %s got in %s", l.name, when)
	}
}

func (l *twoListed) awaitLook(t *testing.T, what string, is func(*listLook) bool) {
	t.Helper()
	testwait.WithinPolling(t, otherListIsInWithin, 20*time.Millisecond, "the look for "+l.name+" "+what, func() bool { return is(l.stand.lookOf(t, l.name)) })
}

func (l *twoListed) requireWorks(t *testing.T, conn *nats.Conn, whose string) {
	t.Helper()
	l.stand.nativeMail(t, l.pathSession, conn).requireFlows(t, l.name+" with "+whose)
}

func (l *twoListed) requireOtherIn(t *testing.T, conn *nats.Conn, since, over time.Time) {
	t.Helper()
	now := time.Now()
	t.Logf("the other list of %s is in %s after its first try, %s before the first list is over by itself", l.name, now.Sub(since).Round(time.Millisecond), over.Sub(now).Round(time.Second))
	if !now.Before(over) {
		t.Errorf("the other list of %s got in once the first one was over, so no look let it in", l.name)
	}
	if finished := l.finished(t); len(finished) != 1 {
		t.Errorf("the finished looks for %s are %q, want the one that let its other list in", l.name, finished)
	}
	stored := storedListOf(t, connectTo(t, l.stand.databaseURL), l.name)
	if stored == nil || !slices.Equal(stored.list.Projects, []string{otherProject}) {
		t.Errorf("the stored list of %s is %+v, want the other one", l.name, stored)
	}
	l.requireWorks(t, conn, "its other list")
	if again, err := l.signInAt(l.url, l.token); err == nil {
		again.Close()
		t.Errorf("the first list of %s got in again after the other one", l.name)
	} else if !l.stand.wasRefused(err) {
		t.Errorf("the sign-in of %s with its first list ended with %v, want the hub's refusal", l.name, err)
	}
}

func (s *cutStand) listIsOver(t *testing.T, session string) time.Time {
	t.Helper()
	return valueOf[time.Time](t, s, `select ends_at from session_lists where session = $1`, session)
}

func (s *cutStand) requireNothingCut(t *testing.T) {
	t.Helper()
	if rows := valueOf[int](t, s, `select count(*) from nats_cuts`); rows != 0 {
		t.Errorf("%d ends are stored, want none for a look", rows)
	}
	for process, broker := range s.brokers {
		if cuts := recordsWith(broker.Log(), natslogin.CutOfOne, nil); len(cuts) != 0 {
			t.Errorf("auth process %d had connections ended: %v, want none for a look", process, cuts)
		}
	}
}

func newListsStand(t *testing.T) *cutStand {
	t.Helper()
	s := newCutStandOn(t, deployedTimesBuild())
	s.startCutting(t, s.withEntries(twoLists()...)...)
	if _, err := s.db.Exec(t.Context(), `create table finished_looks (session text not null, generation text not null);
		create function note_finished_look() returns trigger language plpgsql security definer set search_path from current as $$
			begin insert into finished_looks values (new.session, new.generation::text); return null; end $$;
		create trigger note_finished_look after update of finished_at on session_list_looks for each row
			when (old.finished_at is null and new.finished_at is not null) execute function note_finished_look()`); err != nil {
		t.Fatal(err)
	}
	return s
}

func TestRestartedProgramChangesListAfterAbsentLook(t *testing.T) {
	t.Parallel()
	s := newListsStand(t)
	t.Run("on", func(t *testing.T) {
		onEachTransport(t, s.hubs[1], func(t *testing.T, transport, url string) {
			l := s.twoListed(t, "ses_restarted_"+transport, url)
			over := s.listIsOver(t, l.name)
			l.conn.Close()
			began := time.Now()
			program := l.programAt(t, url, l.clientAt(t, "http://"+s.brokers[1].Addr), nats.RetryOnFailedConnect(true))
			testwait.WithinPolling(t, otherListIsInWithin, 10*time.Millisecond, "the program of "+l.name+" to be in with its other list", program.IsConnected)
			l.requireOtherIn(t, program, began, over)
		})
	})
	s.requireNothingCut(t)
}

func TestPresentOrRenewedFirstListBlocksAReplacement(t *testing.T) {
	t.Parallel()
	s := newListsStand(t)
	everyServer := func(look *listLook) bool { return look != nil && len(look.first) == len(s.hubs) }
	t.Run("on", func(t *testing.T) {
		for name, run := range map[string]func(t *testing.T, l *twoListed){
			"the-first-stays-connected": func(t *testing.T, l *twoListed) {
				looks := map[string]bool{}
				for until := time.Now().Add(secondQuestionIsOver + 3*aRefusedProgramsPause); time.Now().Before(until); testwait.Pause(aRefusedProgramsPause) {
					l.requireOtherRefused(t, "while the first one was connected")
					if look := s.lookOf(t, l.name); look != nil {
						looks[look.generation] = true
					}
				}
				if finished := l.finished(t); len(looks) < 2 || len(finished) != 0 {
					t.Errorf("%d looks were stored and %q finished, want one after the other and none finished", len(looks), finished)
				}
				l.requireWorks(t, l.conn, "its first list")
			},
			"the-first-signs-in-again-after-both-answers": func(t *testing.T, l *twoListed) {
				l.conn.Close()
				l.requireOtherRefused(t, "before any look")
				l.awaitLook(t, "to be finished", func(look *listLook) bool { return look != nil && look.finished })
				l.signInAgain(t)
				l.requireOtherRefused(t, "by a look from before the first one signed in again")
				l.requireWorks(t, l.conn, "its first list")
			},
			"the-first-is-connected-at-the-first-question-alone": func(t *testing.T, l *twoListed) {
				l.requireOtherRefused(t, "before any look")
				l.awaitLook(t, "to have the answers to its first question", func(look *listLook) bool { return look == nil || everyServer(look) })
				l.conn.Close()
				testwait.Pause(secondQuestionIsOver)
				l.requireOtherRefused(t, "by a look that a connection had shown to")
				l.signInAgain(t)
				l.requireWorks(t, l.conn, "its first list")
			},
			"the-first-comes-and-goes-between-the-questions": func(t *testing.T, l *twoListed) {
				l.conn.Close()
				l.requireOtherRefused(t, "before any look")
				var before string
				l.awaitLook(t, "to have the answers to its first question", func(look *listLook) bool {
					if look != nil {
						before = look.generation
					}
					return everyServer(look)
				})
				l.signInAgain(t)
				over := s.listIsOver(t, l.name)
				l.conn.Close()
				began := time.Now()
				var in *nats.Conn
				var tried time.Time
				testwait.WithinPolling(t, otherListIsInWithin, 20*time.Millisecond, "the other list of "+l.name+" to be let in", func() bool {
					if time.Since(tried) >= aRefusedProgramsPause {
						tried = time.Now()
						in = l.tryOther(t)
					}
					return in != nil
				})
				if slices.Contains(l.finished(t), before) {
					t.Errorf("the look %s for %s was finished, although its first list signed in between the two questions", before, l.name)
				}
				l.requireOtherIn(t, in, began, over)
			},
		} {
			t.Run(name, func(t *testing.T) {
				t.Parallel()
				onEachTransport(t, s.hubs[2], func(t *testing.T, transport, url string) {
					run(t, s.twoListed(t, fmt.Sprintf("ses_%s_%s", name, transport), url))
				})
			})
		}
	})
	s.requireNothingCut(t)
}
