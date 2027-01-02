package follow

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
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

type library struct {
	*rig
	word    func(maxAge time.Duration) (isNewer, isFresh bool)
	host    *host
	changes []nativeclient.TopicChange
	renewed int
	failed  error
	answers map[string][]string
	putOffs uint64
}

func (l *library) Change(changes ...nativeclient.TopicChange) {
	l.changes = append(l.changes, changes...)
}

func (l *library) SetRights(nativeclient.Rights) { l.renewed++ }

func (l *library) NewerCopy(_ context.Context, maxAge time.Duration) (isNewer, isFresh bool) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.word(maxAge)
}

func (l *library) says(isNewer, isFresh bool) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.word = func(time.Duration) (bool, bool) { return isNewer, isFresh }
}

func newLibrary(t *testing.T, topics ...string) *library {
	l := &library{answers: map[string][]string{}}
	fails := func(err error) { l.failed = err }
	newer := newNewerCopy(clock.Real(), func(line string) { l.h.say(line) }, fails, l.NewerCopy)
	l.rig = newRigThatAsks(t, newer.letsPost)
	l.says(false, true)
	l.host = &host{
		program: "program_a_b_c", out: l.h, list: newTopicList(topics), say: l.h.say, fails: fails,
		session: func() sessionOf { return l }, newer: newer, clock: clock.Real(), isDue: make(chan struct{}, 1),
	}
	go l.host.watches(l.ctx)
	return l
}

func (l *library) hasItsList() {
	l.host.Tell(nativeclient.Word{Kind: nativeclient.WordLastHandled})
	l.host.Save(l.t.Context(), nativeclient.SessionNews{List: listOf(l.host.list.wants...)}, func(error) {})
}

func (l *library) gives(name string, item nativeclient.Item) {
	l.t.Helper()
	item.PutOffs = l.putOffs
	err := l.host.Give(l.t.Context(), item, func(a nativeclient.Answer) uint64 {
		l.mu.Lock()
		defer l.mu.Unlock()
		word := "never"
		switch a {
		case nativeclient.Handled:
			word = "handled"
		case nativeclient.NotNow:
			word = "not now"
			l.putOffs++
		}
		l.answers[name] = append(l.answers[name], word)
		return l.putOffs
	})
	if err != nil {
		l.t.Errorf("the host refuses %s: %v", name, err)
	}
}

func messageOf(project, id string) nativeclient.Item {
	return nativeclient.Item{Mail: &nativeclient.SessionItem{Message: &nativeclient.SessionMessage{
		Mail: native.SessionMailCopy{OriginProject: project, OriginSubject: "notifications.github.acme.app.push"}, Envelope: listenerwire.Envelope{Topic: pushes, EventID: id},
	}}}
}

func (l *library) wantsAnswers(name string, want ...string) {
	l.t.Helper()
	l.mu.Lock()
	defer l.mu.Unlock()
	if !slices.Equal(l.answers[name], want) {
		l.t.Errorf("the library hears %q of %s, want %q", l.answers[name], name, want)
	}
}

func (l *library) said(part string) int {
	l.mu.Lock()
	defer l.mu.Unlock()
	return strings.Count(strings.Join(l.lines, "\n"), part)
}

func TestHost_AMessageIsHandledOnlyAfterTheProgramsWord(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		l := newLibrary(t, pushes)
		l.hasItsList()
		release := make(chan struct{})
		l.answer = func(http.ResponseWriter, *http.Request, int) { <-release }
		l.gives("one", messageOf("ACME", "e-1"))
		synctest.Wait()
		l.wantsAnswers("one")
		close(release)
		synctest.Wait()
		l.wantsAnswers("one", "handled")
		if got := l.bodies(); len(got) != 1 || !strings.Contains(got[0], `"event_id":"e-1"`) {
			t.Errorf("the program got %q", got)
		}
	})
}

func TestHost_AChangeOfTheListWaitsForNoTimer(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		l := newLibrary(t, pushes, team)
		synctest.Wait()
		var ids []string
		l.host.WholeList(t.Context(), func(changes []nativeclient.TopicChange, _ bool, _ error) { _, ids = saysOf(changes) })
		synctest.Wait()
		if len(ids) != 2 {
			t.Errorf("the library gets %q for the whole list at once, want 2 changes", ids)
		}
		l.host.Save(t.Context(), nativeclient.SessionNews{List: listOf(pushes, team, dropped), Answered: ids}, func(error) {})
		synctest.Wait()
		wantsChanges(t, "at once", l.changes, "end "+dropped)
	})
}

func TestHost_AMessageForTheRecordAloneDoesNotReachTheProgram(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		l := newLibrary(t, pushes)
		message := messageOf("ACME", "e-1")
		message.RecordOnly = true
		l.gives("it", message)
		time.Sleep(time.Minute)
		synctest.Wait()
		l.wantsAnswers("it", "never")
		if got := l.bodies(); len(got) != 0 {
			t.Errorf("the program gets %q", got)
		}
	})
}

