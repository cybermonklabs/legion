package follow

import (
	"context"
	"encoding/json"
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
		Mail: native.SessionMailCopy{OriginProject: project}, Envelope: listenerwire.Envelope{Topic: pushes, EventID: id},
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
