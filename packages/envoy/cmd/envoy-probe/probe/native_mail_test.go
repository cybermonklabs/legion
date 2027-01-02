package probe

import (
	"encoding/json"
	"net/http"
	"slices"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/sjawhar/envoy/listenerwire/native"
	"github.com/sjawhar/envoy/nativeclient"
)

const nativeTopic = "notifications.team.envoy-probe." + nativeID

func legacyPath() map[string]any {
	return map[string]any{"envoy_path": "legacy", "authority": json.RawMessage(nativeAuthority)}
}

func (r *nativeRig) brings(text string) {
	r.t.Helper()
	data := stateFrame(r.t, text, r.sends)
	r.hub.mu.Lock()
	open, under := r.hub.open, r.hub.under
	r.hub.mu.Unlock()
	header, live := r.hub.mail.Stores(string(data), under)
	if open != nil {
		select {
		case <-open.over:
		default:
			open.events.Live(header, live)
		}
	}
	synctest.Wait()
}

func (r *nativeRig) next() (text string) {
	r.t.Helper()
	at := stateStart.Add(time.Duration(r.sends+1) * DefaultInterval)
	r.after(at.Sub(r.clock.Now()))
	return r.listener.last(r.t)
}

func (r *nativeRig) lines(event string) (all []line) {
	r.t.Helper()
	for text := range strings.Lines(r.out.Lines(`"event":"` + event + `"`)) {
		var l line
		if err := json.Unmarshal([]byte(text), &l); err != nil {
			r.t.Fatalf("the probe wrote %q: %v", text, err)
		}
		all = append(all, l)
	}
	return all
}

type receipt struct {
	number  string
	took    time.Duration
	overdue bool
}

func (r *nativeRig) receipts(want ...receipt) {
	r.t.Helper()
	var got []receipt
	for _, l := range r.lines("receipt") {
		got = append(got, receipt{l.ID[strings.LastIndex(l.ID, "-")+1:], l.At.Sub(*l.SentAt), l.Overdue})
	}
	if !slices.Equal(got, want) {
		r.t.Errorf("the session has the receipts %+v, want %+v\n%s", got, want, r.out.String())
	}
}

func (r *nativeRig) times(below2, all float64) {
	r.t.Helper()
	r.expect(r.t, map[string]float64{
		SendToReceiptMetric + `_bucket{path="native_session",le="2"}`: below2,
		on(SendToReceiptMetric+"_count", PathNativeSession):           all,
	})
}

func (r *nativeRig) goesTo(answer map[string]any) {
	r.t.Helper()
	r.renew(http.StatusOK, answer)
	r.after(time.Second)
}

func TestAMessageToTheSessionArrivesAndIsConfirmed(t *testing.T) {
	t.Parallel()
	withNative(t, func(r *nativeRig) {
		r.run()
		text := r.next()
		r.after(time.Second)
		r.brings(text)
		r.receipts(receipt{"1", time.Second, false})
		r.times(1, 1)
		r.expect(t, map[string]float64{
			on(LastSendMetric, PathNativeSession):                     seconds(stateStart.Add(DefaultInterval)),
			SendsMetric + `{path="native_session",result="accepted"}`: 1,
			on(OldestUnreceivedMetric, PathNativeSession):             0,
			on(DuplicatesMetric, PathNativeSession):                   0,
			on(OverdueTotalMetric, PathNativeSession):                 0,
		})
		r.after(nativeBeat)
		if handled := r.hub.mail.Handled(); handled != 1 {
			t.Errorf("the session has confirmed its mail up to %d, want 1", handled)
		}
	})
}

func TestTheTimesOfTheNativePathHaveABorderAtTwoSeconds(t *testing.T) {
	t.Parallel()
	withNative(t, func(r *nativeRig) {
		r.run()
		text := r.next()
		r.after(2 * time.Second)
		r.brings(text)
		r.times(1, 1)
		text = r.next()
		r.after(2*time.Second + time.Millisecond)
		r.brings(text)
		r.times(1, 2)
		r.receipts(receipt{"1", 2 * time.Second, false}, receipt{"2", 2*time.Second + time.Millisecond, false})
	})
}

func TestALateAMissingAndADoubleMessageOfTheNativePath(t *testing.T) {
	t.Parallel()
	withNative(t, func(r *nativeRig) {
		r.run()
		late := r.next()
		missing := r.next()
		double := r.next()
		r.brings(double)
		r.brings(double)
		r.expect(t, map[string]float64{on(DuplicatesMetric, PathNativeSession): 1, on(OverdueTotalMetric, PathNativeSession): 0})
		third := receipt{"3", 0, false}
		r.receipts(third)
		if l := r.lines("duplicate"); len(l) != 1 {
			t.Errorf("the probe wrote the duplicates %+v, want one", l)
		}

		r.probe.PauseSends(true)
		r.after(stateStart.Add(DefaultInterval + DefaultReceiptBound + 2*time.Second).Sub(r.clock.Now()))
		r.expect(t, map[string]float64{on(OverdueTotalMetric, PathNativeSession): 1, on(OverdueMetric, PathNativeSession): 1})
		r.brings(late)
		r.receipts(third, receipt{"1", DefaultReceiptBound + 2*time.Second, true})
		r.after(time.Minute)
		r.expect(t, map[string]float64{
			on(OverdueTotalMetric, PathNativeSession):     2,
			on(OverdueMetric, PathNativeSession):          1,
			on(OldestUnreceivedMetric, PathNativeSession): seconds(stateStart.Add(2 * DefaultInterval)),
		})
		if missing == late {
			t.Fatal("the second message has the text of the first")
		}
	})
}