func TestHost_AGapOfAListIsStoredOnlyAfterTheProgramsWord(t *testing.T) {
	gap := &nativeclient.SessionGap{Gap: native.SessionMailPageGap{GapID: "g-1"}}
	for name, run := range map[string]struct {
		stops bool
		want  error
	}{"the program takes it": {}, "the command stops": {stops: true, want: errStopping}} {
		t.Run(name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				l := newLibrary(t, pushes)
				isUp := false
				l.answer = func(w http.ResponseWriter, _ *http.Request, _ int) {
					l.mu.Lock()
					defer l.mu.Unlock()
					if !isUp {
						w.WriteHeader(http.StatusServiceUnavailable)
					}
				}
				var stored []error
				l.host.Save(t.Context(), nativeclient.SessionNews{List: listOf(pushes), Gap: gap}, func(err error) { stored = append(stored, err) })
				time.Sleep(10 * time.Second)
				synctest.Wait()
				if len(stored) != 0 || l.said("g-1") == 0 {
					t.Errorf("before the program takes the gap the library hears %v, and the gap is named %d times", stored, l.said("g-1"))
				}
				l.mu.Lock()
				isUp = true
				l.mu.Unlock()
				if run.stops {
					l.stop()
				} else {
					time.Sleep(time.Minute)
				}
				synctest.Wait()
				if len(stored) != 1 || !errors.Is(stored[0], run.want) {
					t.Errorf("the library hears %v, want %v", stored, run.want)
				}
			})
		})
	}
}

func TestHost_MailThatCanBeMissingIsAGapOfItsOwn(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		l := newLibrary(t, pushes)
		at := time.Date(2027, 1, 2, 3, 4, 5, 0, time.UTC)
		mayTake, taken := 0, []string(nil)
		l.answer = func(w http.ResponseWriter, _ *http.Request, n int) {
			l.mu.Lock()
			defer l.mu.Unlock()
			if len(taken) == mayTake {
				w.WriteHeader(http.StatusServiceUnavailable)
				return
			}
			taken = append(taken, l.got[n-1].body)
		}
		takes := func(n int) {
			l.mu.Lock()
			mayTake = n
			l.mu.Unlock()
			time.Sleep(time.Minute)
			synctest.Wait()
		}
		var stored []error
		saves := func(missing ...nativeclient.MissingMail) {
			l.host.Save(t.Context(), nativeclient.SessionNews{Missing: missing}, func(err error) { stored = append(stored, err) })
		}
		saves(nativeclient.MissingMail{Project: "ACME", Since: at})
		if synctest.Wait(); len(stored) != 1 || len(l.bodies()) != 0 || l.said("2027-01-02T03:04:05Z") != 1 || l.said("ACME") != 0 {
			t.Errorf("for a project that is still private the library hears %v, the program gets %q, and the command says %q", stored, l.bodies(), l.lines)
		}
		saves(nativeclient.MissingMail{}, nativeclient.MissingMail{Project: "ACME", Since: at, Until: at.Add(time.Hour)}, nativeclient.MissingMail{Project: "OPS", Since: at, Until: at.Add(-time.Hour)})
		time.Sleep(10 * time.Second)
		if synctest.Wait(); len(stored) != 1 {
			t.Errorf("before the program takes the gaps the library hears %v", stored[1:])
		}
		refused := l.bodies()
		if takes(1); len(stored) != 1 {
			t.Errorf("after the program took one of three gaps the library hears %v", stored[1:])
		}
		if takes(3); len(stored) != 2 || stored[1] != nil {
			t.Errorf("after the program took the gaps the library hears %v", stored[1:])
		}
		got := taken
		if len(got) != 3 || len(refused) < 2 || got[0] != refused[0] || refused[0] != refused[1] {
			t.Fatalf("the program refuses %q and takes %q, want three gaps, the first as it came before", refused, got)
		}
		ids := map[string]bool{}
		for i, since := range []uint64{0, uint64(at.UnixMilli()), uint64(at.UnixMilli())} {
			var gap gapBody
			if err := json.Unmarshal([]byte(got[i]), &gap); err != nil || gap.Kind != "gap" || gap.Since != since || gap.EventID == "" {
				t.Errorf("the program gets %s (%v), want a gap since %d", got[i], err, since)
			}
			ids[gap.EventID] = true
		}
		if len(ids) != 3 {
			t.Errorf("the three gaps have the ids %v", ids)
		}
	})
}

