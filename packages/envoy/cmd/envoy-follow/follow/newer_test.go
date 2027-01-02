package follow

import (
	"context"
	"errors"
	"net/http"
	"slices"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/listenerwire"
	"github.com/sjawhar/envoy/listenerwire/native"
	"github.com/sjawhar/envoy/nativeclient"
)

func mailOn(topic, id string) nativeclient.Item {
	return nativeclient.Item{Mail: &nativeclient.SessionItem{Message: &nativeclient.SessionMessage{
		Mail: native.SessionMailCopy{OriginSubject: topic}, Envelope: listenerwire.Envelope{Topic: topic, EventID: id},
	}}}
}

func TestNewerCopy_WhatACopyHandsOnAfterEachWord(t *testing.T) {
	const (
		ownPush, other  = "notifications.github.acme.app.push", "notifications.team.old"
		issue, newsOfIt = "notifications.dispatch.issue.ACME-1.>", "notifications.dispatch.issue.ACME.ACME-1.comment.created"
	)
	for name, run := range map[string]struct {
		isNewer, isFresh bool
		own, others      []string
	}{
		"no newer copy runs":                       {isFresh: true, own: []string{"handled"}, others: []string{"handled"}},
		"Envoy does not say":                       {own: []string{"handled"}},
		"a newer copy runs":                        {isNewer: true, isFresh: true},
		"Envoy does not say whether it still runs": {isNewer: true},
	} {
		t.Run(name, func(t *testing.T) {
			for what, one := range map[string]struct {
				item   nativeclient.Item
				maxAge time.Duration
				want   []string
			}{
				"a message of an own topic":              {mailOn(ownPush, "e-1"), 10 * time.Second, run.own},
				"a message of another topic":             {mailOn(other, "e-1"), 0, run.others},
				"a message of an own topic, unreadable":  {nativeclient.Item{Mail: &nativeclient.SessionItem{Unreadable: &nativeclient.UnreadableSessionMessage{Mail: native.SessionMailCopy{OriginSubject: ownPush}}}}, 10 * time.Second, run.own},
				"a message of no known topic":            {nativeclient.Item{Mail: &nativeclient.SessionItem{Unreadable: &nativeclient.UnreadableSessionMessage{}}}, 0, run.others},
				"a gap in the mail, which has no topic":  {nativeclient.Item{Mail: &nativeclient.SessionItem{Gap: &nativeclient.SessionGap{}}}, 0, run.others},
				"a message that is given a second time":  {again(mailOn(ownPush, "e-1")), 10 * time.Second, run.own},
				"a message of a topic below the own one": {mailOn(ownPush+".main.extra", "e-1"), 10 * time.Second, run.own},
				"a message of a topic above the own one": {mailOn(strings.TrimSuffix(pushes, ".>"), "e-1"), 0, run.others},
				"a message of an own topic's newer form": {mailOn(newsOfIt, "e-1"), 10 * time.Second, run.own},
			} {
				synctest.Test(t, func(t *testing.T) {
					l := newLibrary(t, pushes, issue)
					l.hasItsList()
					synctest.Wait()
					var asked []time.Duration
					l.mu.Lock()
					l.word = func(maxAge time.Duration) (bool, bool) {
						if maxAge != beatsWithin {
							asked = append(asked, maxAge)
						}
						return run.isNewer, run.isFresh
					}
					l.mu.Unlock()
					l.gives("it", one.item)
					synctest.Wait()
					if !slices.Equal(asked, []time.Duration{one.maxAge}) {
						t.Errorf("%s: the command asks for a word of the age %v, want %v", what, asked, one.maxAge)
					}
					time.Sleep(20 * time.Second)
					synctest.Wait()
					l.wantsAnswers("it", one.want...)
					if got := len(l.bodies()); got != len(one.want) {
						t.Errorf("%s: the program gets it %d times, want %d", what, got, len(one.want))
					}
				})
			}
		})
	}
}

func again(i nativeclient.Item) nativeclient.Item {
	i.Mail.Message.GivenAt = 7
	return i
}