func TestNeitherAGapNorAHeartbeatNorAForeignMessageIsAReceipt(t *testing.T) {
	t.Parallel()
	withNative(t, func(r *nativeRig) {
		r.run()
		r.next()
		since := stateStart.Add(-time.Hour)
		r.hub.mail.Loses("7c7c7c7c7c7c7c7c7c7c7c7c7c7c7c7c", since)
		r.brings("a word from a person")
		r.after(nativeBeat)
		r.receipts()
		r.times(0, 0)
		r.gaps(since)
		if foreign := r.lines("foreign"); len(foreign) != 1 {
			t.Errorf("the probe wrote the foreign messages %+v, want one", foreign)
		}
		if handled := r.hub.mail.Handled(); handled != 1 {
			t.Errorf("the session has confirmed its mail up to %d, want the foreign message confirmed", handled)
		}
		r.expect(t, map[string]float64{on(OverdueTotalMetric, PathNativeSession): 3})
	})
}

// Mail that comes while the broker does not name the native path waits in the mailbox: nothing else
// brings it, and a page does once the path is named.
func TestMailOfATimeWithoutTheNativePathIsReadFromTheMailbox(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name   string
		before []map[string]any
		took   time.Duration
	}{
		{"before the session's first stay", []map[string]any{legacyPath()}, 0},
		{"between two stays", []map[string]any{offeredNative(), legacyPath()}, time.Second},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			withNative(t, func(r *nativeRig) {
				r.broker.says(http.StatusOK, row.before[0])
				r.run()
				text := r.next()
				for _, answer := range row.before[1:] {
					r.goesTo(answer)
				}
				r.brings(text)
				r.receipts()
				r.goesTo(offeredNative())
				r.receipts(receipt{"1", row.took, false})
				r.times(1, 1)
				r.expect(t, map[string]float64{on(DuplicatesMetric, PathNativeSession): 0, on(OldestUnreceivedMetric, PathNativeSession): 0})
			})
		})
	}
}

func (r *nativeRig) topics(want ...line) {
	r.t.Helper()
	got := r.lines("topics")
	same := func(a, b line) bool {
		return a.Result == b.Result && a.Code == b.Code && slices.Equal(a.Topics, b.Topics) && a.Session == nativeID && a.Topic == nativeTopic
	}
	if !slices.EqualFunc(got, want, same) {
		r.t.Errorf("the probe says of the session's topics\n%+v, want\n%+v", got, want)
	}
}

func (r *nativeRig) gaps(since ...time.Time) {
	r.t.Helper()
	var got []time.Time
	for _, l := range r.lines("gap") {
		if l.Code != native.SessionMailGapKindLost || l.Session != nativeID || l.Since == nil {
			r.t.Fatalf("the probe wrote the gap %+v, want one of lost mail of the session", l)
		}
		got = append(got, *l.Since)
	}
	if !slices.EqualFunc(got, since, time.Time.Equal) {
		r.t.Errorf("the probe wrote gaps since %s, want %s", got, since)
	}
}