func TestHost_ATopicThatComesOntoTheListBringsAGapAfterIt(t *testing.T) {
	for name, row := range map[string]struct {
		before []nativeclient.SessionNews
		answer nativeclient.SessionNews
		want   int
	}{
		"an own topic that the list did not hold": {
			[]nativeclient.SessionNews{{List: listOf(pushes)}}, nativeclient.SessionNews{List: listOf(pushes, team)}, 1,
		},
		"one that another copy had taken off": {
			[]nativeclient.SessionNews{{List: listOf(pushes, team)}, {List: listOf(pushes), TakenOff: []nativeclient.TopicNotice{{Topic: team, Reason: nativeclient.ChangedElsewhere}}}},
			nativeclient.SessionNews{List: listOf(pushes, team)}, 1,
		},
		"one that another copy had taken off after a first start": {
			[]nativeclient.SessionNews{{ListWasAsked: true}, {List: listOf(pushes, team)}, {List: listOf(pushes), TakenOff: []nativeclient.TopicNotice{{Topic: team, Reason: nativeclient.ChangedElsewhere}}}},
			nativeclient.SessionNews{List: listOf(pushes, team)}, 1,
		},
		"one gap for two topics": {
			[]nativeclient.SessionNews{{List: listOf()}}, nativeclient.SessionNews{List: listOf(pushes, team)}, 1,
		},
		"Envoy's own gap beside the topic stands for both": {
			[]nativeclient.SessionNews{{List: listOf(pushes)}}, nativeclient.SessionNews{List: listOf(pushes, team), Gap: &nativeclient.SessionGap{Gap: native.SessionMailPageGap{GapID: "envoys", OpenStart: true}}}, 1,
		},
		"a first start, whose gap Envoy brings with the mail": {
			[]nativeclient.SessionNews{{ListWasAsked: true}}, nativeclient.SessionNews{List: listOf(pushes, team)}, 0,
		},
		"the list as a restart finds it": {nil, nativeclient.SessionNews{List: listOf(pushes, team)}, 0},
		"the same list once more":        {[]nativeclient.SessionNews{{List: listOf(pushes, team)}}, nativeclient.SessionNews{List: listOf(pushes, team)}, 0},
		"a topic that only another copy follows": {
			[]nativeclient.SessionNews{{List: listOf(pushes, team)}}, nativeclient.SessionNews{List: listOf(pushes, team, dropped), TakenOn: []nativeclient.TopicNotice{{Topic: dropped, Reason: nativeclient.ChangedElsewhere}}}, 0,
		},
	} {
		t.Run(name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				l := newLibrary(t, pushes, team)
				stored := 0
				save := func(n nativeclient.SessionNews) {
					l.host.Save(t.Context(), n, func(err error) {
						if err != nil {
							t.Errorf("the library hears %v", err)
						}
						stored++
					})
					synctest.Wait()
				}
				for _, n := range row.before {
					save(n)
					if n.ListWasAsked {
						l.host.WholeList(t.Context(), func([]nativeclient.TopicChange, bool, error) {})
						synctest.Wait()
					}
				}
				if got := l.bodies(); len(got) != 0 || stored != len(row.before) {
					t.Fatalf("before the topic is on the list the program gets %q, and %d of %d news are stored", got, stored, len(row.before))
				}
				l.answer = func(w http.ResponseWriter, _ *http.Request, n int) {
					if n == 1 {
						w.WriteHeader(http.StatusServiceUnavailable)
					}
				}
				save(row.answer)
				if row.want != 0 && stored != len(row.before) {
					t.Error("the news are stored though the program has refused the gap")
				}
				time.Sleep(time.Minute)
				synctest.Wait()
				got := l.bodies()
				if len(got) != 2*row.want || stored != len(row.before)+1 {
					t.Fatalf("the program gets %q and %d news are stored, want %d gap, refused once and taken", got, stored, row.want)
				}
				if row.want != 0 && (got[0] != got[1] || !strings.Contains(got[0], `"kind":"gap"`)) {
					t.Errorf("the program gets %q, want the same gap twice", got)
				}
			})
		})
	}
}

func at(number uint64, topics ...string) *nativeclient.SavedList {
	return &nativeclient.SavedList{At: nativeclient.ListAt{LogID: "log", ListSeq: number}, Topics: topics}
}

func under(list uint64, topic, id string) nativeclient.Item {
	item := mailOn(topic, id)
	item.Mail.Message.Mail.LogID, item.Mail.Message.Mail.ListSeq = "log", list
	return item
}

func TestHost_NoMessageComesBeforeTheListIsTheCommandsOwn(t *testing.T) {
	for name, row := range map[string]struct {
		left  []string
		names int
	}{
		"Envoy takes the topic off":              {[]string{pushes}, 0},
		"Envoy answers and keeps it on the list": {[]string{pushes, dropped}, 1},
	} {
		t.Run(name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				l := newLibrary(t, pushes)
				asked := 0
				l.mu.Lock()
				l.word = func(maxAge time.Duration) (bool, bool) {
					if maxAge <= wordCountsFor {
						asked++
					}
					return false, true
				}
				l.mu.Unlock()
				posts := func(when string, want int) {
					t.Helper()
					time.Sleep(5 * time.Second)
					if synctest.Wait(); len(l.bodies()) != want {
						t.Fatalf("%s the program gets %q, want %d messages", when, l.bodies(), want)
					}
				}
				l.host.Tell(nativeclient.Word{Kind: nativeclient.WordLastHandled, LogID: "log", LogSeq: 1})
				l.gives("own", under(2, "notifications.github.acme.app.push", "e-1"))
				l.gives("other", under(2, dropped, "e-2"))
				time.Sleep(14 * time.Second)
				if synctest.Wait(); l.said("no message is handed on") != 0 {
					t.Error("the command names a wait of 14 seconds, want none under 15")
				}
				posts("before the list is known", 0)
				l.host.Save(t.Context(), nativeclient.SessionNews{List: at(1, pushes)}, func(error) {})
				asked = 0
				posts("while the command knows an older list than the messages", 0)
				if asked == 0 {
					t.Error("the command waits for the newer list and does not ask for it")
				}
				l.host.Save(t.Context(), nativeclient.SessionNews{List: at(2, pushes, dropped)}, func(error) {})
				posts("while the list holds the topic of another copy", 0)
				_, ids := saysOf(l.changes)
				answered := time.Now()
				l.host.Save(t.Context(), nativeclient.SessionNews{List: at(3, row.left...), Answered: ids}, func(error) {})
				synctest.Wait()
				if got := l.bodies(); len(got) != 2 || time.Since(answered) != 0 || l.said("messages go on") != 1 {
					t.Errorf("right after the answer the program gets %q, want both messages, and the command says:\n%s", got, strings.Join(l.lines, "\n"))
				}
				l.wantsAnswers("own", "handled")
				l.wantsAnswers("other", "handled")
				if got := l.said(dropped + "\n    is not in the command: Envoy keeps it"); got != row.names {
					t.Errorf("the command says %d times that Envoy keeps the topic, want %d", got, row.names)
				}
			})
		})
	}
}