func TestNewerCopy_AnOlderCopyIsSilentUntilTheNewerOneHasEnded(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		l := newLibrary(t, pushes)
		l.answer = func(http.ResponseWriter, *http.Request, int) { time.Sleep(20 * time.Second) }
		l.adds("one", "two")
		synctest.Wait()
		l.says(true, true)
		time.Sleep(20 * time.Second)
		synctest.Wait()
		handled, _ := l.ends()
		l.wants("handled, the POST that was open when the newer copy came", handled, []string{"one"})
		l.says(true, false)
		time.Sleep(5 * time.Minute)
		synctest.Wait()
		l.wants("posted while the newer copy runs", l.bodies(), []string{"one"})
		if l.said("a newer copy of this program runs") != 1 || l.said("10m0s") != 1 || l.said("has ended") != 0 || l.failed != nil {
			t.Errorf("the older copy says %q, and ends with %v", l.lines, l.failed)
		}

		l.says(false, true)
		time.Sleep(time.Minute)
		synctest.Wait()
		l.wants("posted after the newer copy has ended", l.bodies(), []string{"one", "two"})
		if l.said("has ended, so this one goes on") != 1 {
			t.Errorf("the older copy says %q", l.lines)
		}
		_, putOff := l.ends()
		l.wants("put off", putOff, nil)
	})
}

func TestNewerCopy_AMessageThatTheProgramRefusesIsNotTriedAgainWhileANewerCopyRuns(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		l := newLibrary(t, pushes)
		l.hasItsList()
		l.answer = func(w http.ResponseWriter, _ *http.Request, _ int) { w.WriteHeader(http.StatusServiceUnavailable) }
		l.gives("it", mailOn("notifications.github.acme.app.push", "e-1"))
		time.Sleep(10 * time.Second)
		synctest.Wait()
		tried := len(l.bodies())
		l.says(true, true)
		time.Sleep(5 * time.Minute)
		synctest.Wait()
		if got := len(l.bodies()); tried < 2 || got != tried {
			t.Errorf("the older copy tries %d times before the newer one runs, and %d times after", tried, got-tried)
		}
		l.says(false, true)
		time.Sleep(2 * time.Minute)
		synctest.Wait()
		if got := len(l.bodies()); got <= tried {
			t.Error("the older copy does not try the message again once the newer one has ended")
		}
		l.wantsAnswers("it")
	})
}

func TestNewerCopy_AnOlderCopyEndsAfterTenMinutesAlsoWithoutAnyMessage(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		l := newLibrary(t, pushes)
		for _, d := range []time.Duration{9 * time.Minute, 9 * time.Minute} {
			l.says(true, true)
			time.Sleep(d)
			synctest.Wait()
			if l.failed != nil {
				t.Fatalf("the older copy ends after %v with %v", d, l.failed)
			}
			l.says(false, true)
			time.Sleep(time.Minute)
			synctest.Wait()
		}
		if got := l.said("a newer copy of this program runs"); got != 2 {
			t.Errorf("the older copy names a newer one %d times, want once for each: %q", got, l.lines)
		}
		l.says(true, true)
		time.Sleep(askedEvery)
		l.says(true, false)
		time.Sleep(standsBackFor + 2*wordCountsFor)
		synctest.Wait()
		if !errors.Is(l.failed, errNewerCopy) {
			t.Errorf("after more than ten minutes the older copy ends with %v", l.failed)
		}
	})
}

func TestNewerCopy_OneUnansweredQuestionHoldsUpNotEachMessage(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		asked := 0
		n := newNewerCopy(clock.Real(), func(string) {}, func(error) {}, func(ctx context.Context, _ time.Duration) (bool, bool) {
			asked++
			<-ctx.Done()
			return false, false
		})
		r := newRigThatAsks(t, func(ctx context.Context, _ bool) bool { return n.letsPost(ctx, true) })
		r.adds("one", "two", "three")
		time.Sleep(wordWithin)
		synctest.Wait()
		r.wants("posted after one question", r.bodies(), []string{"one", "two", "three"})
		time.Sleep(wordCountsFor)
		r.adds("four")
		time.Sleep(wordWithin)
		synctest.Wait()
		r.wants("posted after the next", r.bodies(), []string{"one", "two", "three", "four"})
		if asked != 2 {
			t.Errorf("the command asks %d times, want 2", asked)
		}
	})
}