func TestTheSessionFollowsItsOwnTopic(t *testing.T) {
	t.Parallel()
	missing := func(topics ...string) line { return line{Result: TopicMissing, Topics: topics} }
	followed := func(topics ...string) line { return line{Result: TopicFollowed, Topics: topics} }
	const other = "notifications.team.another"
	t.Run("a session with no list", func(t *testing.T) {
		t.Parallel()
		withNative(t, func(r *nativeRig) {
			r.run()
			r.after(time.Second)
			r.topics(missing(), followed(nativeTopic))
		})
	})
	t.Run("a list that lacks it", func(t *testing.T) {
		t.Parallel()
		withNative(t, func(r *nativeRig) {
			r.hub.mail.Follows(other)
			r.run()
			r.after(time.Second)
			r.topics(missing(other), followed(other, nativeTopic))
			if got := r.hub.mail.Topics(); !slices.Equal(got, []string{other, nativeTopic}) {
				t.Errorf("the read service has the topics %q", got)
			}
		})
	})
	t.Run("a move that brings it along", func(t *testing.T) {
		t.Parallel()
		withNative(t, func(r *nativeRig) {
			r.hub.mail.Moves(other, nativeTopic)
			r.run()
			r.after(time.Minute)
			r.topics(followed(other, nativeTopic))
		})
	})
	t.Run("a move that loses it", func(t *testing.T) {
		t.Parallel()
		withNative(t, func(r *nativeRig) {
			r.broker.says(http.StatusOK, legacyPath())
			r.run()
			r.hub.mail.Moves(other)
			r.goesTo(offeredNative())
			r.topics(missing(other), followed(other, nativeTopic))
		})
	})
	t.Run("a second move, which brings it along", func(t *testing.T) {
		t.Parallel()
		withNative(t, func(r *nativeRig) {
			r.hub.mail.Moves(nativeTopic)
			r.run()
			r.after(time.Second)
			r.goesTo(legacyPath())
			r.hub.mail.Moves(nativeTopic)
			r.goesTo(offeredNative())
			r.topics(followed(nativeTopic), followed(nativeTopic))
		})
	})
	t.Run("a list that is lost while the session runs", func(t *testing.T) {
		t.Parallel()
		withNative(t, func(r *nativeRig) {
			r.hub.mail.Moves(nativeTopic)
			r.run()
			r.after(time.Second)
			since := stateStart.Add(-time.Hour)
			r.hub.mail.LosesList("7c7c7c7c7c7c7c7c7c7c7c7c7c7c7c7c", since)
			r.after(2 * nativeBeat)
			r.topics(followed(nativeTopic))
			r.gaps(since)
			if got := r.hub.mail.Topics(); !slices.Equal(got, []string{nativeTopic}) {
				t.Errorf("after the loss the read service has the topics %q, want them as they were", got)
			}
		})
	})
	t.Run("a move away and back that the probe does not see, and that loses it", func(t *testing.T) {
		t.Parallel()
		withNative(t, func(r *nativeRig) {
			r.run()
			r.after(time.Second)
			r.hub.mail.Moves(other)
			r.after(2 * nativeBeat)
			r.topics(missing(), followed(nativeTopic), missing(other), followed(other, nativeTopic))
		})
	})
	t.Run("a topic that the read service refuses", func(t *testing.T) {
		t.Parallel()
		withNative(t, func(r *nativeRig) {
			r.hub.mail.Refuses(nativeTopic, native.SessionTopicReasonNoRight)
			r.run()
			r.after(time.Minute)
			refused := line{Result: TopicRefused, Code: native.SessionTopicReasonNoRight}
			r.topics(missing(), refused)
		})
	})
}

func TestTheNewsOfAListTellsOfMissingMail(t *testing.T) {
	t.Parallel()
	withNative(t, func(r *nativeRig) {
		mail := &nativeMail{n: r.probe.native}
		since, until := stateStart.Add(-2*time.Hour), stateStart.Add(-time.Hour)
		saved := 0
		mail.Save(r.t.Context(), nativeclient.SessionNews{Missing: []nativeclient.MissingMail{{Project: "ACME", Since: since, Until: until}, {}}}, func(err error) {
			saved++
			if got := r.lines("gap"); err != nil || len(got) != 2 {
				t.Errorf("the news is stored (%v) after the lines %+v, want one for each time of missing mail before it", err, got)
			}
		})
		got := r.lines("gap")
		if saved != 1 || len(got) != 2 {
			t.Fatalf("the probe stored the news %d times and wrote %+v, want it once and two lines", saved, got)
		}
		if l := got[0]; l.Code != GapProject || l.Project != "ACME" || l.Since == nil || !l.Since.Equal(since) || l.Until == nil || !l.Until.Equal(until) {
			t.Errorf("the probe wrote %+v, want ACME's mail missing from %s to %s", l, since, until)
		}
		if l := got[1]; l.Code != GapProject || l.Project != "" || l.Since != nil || l.Until != nil {
			t.Errorf("the probe wrote %+v, want missing mail of projects that nobody can name and no time", l)
		}
	})
}

func TestAMessageThatCannotBeReadShowsAndIsConfirmed(t *testing.T) {
	t.Parallel()
	withNative(t, func(r *nativeRig) {
		r.run()
		r.after(time.Second)
		r.hub.mail.Stores("{", "another-context")
		r.after(nativeBeat)
		r.receipts()
		if l := r.lines("unreadable"); len(l) != 1 || l[0].Session != nativeID || l[0].ID == "" {
			t.Errorf("the probe wrote %+v, want one unreadable message of the session", l)
		}
		r.after(nativeBeat)
		if handled := r.hub.mail.Handled(); handled != 1 {
			t.Errorf("the session has confirmed its mail up to %d, want the unreadable message confirmed", handled)
		}
	})
}

func TestTheProbesEndKeepsTheSessionsTopics(t *testing.T) {
	t.Parallel()
	withNative(t, func(r *nativeRig) {
		r.hub.mail.Follows(nativeTopic)
		r.run()
		r.after(time.Second)
		r.finish()
		if got := r.hub.mail.Topics(); !slices.Equal(got, []string{nativeTopic}) {
			t.Errorf("after the probe's end the read service has the topics %q, want them as they were", got)
		}
	})
}