func TestHost_AMessageWaitsForAListThatDoesNotComeForAShortTimeOnly(t *testing.T) {
	const withoutIt = "the list of topics has not come right within 30s, so messages go on without it"
	for name, row := range map[string]struct {
		list    *nativeclient.SavedList
		under   uint64
		changes []string
		why     string
	}{
		"Envoy has not said its list":              {nil, 7, nil, "Envoy has not said yet"},
		"no answer to the end of a topic":          {at(7, pushes, dropped), 7, []string{"end " + dropped}, "the list of topics still holds " + dropped},
		"no answer with the list that it has made": {at(7, pushes), 9, nil, "Envoy has a newer list"},
	} {
		for answers, isFresh := range map[string]bool{"it still answers heartbeats": true, "it answers nothing": false} {
			t.Run(name+", "+answers, func(t *testing.T) {
				synctest.Test(t, func(t *testing.T) {
					l := newLibrary(t, pushes)
					passes := func(d time.Duration, list uint64, ids ...string) {
						time.Sleep(d)
						for _, id := range ids {
							l.gives(id, under(list, "notifications.github.acme.app.push", id))
						}
						synctest.Wait()
					}
					l.host.Tell(nativeclient.Word{Kind: nativeclient.WordLastHandled, LogID: "log", LogSeq: 20})
					if row.list != nil {
						l.host.Save(t.Context(), nativeclient.SessionNews{List: row.list}, func(error) {})
					}
					synctest.Wait()
					ids := wantsChanges(t, "before the wait", l.changes, row.changes...)
					l.says(false, isFresh)
					passes(0, row.under, "e-1")
					passes(25*time.Second, row.under)
					wantsBodies(t, "after 25 seconds", l.bodies())
					if l.said("no message is handed on: "+row.why) != 1 {
						t.Errorf("the command does not say once that it waits since %q: %q", row.why, l.lines)
					}
					passes(10*time.Second, row.under, "e-2", "e-3")
					passes(time.Hour, row.under, "e-4")
					wantsBodies(t, "after 35 seconds and an hour", l.bodies(), "e-1", "e-2", "e-3", "e-4")
					if l.said(withoutIt) != 1 {
						t.Errorf("the command does not say once that it goes on without the list: %q", l.lines)
					}

					l.says(false, true)
					l.host.Save(t.Context(), nativeclient.SessionNews{List: at(10, pushes), Answered: ids}, func(error) {})
					passes(time.Minute, 11, "e-5")
					passes(25*time.Second, 11)
					wantsBodies(t, "in the next wait after a right list", l.bodies(), "e-1", "e-2", "e-3", "e-4")
					l.host.Save(t.Context(), nativeclient.SessionNews{List: at(11, pushes)}, func(error) {})
					passes(0, 11)
					wantsBodies(t, "with the answer", l.bodies(), "e-1", "e-2", "e-3", "e-4", "e-5")
					passes(0, 12, "e-6")
					passes(35*time.Second, 12)
					wantsBodies(t, "after the next wait", l.bodies(), "e-1", "e-2", "e-3", "e-4", "e-5", "e-6")
					if l.said(withoutIt) != 2 {
						t.Errorf("the command does not say again that it goes on without the list: %q", l.lines)
					}
				})
			})
		}
	}
}

func TestHost_NeitherAGapNorARefusalBeginsTheWaitForTheListAnew(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		l := newLibrary(t, pushes)
		l.answer = func(w http.ResponseWriter, _ *http.Request, n int) {
			if n == 2 {
				w.WriteHeader(http.StatusServiceUnavailable)
			}
		}
		l.host.Tell(nativeclient.Word{Kind: nativeclient.WordLastHandled, LogID: "log", LogSeq: 20})
		l.host.Save(t.Context(), nativeclient.SessionNews{List: at(7, pushes, dropped)}, func(error) {})
		l.gives("own", under(7, "notifications.github.acme.app.push", "e-1"))
		time.Sleep(20 * time.Second)
		l.host.Save(t.Context(), nativeclient.SessionNews{Missing: []nativeclient.MissingMail{{Since: time.UnixMilli(1)}}}, func(error) {})
		synctest.Wait()
		wantsBodies(t, "after 20 seconds", l.bodies(), `"kind":"gap"`)
		time.Sleep(16 * time.Second)
		synctest.Wait()
		wantsBodies(t, "after 36 seconds", l.bodies(), `"kind":"gap"`, "e-1", "e-1")
		l.wantsAnswers("own", "handled")
	})
}

func TestHost_AnOlderListDoesNotBeginTheWaitForTheListAnew(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		l := newLibrary(t, pushes)
		l.host.Tell(nativeclient.Word{Kind: nativeclient.WordLastHandled, LogID: "log", LogSeq: 20})
		l.gives("own", under(9, "notifications.github.acme.app.push", "e-1"))
		time.Sleep(25 * time.Second)
		l.host.Save(t.Context(), nativeclient.SessionNews{List: at(7, pushes)}, func(error) {})
		time.Sleep(15 * time.Second)
		synctest.Wait()
		wantsBodies(t, "after 40 seconds", l.bodies(), "e-1")
	})
}

func TestHost_AMessageUnderAnOlderListDoesNotBeginTheWaitForTheListAnew(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		l := newLibrary(t, pushes)
		l.host.Tell(nativeclient.Word{Kind: nativeclient.WordLastHandled, LogID: "log", LogSeq: 20})
		l.host.Save(t.Context(), nativeclient.SessionNews{List: at(7, pushes)}, func(error) {})
		l.gives("a", under(9, "notifications.github.acme.app.push", "e-1"))
		time.Sleep(40 * time.Second)
		l.gives("b", under(7, "notifications.github.acme.app.push", "e-2"))
		l.gives("c", under(9, "notifications.github.acme.app.push", "e-3"))
		time.Sleep(5 * time.Second)
		synctest.Wait()
		wantsBodies(t, "after 45 seconds", l.bodies(), "e-1", "e-2", "e-3")
	})
}