func TestNewerCopy_AStopWaitsForNoWord(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		n := newNewerCopy(clock.Real(), func(string) {}, func(error) {}, func(ctx context.Context, _ time.Duration) (bool, bool) {
			<-ctx.Done()
			return false, false
		})
		r := newRigThatAsks(t, n.letsPost)
		go n.watches(r.ctx)
		synctest.Wait()
		r.adds("one")
		synctest.Wait()
		stopped := time.Now()
		r.stop()
		if <-r.ended; time.Since(stopped) != 0 {
			t.Errorf("the hand-over ends after %v, want at once", time.Since(stopped))
		}
		_, putOff := r.ends()
		r.wants("put off", putOff, []string{"one"})
		r.wants("posted", r.bodies(), nil)
	})
}

func TestNewerCopy_AStopIsNoEndOfTheNewerOne(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		var lines []string
		asked := 0
		n := newNewerCopy(clock.Real(), func(line string) { lines = append(lines, line) }, func(error) {}, func(ctx context.Context, _ time.Duration) (bool, bool) {
			if asked++; asked == 1 {
				return true, true
			}
			<-ctx.Done()
			return false, false
		})
		ctx, stop := context.WithCancel(t.Context())
		time.AfterFunc(time.Second, stop)
		n.watches(ctx)
		if asked != 2 || len(lines) != 1 || !strings.Contains(lines[0], "a newer copy of this program runs") {
			t.Errorf("after %d questions the older copy says %q at its stop, want that a newer one runs and no more", asked, lines)
		}
	})
}

func TestNewerCopy_AnOlderCopyWithoutMailHearsOfTheNewerOnesEndAtOnce(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		l := newLibrary(t, pushes)
		synctest.Wait()
		l.says(true, true)
		time.Sleep(time.Minute)
		synctest.Wait()
		stillRuns := true
		l.mu.Lock()
		l.word = func(maxAge time.Duration) (bool, bool) {
			stillRuns = stillRuns && maxAge == beatsWithin
			return stillRuns, true
		}
		l.mu.Unlock()
		time.Sleep(askedEvery)
		synctest.Wait()
		if l.said("has ended, so this one goes on") != 1 {
			t.Errorf("the older copy says %q, and its last heartbeat is no fresh word", l.lines)
		}
	})
}

func TestNewerCopy_AnOlderCopyLeavesTheListToTheNewerOne(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		l := newLibrary(t, pushes, team, agents)
		saves := func(n nativeclient.SessionNews) {
			l.host.Save(t.Context(), n, func(error) {})
			synctest.Wait()
		}
		saves(nativeclient.SessionNews{List: &nativeclient.SavedList{
			Topics: []string{pushes, team}, TakenOff: map[string]string{agents: native.SessionTopicReasonPrivateLane},
		}})
		wantsChanges(t, "while the list is its own", l.changes)
		l.says(true, true)
		saves(nativeclient.SessionNews{
			List:     listOf(pushes, dropped),
			TakenOff: []nativeclient.TopicNotice{{Topic: team, Reason: nativeclient.ChangedElsewhere}}, TakenOn: []nativeclient.TopicNotice{{Topic: dropped, Reason: nativeclient.ChangedElsewhere}},
		})
		time.Sleep(time.Minute)
		l.says(true, false)
		time.Sleep(5 * time.Minute)
		synctest.Wait()
		wantsChanges(t, "while the newer copy runs", l.changes)
		l.says(false, false)
		time.Sleep(time.Minute)
		synctest.Wait()
		wantsChanges(t, "without a fresh word", l.changes)
		l.says(false, true)
		time.Sleep(time.Minute)
		synctest.Wait()
		ids := wantsChanges(t, "after the newer copy has ended", l.changes, "follow "+team, "end "+dropped)
		saves(nativeclient.SessionNews{List: listOf(pushes, team), Answered: ids})
		time.Sleep(time.Minute)
		synctest.Wait()
		wantsChanges(t, "once the list is its own again", l.changes, "follow "+team, "end "+dropped)
		if got := l.said("following as"); got != 1 {
			t.Errorf("the older copy names its topics %d times, and they have not changed: %q", got, l.lines)
		}
	})
}