func TestHost_AListForTheFirstHeldMessageAloneDoesNotBeginTheWaitAnew(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		l := newLibrary(t, pushes)
		l.host.Tell(nativeclient.Word{Kind: nativeclient.WordLastHandled, LogID: "log", LogSeq: 20})
		l.host.Save(t.Context(), nativeclient.SessionNews{List: at(7, pushes)}, func(error) {})
		l.gives("a", under(9, "notifications.github.acme.app.push", "e-1"))
		l.gives("b", under(12, "notifications.github.acme.app.push", "e-2"))
		time.Sleep(40 * time.Second)
		synctest.Wait()
		wantsBodies(t, "without the list", l.bodies(), "e-1", "e-2")
		l.host.Save(t.Context(), nativeclient.SessionNews{List: at(9, pushes)}, func(error) {})
		l.gives("c", under(12, "notifications.github.acme.app.push", "e-3"))
		time.Sleep(5 * time.Second)
		synctest.Wait()
		wantsBodies(t, "5 seconds after a list that is still too old", l.bodies(), "e-1", "e-2", "e-3")
	})
}

func TestHost_AnEndThatEnvoyRefusesEndsTheWaitForTheList(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		l := newLibrary(t, pushes)
		l.host.Tell(nativeclient.Word{Kind: nativeclient.WordLastHandled, LogID: "log", LogSeq: 20})
		l.host.Save(t.Context(), nativeclient.SessionNews{List: at(7, pushes, dropped)}, func(error) {})
		l.gives("a", under(7, "notifications.github.acme.app.push", "e-1"))
		time.Sleep(20 * time.Second)
		l.host.Save(t.Context(), nativeclient.SessionNews{Answered: wantsChanges(t, "before the answer", l.changes, "end "+dropped)}, func(error) {})
		synctest.Wait()
		wantsBodies(t, "once Envoy keeps the topic", l.bodies(), "e-1")
		l.gives("b", under(9, "notifications.github.acme.app.push", "e-2"))
		time.Sleep(25 * time.Second)
		synctest.Wait()
		wantsBodies(t, "25 seconds into the next wait", l.bodies(), "e-1")
	})
}

func TestHost_TheWholeListEndsTheWaitForTheList(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		l := newLibrary(t, pushes)
		l.says(false, true)
		l.host.Tell(nativeclient.Word{Kind: nativeclient.WordLastHandled, LogID: "log", LogSeq: 20})
		l.gives("a", under(1, "notifications.github.acme.app.push", "e-1"))
		time.Sleep(20 * time.Second)
		l.host.WholeList(t.Context(), func([]nativeclient.TopicChange, bool, error) {})
		time.Sleep(6 * time.Second)
		synctest.Wait()
		wantsBodies(t, "after the whole list is named", l.bodies(), "e-1")
		l.host.Save(t.Context(), nativeclient.SessionNews{List: at(7, pushes, dropped)}, func(error) {})
		time.Sleep(6 * time.Second)
		l.gives("b", under(7, "notifications.github.acme.app.push", "e-2"))
		time.Sleep(6 * time.Second)
		synctest.Wait()
		wantsBodies(t, "6 seconds into the next wait", l.bodies(), "e-1")
	})
}

func TestHost_TheWholeListEndsTheWaitForTheListAlsoWhileNoMessageWaits(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		l := newLibrary(t, pushes)
		l.says(false, true)
		l.host.Tell(nativeclient.Word{Kind: nativeclient.WordLastHandled, LogID: "log", LogSeq: 20})
		l.gives("a", under(1, "notifications.github.acme.app.push", "e-1"))
		time.Sleep(time.Minute)
		synctest.Wait()
		wantsBodies(t, "without the list", l.bodies(), "e-1")
		l.host.WholeList(t.Context(), func([]nativeclient.TopicChange, bool, error) {})
		time.Sleep(10 * time.Second)
		l.host.Save(t.Context(), nativeclient.SessionNews{List: at(7, pushes, dropped)}, func(error) {})
		time.Sleep(10 * time.Second)
		l.gives("b", under(7, "notifications.github.acme.app.push", "e-2"))
		time.Sleep(20 * time.Second)
		synctest.Wait()
		wantsBodies(t, "20 seconds into the next wait", l.bodies(), "e-1")
	})
}

func TestHost_ARightListEndsTheWaitForItAlsoWhereNoMessageCame(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		l := newLibrary(t, pushes)
		l.host.Tell(nativeclient.Word{Kind: nativeclient.WordLastHandled, LogID: "log", LogSeq: 20})
		l.host.Save(t.Context(), nativeclient.SessionNews{List: at(7, pushes)}, func(error) {})
		l.gives("a", under(9, "notifications.github.acme.app.push", "e-1"))
		time.Sleep(40 * time.Second)
		l.host.Save(t.Context(), nativeclient.SessionNews{List: at(9, pushes)}, func(error) {})
		l.host.Save(t.Context(), nativeclient.SessionNews{List: at(10, pushes, dropped)}, func(error) {})
		l.gives("b", under(10, "notifications.github.acme.app.push", "e-2"))
		time.Sleep(25 * time.Second)
		synctest.Wait()
		wantsBodies(t, "25 seconds into the next wait", l.bodies(), "e-1")
	})
}

func TestHost_AGapThatIsDueComesAlsoWhileTheListKeepsChanging(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		l := newLibrary(t, pushes)
		l.host.Tell(nativeclient.Word{Kind: nativeclient.WordLastHandled, LogID: "log", LogSeq: 6})
		l.gives("own", under(7, "notifications.github.acme.app.push", "e-1"))
		for n := range 12 {
			if n == 7 {
				wantsBodies(t, "after 28 seconds", l.bodies())
			}
			_, ids := saysOf(l.changes)
			l.host.Save(t.Context(), nativeclient.SessionNews{List: at(uint64(7+n), pushes, fmt.Sprintf("notifications.team.other-%d", n)), Answered: ids}, func(error) {})
			time.Sleep(4 * time.Second)
			synctest.Wait()
		}
		wantsBodies(t, "after 48 seconds", l.bodies(), `"kind":"gap"`, "e-1")

		l.host.Save(t.Context(), nativeclient.SessionNews{List: at(30, "notifications.team.other"), SignedInElsewhere: true}, func(error) {})
		synctest.Wait()
		wantsBodies(t, "while the topic is not back after another copy", l.bodies(), `"kind":"gap"`, "e-1")
		_, ids := saysOf(l.changes)
		l.host.Save(t.Context(), nativeclient.SessionNews{List: at(31, pushes), Answered: ids}, func(error) {})
		time.Sleep(time.Minute)
		synctest.Wait()
		wantsBodies(t, "with the topic back", l.bodies(), `"kind":"gap"`, "e-1", `"kind":"gap"`)
	})
}

func TestHost_ATopicThatEnvoyPutsOffStopsNothing(t *testing.T) {
	for name, row := range map[string]struct {
		first nativeclient.SessionNews
		asks  []string
		putBy string
	}{
		"the command asks for it":          {nativeclient.SessionNews{List: at(1, pushes)}, []string{"follow " + agents, "end " + dropped}, "follow-1"},
		"Envoy names it before the asking": {nativeclient.SessionNews{List: at(1, pushes), Changes: []nativeclient.TopicChange{{ID: "envoys", Topic: agents}}}, []string{"end " + dropped}, "envoys"},
	} {
		t.Run(name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				l := newLibrary(t, pushes, agents)
				saves := func(n nativeclient.SessionNews) {
					l.host.Save(t.Context(), n, func(error) {})
					time.Sleep(time.Minute)
					synctest.Wait()
				}
				l.host.Tell(nativeclient.Word{Kind: nativeclient.WordLastHandled, LogID: "log", LogSeq: 9})
				saves(row.first)
				saves(nativeclient.SessionNews{List: at(2, pushes, dropped)})
				ids := wantsChanges(t, "while Envoy puts a topic off", l.changes, row.asks...)
				if len(ids) != len(row.asks) {
					return
				}
				l.gives("own", under(2, "notifications.github.acme.app.push", "e-1"))
				if synctest.Wait(); len(l.bodies()) != 0 {
					t.Fatalf("while the list holds the topic of another copy the program gets %q", l.bodies())
				}
				saves(nativeclient.SessionNews{List: at(3, pushes), Answered: ids[len(ids)-1:]})
				l.wantsAnswers("own", "handled")
				saves(nativeclient.SessionNews{List: at(4, pushes, agents), Answered: []string{row.putBy}})
				if got := l.bodies(); len(got) != 2 || !strings.Contains(got[1], `"kind":"gap"`) {
					t.Errorf("once Envoy takes the topic the program has %q, want its gap after the message", got)
				}
				wantsChanges(t, "in the end", l.changes, row.asks...)
			})
		})
	}
}

func TestHost_ACopyAloneHandsOnWithoutAWait(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		const sent = 400
		l := newLibrary(t, pushes)
		l.host.Tell(nativeclient.Word{Kind: nativeclient.WordLastHandled, LogID: "log", LogSeq: 8})
		l.host.Save(t.Context(), nativeclient.SessionNews{List: at(7, pushes)}, func(error) {})
		l.says(false, false)
		began := time.Now()
		for n := range sent {
			l.gives(fmt.Sprint(n), under(7, "notifications.github.acme.app.push", fmt.Sprint("e-", n)))
		}
		synctest.Wait()
		if got := len(l.bodies()); got != sent || time.Since(began) != 0 {
			t.Errorf("while Envoy does not say whether a newer copy runs, a copy alone hands on %d of %d messages in %v, want all at once", got, sent, time.Since(began))
		}
	})
}