func TestNewerCopy_WithoutAWordTheCommandGoesOnAfterAShortTime(t *testing.T) {
	const lack = "Envoy does not say whether a newer copy of this program runs. Until it does, messages can be missing without a gap"
	ofDropped := under(7, dropped, "e-0")
	envoys := nativeclient.Item{Mail: &nativeclient.SessionItem{Gap: &nativeclient.SessionGap{Gap: native.SessionMailPageGap{GapID: "envoys"}}}}
	for name, row := range map[string]struct {
		handled uint64
		list    []string
		first   *nativeclient.Item
		want    []string
		ends    []string
	}{
		"a gap is due":                        {6, []string{pushes}, nil, []string{`"kind":"gap"`, "e-1", "e-2"}, nil},
		"another copy's topic is on the list": {8, []string{pushes, dropped}, nil, []string{"e-1", "e-2"}, []string{"end " + dropped}},
		"both":                                {6, []string{pushes, dropped}, nil, []string{`"kind":"gap"`, "e-1", "e-2"}, []string{"end " + dropped}},
		"a message of another copy's topic":   {8, []string{pushes, dropped}, &ofDropped, []string{"e-0", "e-1", "e-2"}, []string{"end " + dropped}},
		"a gap that Envoy brings":             {8, []string{pushes}, &envoys, []string{`"kind":"gap"`, "e-1", "e-2"}, nil},
	} {
		t.Run(name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				l := newLibrary(t, pushes)
				l.says(false, false)
				l.host.Tell(nativeclient.Word{Kind: nativeclient.WordLastHandled, LogID: "log", LogSeq: row.handled})
				l.host.Save(t.Context(), nativeclient.SessionNews{List: at(7, row.list...)}, func(error) {})
				if row.first != nil {
					l.gives("first", *row.first)
				}
				l.gives("one", under(7, "notifications.github.acme.app.push", "e-1"))
				time.Sleep(20 * time.Second)
				if synctest.Wait(); len(l.bodies()) != 0 || l.said(lack) != 0 {
					t.Errorf("after 20 seconds the program has %q, and the command says %q", l.bodies(), l.lines)
				}
				time.Sleep(25 * time.Second)
				l.gives("two", under(7, "notifications.github.acme.app.push", "e-2"))
				synctest.Wait()
				wantsBodies(t, "without a word", l.bodies(), row.want...)
				if l.said(lack) != 1 {
					t.Errorf("the command does not say once what it lacks: %q", l.lines)
				}
				wantsChanges(t, "without a word", l.changes)
				l.says(false, true)
				time.Sleep(time.Minute)
				synctest.Wait()
				wantsChanges(t, "with a word again", l.changes, row.ends...)
				wantsBodies(t, "with a word again", l.bodies(), row.want...)

				l.says(false, false)
				l.gives("three", under(7, dropped, "e-3"))
				time.Sleep(20 * time.Second)
				synctest.Wait()
				wantsBodies(t, "20 seconds after the word has gone again", l.bodies(), row.want...)
				time.Sleep(25 * time.Second)
				synctest.Wait()
				wantsBodies(t, "45 seconds after it", l.bodies(), append(row.want, "e-3")...)
				if l.said(lack) != 2 {
					t.Errorf("the command does not say again what it lacks: %q", l.lines)
				}
			})
		})
	}
}

func TestNewerCopy_ItsTimeIsNoWaitForTheList(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		l := newLibrary(t, pushes)
		l.host.Tell(nativeclient.Word{Kind: nativeclient.WordLastHandled, LogID: "log", LogSeq: 8})
		l.host.Save(t.Context(), nativeclient.SessionNews{List: at(7, pushes)}, func(error) {})
		l.says(true, true)
		l.host.Save(t.Context(), nativeclient.SessionNews{List: at(9, pushes, dropped)}, func(error) {})
		l.gives("own", under(9, "notifications.github.acme.app.push", "e-1"))
		time.Sleep(5*time.Minute + 4*time.Second)
		l.says(false, true)
		time.Sleep(28 * time.Second)
		synctest.Wait()
		wantsBodies(t, "while the ended copy's topic is on the list", l.bodies())
		l.host.Save(t.Context(), nativeclient.SessionNews{List: at(10, pushes), Answered: wantsChanges(t, "after the newer copy", l.changes, "end "+dropped)}, func(error) {})
		synctest.Wait()
		wantsBodies(t, "once the topic is off", l.bodies(), "e-1")
	})
}