func TestHost_AStartBringsTheGapAgainUntilAMessageOfTheListIsHandled(t *testing.T) {
	handled := func(number uint64) func(*library) {
		return func(l *library) {
			l.host.Tell(nativeclient.Word{Kind: nativeclient.WordLastHandled, LogID: "log", LogSeq: number})
		}
	}
	list := func(l *library) {
		l.host.Save(l.t.Context(), nativeclient.SessionNews{List: at(7, pushes)}, func(error) {})
	}
	signsIn := func(l *library) {
		l.host.Save(l.t.Context(), nativeclient.SessionNews{List: at(9, pushes)}, func(error) {})
	}
	shorter := func(l *library) {
		l.host.Save(l.t.Context(), nativeclient.SessionNews{List: at(6)}, func(error) {})
		synctest.Wait()
	}
	one := func(l *library) {
		l.gives("one", under(7, "notifications.github.acme.app.push", "one"))
	}
	inAnotherLog := func(l *library) {
		l.host.Tell(nativeclient.Word{Kind: nativeclient.WordLastHandled, LogID: "another log", LogSeq: 8})
	}
	ofAnotherLog := func(l *library) {
		other := under(9, "notifications.github.acme.app.push", "other")
		other.Mail.Message.Mail.LogID = "another log"
		l.gives("other", other)
	}
	elsewhere := func(l *library) {
		l.host.Save(l.t.Context(), nativeclient.SessionNews{List: at(9, pushes), SignedInElsewhere: true}, func(error) {})
	}
	putOff := func(l *library) {
		go func() {
			for range 10 {
				time.Sleep(3 * time.Second)
				l.host.Save(l.t.Context(), nativeclient.SessionNews{List: at(7, pushes)}, func(error) {})
			}
		}()
		time.Sleep(15 * time.Second)
		synctest.Wait()
		if got := len(l.bodies()); got != 1 {
			l.t.Errorf("15 seconds after the gap is due the program has %d of it, want one, whatever Envoy says meanwhile", got)
		}
	}
	late := func(l *library) {
		time.Sleep(3 * time.Second)
		handled(6)(l)
		time.Sleep(4 * time.Second)
		if synctest.Wait(); len(l.bodies()) != 0 {
			l.t.Errorf("4 seconds after the gap is due the program has %q, want none before 5", l.bodies())
		}
	}
	whole := func(l *library) {
		l.host.WholeList(l.t.Context(), func([]nativeclient.TopicChange, bool, error) {})
		synctest.Wait()
	}
	slow := func(l *library) {
		synctest.Wait()
		say := l.host.say
		l.host.say = func(line string) {
			time.Sleep(2 * askedEvery)
			say(line)
		}
	}
	envoys := func(l *library) {
		l.gives("gap", nativeclient.Item{Mail: &nativeclient.SessionItem{Gap: &nativeclient.SessionGap{Gap: native.SessionMailPageGap{GapID: "envoys"}}}})
	}
	twoAtOnce := func(l *library) {
		go envoys(l)
		time.Sleep(askedEvery)
		go list(l)
		synctest.Wait()
	}
	for name, row := range map[string]struct {
		start []func(*library)
		want  string
	}{
		"the last message is older than the list":          {[]func(*library){slow, list, handled(6), one}, "gap one two"},
		"the same, and the list comes later":               {[]func(*library){slow, handled(6), one, list}, "gap one two"},
		"the same, and the word comes later than the list": {[]func(*library){list, late, one}, "gap one two"},
		"a message of the list has been handled":           {[]func(*library){list, handled(8), one}, "one two"},
		"the same, and the list comes later than the word": {[]func(*library){handled(8), one, list}, "one two"},
		"no message has ever been handled":                 {[]func(*library){list, handled(0), one}, "gap one two"},
		"the command's own sign-in writes the list anew":   {[]func(*library){list, signsIn, handled(8), one}, "one two"},
		"Envoy brings a gap itself":                        {[]func(*library){handled(6), one, list, envoys}, "one gap two"},
		"the same, and it is slow to come through":         {[]func(*library){handled(6), one, list, slow, envoys}, "one gap two"},
		"a topic that comes onto the list brings one":      {[]func(*library){slow, handled(6), shorter, one, list}, "gap one two"},
		"the last message is in another log":               {[]func(*library){slow, list, inAnotherLog, one}, "gap one two"},
		"a message of another log waits for no list":       {[]func(*library){list, handled(8), ofAnotherLog}, "other two"},
		"another copy has signed in, on the same topics":   {[]func(*library){list, handled(8), elsewhere, one}, "gap one two"},
		"two gaps are on their way at once":                {[]func(*library){handled(6), shorter, slow, twoAtOnce, one}, "gap one two gap"},
		"Envoy repeats that it puts a topic off":           {[]func(*library){handled(6), list, putOff, one}, "gap one two"},
		"Envoy asks for the whole list, and owes its gap":  {[]func(*library){slow, handled(6), whole, list, one}, "one two"},
	} {
		t.Run(name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				l := newLibrary(t, pushes)
				for _, step := range row.start {
					step(l)
				}
				l.gives("two", under(7, "notifications.github.acme.app.push", "two"))
				time.Sleep(time.Minute)
				synctest.Wait()
				var got []string
				for _, body := range l.bodies() {
					var one messageBody
					if err := json.Unmarshal([]byte(body), &one); err != nil {
						t.Fatal(err)
					}
					if one.Kind == "gap" {
						one.EventID = "gap"
					}
					got = append(got, one.EventID)
				}
				if strings.Join(got, " ") != row.want {
					t.Errorf("the program gets %q, want %q", got, row.want)
				}
			})
		})
	}
}

func TestHost_AGapPassesAMessageThatWaitsForTheList(t *testing.T) {
	for name, tried := range map[string]int{"before its first try": 0, "after a try that the program refused": 1} {
		t.Run(name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				l := newLibrary(t, pushes)
				l.hasItsList()
				l.answer = func(w http.ResponseWriter, _ *http.Request, n int) {
					if n <= tried {
						w.WriteHeader(http.StatusServiceUnavailable)
					}
				}
				waits := func() {
					l.gives("one", mailOn("notifications.github.acme.app.push", "e-1"))
					synctest.Wait()
				}
				if tried > 0 {
					waits()
				}
				l.host.Save(t.Context(), nativeclient.SessionNews{List: listOf(pushes, dropped)}, func(error) {})
				if tried == 0 {
					waits()
				}
				stored := false
				l.host.Save(t.Context(), nativeclient.SessionNews{Missing: []nativeclient.MissingMail{{}, {Since: time.UnixMilli(1)}}}, func(err error) { stored = err == nil })
				time.Sleep(20 * time.Second)
				synctest.Wait()
				got := l.bodies()
				if len(got) != tried+2 || !stored || strings.Contains(strings.Join(got[tried:], ""), `"event_id":"e-1"`) {
					t.Fatalf("while the list holds a topic of another copy the program gets %q after %d tries, and the news are stored: %v", got, tried, stored)
				}
				if !strings.Contains(got[tried+1], `"since":1`) {
					t.Errorf("the program gets the gaps as %q, want them in their order", got[tried:])
				}
				_, ids := saysOf(l.changes)
				l.host.Save(t.Context(), nativeclient.SessionNews{List: listOf(pushes), Answered: ids}, func(error) {})
				time.Sleep(time.Minute)
				synctest.Wait()
				l.wantsAnswers("one", "handled")
			})
		})
	}
}