func TestNewerCopy_AWordEndsTheTimeWithoutOne(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		l := newLibrary(t, pushes)
		saves := func(list uint64, answered []string, topics ...string) {
			l.host.Save(t.Context(), nativeclient.SessionNews{List: at(list, topics...), Answered: answered}, func(error) {})
			time.Sleep(20 * time.Second)
			synctest.Wait()
		}
		l.says(false, false)
		l.host.Tell(nativeclient.Word{Kind: nativeclient.WordLastHandled, LogID: "log", LogSeq: 8})
		saves(7, nil, pushes, dropped)
		time.Sleep(25 * time.Second)
		synctest.Wait()
		if l.said("Envoy does not say whether a newer copy of this program runs") != 1 {
			t.Fatalf("after 45 seconds without a word the command says %q", l.lines)
		}
		l.says(false, true)
		time.Sleep(askedEvery)
		synctest.Wait()
		saves(9, wantsChanges(t, "with a word", l.changes, "end "+dropped), pushes)

		l.gives("own", under(10, "notifications.github.acme.app.push", "e-1"))
		saves(10, nil, pushes, dropped)
		wantsBodies(t, "while the list holds another copy's topic again", l.bodies())
		saves(11, wantsChanges(t, "with that topic back", l.changes, "end "+dropped, "end "+dropped), pushes)
		wantsBodies(t, "once the topic is off", l.bodies(), "e-1")
	})
}

func TestNewerCopy_NobodyMissesAWordThatNothingNeeds(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		l := newLibrary(t, pushes)
		l.hasItsList()
		l.says(false, false)
		for range 12 {
			time.Sleep(askedEvery)
			l.gives("own", mailOn("notifications.github.acme.app.push", "e-1"))
		}
		if synctest.Wait(); len(l.bodies()) != 12 || l.said("Envoy does not say") != 0 {
			t.Errorf("the program gets %d of 12 messages, and the command says %q", len(l.bodies()), l.lines)
		}
	})
}

func wantsBodies(t *testing.T, when string, got []string, want ...string) {
	t.Helper()
	isRight := len(got) == len(want)
	for at := range min(len(got), len(want)) {
		part := want[at]
		if strings.HasPrefix(part, "e-") {
			part = `"event_id":"` + part + `"`
		}
		isRight = isRight && strings.Contains(got[at], part)
	}
	if !isRight {
		t.Errorf("%s the program has %q, want %q", when, got, want)
	}
}

func TestNewerCopy_AnOlderCopyGoesOnWithOneGapHoweverManyHaveRun(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		l := newLibrary(t, pushes, team)
		saves := func(n nativeclient.SessionNews) {
			l.host.Save(t.Context(), n, func(error) {})
			time.Sleep(time.Minute)
			synctest.Wait()
		}
		l.host.Tell(nativeclient.Word{Kind: nativeclient.WordLastHandled, LogID: "log", LogSeq: 8})
		saves(nativeclient.SessionNews{List: at(7, pushes, team)})
		l.says(true, true)
		for number, topics := range [][]string{{pushes, team}, {pushes}, {pushes, team}} {
			saves(nativeclient.SessionNews{List: at(uint64(10+number), topics...), SignedInElsewhere: true})
		}
		wantsBodies(t, "while the newer ones run", l.bodies())
		l.gives("own", under(12, "notifications.github.acme.app.push", "e-1"))
		l.says(false, true)
		time.Sleep(time.Minute)
		synctest.Wait()
		wantsBodies(t, "once the older copy goes on", l.bodies(), `"kind":"gap"`, "e-1")
		l.host.Save(t.Context(), nativeclient.SessionNews{List: at(13, pushes), SignedInElsewhere: true}, func(error) {})
		synctest.Wait()
		saves(nativeclient.SessionNews{List: at(14, pushes, team), Answered: wantsChanges(t, "on a list without an own topic", l.changes, "follow "+team)})
		wantsBodies(t, "with its own topic back", l.bodies(), `"kind":"gap"`, "e-1", `"kind":"gap"`)
	})
}

func TestNewerCopy_AnOlderCopyThatLacksATopicGetsOneGapWithIt(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		l := newLibrary(t, pushes, team)
		l.host.Tell(nativeclient.Word{Kind: nativeclient.WordLastHandled, LogID: "log", LogSeq: 8})
		l.host.Save(t.Context(), nativeclient.SessionNews{List: at(7, pushes, team)}, func(error) {})
		l.says(true, true)
		l.host.Save(t.Context(), nativeclient.SessionNews{List: at(10, pushes), SignedInElsewhere: true}, func(error) {})
		time.Sleep(time.Minute + time.Second)
		l.says(false, true)
		time.Sleep(askedEvery)
		synctest.Wait()
		ids := wantsChanges(t, "once the newer copy has ended", l.changes, "follow "+team)
		wantsBodies(t, "before its topic is back", l.bodies())
		l.says(false, false)
		l.host.Save(t.Context(), nativeclient.SessionNews{List: at(11, pushes, team), Answered: ids}, func(error) {})
		synctest.Wait()
		wantsBodies(t, "at once with its topic, also without a word", l.bodies(), `"kind":"gap"`)
		time.Sleep(time.Minute)
		synctest.Wait()
		wantsBodies(t, "a minute later", l.bodies(), `"kind":"gap"`)
	})
}

func TestNewerCopy_TheWholeListWaitsForAFreshWord(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		l := newLibrary(t, pushes, team)
		l.says(false, false)
		var said []string
		answers := 0
		l.host.WholeList(t.Context(), func(changes []nativeclient.TopicChange, known bool, err error) {
			answers++
			if said, _ = saysOf(changes); !known || err != nil {
				t.Errorf("the library hears that the list is known: %v (%v)", known, err)
			}
		})
		const lack = "Envoy does not say whether a newer copy of this program runs"
		time.Sleep(20 * time.Second)
		if synctest.Wait(); l.said(lack) != 0 {
			t.Errorf("after 20 seconds without a word the command says %q", l.lines)
		}
		time.Sleep(160 * time.Second)
		if synctest.Wait(); l.said(lack) != 1 {
			t.Errorf("after three minutes without a word the command says %q", l.lines)
		}
		time.Sleep(10 * time.Minute)
		if synctest.Wait(); l.said(lack) != 2 || answers != 0 || l.failed != nil {
			t.Errorf("after 13 minutes without a word the command says %q, has given its topics %d times, and ends with %v", l.lines, answers, l.failed)
		}
		l.says(false, true)
		time.Sleep(askedEvery)
		synctest.Wait()
		if want := []string{"follow " + pushes, "follow " + team}; answers != 1 || !slices.Equal(said, want) {
			t.Errorf("with a fresh word the command gives its topics %d times, as %q, want once %q", answers, said, want)
		}
		wantsChanges(t, "beside its answer", l.changes)
	})
}

func TestNewerCopy_AGapOfAListWaitsForAFreshWord(t *testing.T) {
	for name, isKnown := range map[string]bool{"a newer copy runs": true, "Envoy does not say": false} {
		t.Run(name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				l := newLibrary(t, pushes)
				l.says(isKnown, isKnown)
				var stored []error
				l.host.Save(t.Context(), nativeclient.SessionNews{Gap: &nativeclient.SessionGap{Gap: native.SessionMailPageGap{GapID: "g-1"}}}, func(err error) { stored = append(stored, err) })
				time.Sleep(20 * time.Second)
				if synctest.Wait(); len(stored) != 0 || len(l.bodies()) != 0 {
					t.Errorf("the library hears %v of the gap, and the program gets %q", stored, l.bodies())
				}
				l.stop()
				if synctest.Wait(); len(stored) != 1 || !errors.Is(stored[0], errStopping) {
					t.Errorf("at the stop the library hears %v, want that the gap is not stored", stored)
				}
			})
		})
	}
}