func TestHost_SaysWhatCountsOnceAndEndsWhereNothingIsLeft(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		l := newLibrary(t, pushes, agents)
		stored := 0
		saves := func(n nativeclient.SessionNews) {
			l.host.Save(t.Context(), n, func(err error) {
				if stored++; err != nil {
					t.Errorf("a Save is refused: %v", err)
				}
			})
		}
		saves(nativeclient.SessionNews{List: listOf(pushes, dropped)})
		synctest.Wait()
		if l.said("following as") != 0 {
			t.Error("the command reports before Envoy has answered its changes")
		}
		ids := wantsChanges(t, "at the start", l.changes, "follow "+agents, "end "+dropped)
		saves(nativeclient.SessionNews{List: listOf(pushes), Answered: ids, Refused: []nativeclient.TopicRefusal{{Topic: agents, Reason: native.SessionTopicReasonPrivateLane}}})
		saves(nativeclient.SessionNews{List: listOf(pushes)})
		if l.said("following as program_a_b_c") != 1 || l.failed != nil {
			t.Errorf("the command reports %d times, and ends with %v", l.said("following as"), l.failed)
		}
		saves(nativeclient.SessionNews{List: listOf(), TakenOff: []nativeclient.TopicNotice{{Topic: pushes, Reason: native.SessionTopicReasonPrivateProject}}})
		if l.said("following as") != 2 || !errors.Is(l.failed, errNoTopic) || stored != 4 {
			t.Errorf("the command reports %d times, ends with %v, and has stored %d Saves", l.said("following as"), l.failed, stored)
		}
	})
}

func TestHost_SaysARefusalWhileAnotherTopicWaits(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		l := newLibrary(t, pushes, agents)
		saves := func(n nativeclient.SessionNews) { l.host.Save(t.Context(), n, func(error) {}) }
		saves(nativeclient.SessionNews{List: listOf()})
		synctest.Wait()
		ids := wantsChanges(t, "at the start", l.changes, "follow "+pushes, "follow "+agents)
		saves(nativeclient.SessionNews{Answered: ids[1:], Refused: []nativeclient.TopicRefusal{{Topic: agents, Reason: native.SessionTopicReasonPrivateLane}}})
		if l.said("not followed: "+agents+": this is mail to single agents") != 1 || l.said("following as") != 0 {
			t.Errorf("while Envoy has not answered for %s, the command says %q", pushes, l.lines)
		}
		saves(nativeclient.SessionNews{List: listOf(pushes), Answered: ids[:1]})
		if l.said("not followed: ") != 1 || l.said("following as") != 1 {
			t.Errorf("once Envoy has answered everything, the command says %q", l.lines)
		}
	})
}

func TestHost_TheSameMissingMailHasTheSameIdAfterARestart(t *testing.T) {
	t.Parallel()
	at := time.Date(2027, 1, 2, 3, 4, 5, 0, time.UTC)
	idOf := func(m nativeclient.MissingMail) string { return gapOf(m).Gap.GapID }
	first := idOf(nativeclient.MissingMail{Project: "ACME", Since: at, Until: at.Add(time.Hour)})
	if again := idOf(nativeclient.MissingMail{Project: "ACME", Since: at, Until: at.Add(time.Hour)}); again != first {
		t.Errorf("the gap is %s, and %s after a restart", first, again)
	}
	for what, other := range map[string]nativeclient.MissingMail{
		"another project": {Project: "OPS", Since: at, Until: at.Add(time.Hour)},
		"another start":   {Project: "ACME", Since: at.Add(time.Second), Until: at.Add(time.Hour)},
		"another end":     {Project: "ACME", Since: at, Until: at.Add(2 * time.Hour)},
	} {
		if idOf(other) == first {
			t.Errorf("the gap of %s has the id %s too", what, first)
		}
	}
	if lost := (nativeclient.MissingMail{}); idOf(lost) == idOf(lost) {
		t.Error("two losses of the record of projects have one id, so a program that keeps what it has handled misses the second")
	}
}

func TestHost_AProjectThatBecomesPrivateTakesItsMessagesBack(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		l := newLibrary(t, pushes)
		l.hasItsList()
		release := make(chan struct{})
		l.answer = func(http.ResponseWriter, *http.Request, int) { <-release }
		for name, project := range map[string]string{"first": "OPS"} {
			l.gives(name, messageOf(project, name))
		}
		l.gives("secret", messageOf("ACME", "secret"))
		l.gives("behind", messageOf("OPS", "behind"))
		synctest.Wait()
		l.host.Tell(nativeclient.Word{Kind: nativeclient.WordProjectGone, Project: "ACME"})
		l.host.Tell(nativeclient.Word{Kind: nativeclient.WordRightsWanted})
		l.wantsAnswers("secret", "not now")
		l.wantsAnswers("behind", "not now")
		close(release)
		synctest.Wait()
		l.wantsAnswers("first", "handled")
		l.putOffs = 0
		l.gives("from before", messageOf("OPS", "from before"))
		l.putOffs = 0
		l.gives("given again", again(messageOf("OPS", "given again")))
		synctest.Wait()
		l.wantsAnswers("from before", "not now")
		l.wantsAnswers("given again", "handled")
		if got := strings.Join(l.bodies(), ""); strings.Contains(got, "secret") || l.renewed != 1 {
			t.Errorf("the program got %s, and the rights were given again %d times", got, l.renewed)
		}
		if l.said("ACME") != 0 {
			t.Error("the command names a private project")
		}
	})
}
