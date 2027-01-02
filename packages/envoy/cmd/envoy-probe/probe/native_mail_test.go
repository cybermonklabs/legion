package probe

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/cipherclient"
	"github.com/sjawhar/envoy/internal/logtest"
	"github.com/sjawhar/envoy/listenerwire/native"
	"github.com/sjawhar/envoy/nativeclient"
	"github.com/sjawhar/envoy/roundtrip"
)

const nativeTopic = "notifications.team.envoy-probe." + nativeID

func legacyPath() map[string]any {
	return map[string]any{"envoy_path": "legacy", "authority": json.RawMessage(nativeAuthority)}
}

func (r *nativeRig) brings(text string) {
	r.t.Helper()
	data, _ := stateFrame(r.t, text, uint64(r.sends), nil)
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
	return r.listener.last(r.t, nativeSessionPath)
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
	number, mailPath string
	took             time.Duration
	overdue          bool
}

func (r *nativeRig) receipts(want ...receipt) {
	r.t.Helper()
	var got []receipt
	for _, l := range r.lines("receipt") {
		if l.Path == PathNativeSession {
			got = append(got, receipt{l.ID[strings.LastIndex(l.ID, "-")+1:], l.MailPath, l.At.Sub(*l.SentAt), l.Overdue})
		}
	}
	if !slices.Equal(got, want) {
		r.t.Errorf("the third session has the receipts %+v, want %+v\n%s", got, want, r.out.String())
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

func TestAMessageToTheThirdSessionArrivesOnTheOldPathAndOnTheNew(t *testing.T) {
	t.Parallel()
	withNative(t, func(r *nativeRig) {
		r.broker.says(http.StatusOK, legacyPath())
		r.run()
		text := r.next()
		r.after(time.Second)
		r.deliver(t, text)
		first := receipt{"1", MailPathLegacy, time.Second, false}
		r.receipts(first)
		r.times(0, 0)
		if stays, left := r.stays.Load(), r.left.Load(); stays != 1 || left != 0 || r.hub.dials != 0 {
			t.Errorf("the session went to the listener %d times and left it %d times, and dialled the native path %d times, want it on the listener alone", stays, left, r.hub.dials)
		}

		r.goesTo(offeredNative())
		if left := r.left.Load(); left != 1 || r.hub.dials != 1 {
			t.Errorf("on the native path the session has left the listener %d times and dialled the hub %d times, want once each", left, r.hub.dials)
		}
		text = r.next()
		r.after(time.Second)
		r.brings(text)
		r.receipts(first, receipt{"2", MailPathNative, time.Second, false})
		r.times(1, 1)
		r.expect(t, map[string]float64{
			on(LastSendMetric, PathNativeSession):                     seconds(stateStart.Add(2 * DefaultInterval)),
			SendsMetric + `{path="native_session",result="accepted"}`: 2,
			on(OldestUnreceivedMetric, PathNativeSession):             0,
			on(DuplicatesMetric, PathNativeSession):                   0,
			on(SendToReceiptMetric+"_count", PathDirect):              0,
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
		r.receipts(receipt{"1", MailPathNative, 2 * time.Second, false}, receipt{"2", MailPathNative, 2*time.Second + time.Millisecond, false})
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
		third := receipt{"3", MailPathNative, 0, false}
		r.receipts(third)
		if l := r.lines("duplicate"); len(l) != 1 || l[0].MailPath != MailPathNative {
			t.Errorf("the probe wrote the duplicates %+v, want one of the native path", l)
		}

		r.probe.PauseSends(true)
		r.after(stateStart.Add(DefaultInterval + DefaultReceiptBound + 2*time.Second).Sub(r.clock.Now()))
		r.expect(t, map[string]float64{on(OverdueTotalMetric, PathNativeSession): 1, on(OverdueMetric, PathNativeSession): 1})
		r.brings(late)
		r.receipts(third, receipt{"1", MailPathNative, DefaultReceiptBound + 2*time.Second, true})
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
		if foreign := r.lines("foreign"); len(foreign) != 1 || foreign[0].MailPath != MailPathNative {
			t.Errorf("the probe wrote the foreign messages %+v, want one of the native path", foreign)
		}
		if handled := r.hub.mail.Handled(); handled != 1 {
			t.Errorf("the session has confirmed its mail up to %d, want the foreign message confirmed", handled)
		}
		r.expect(t, map[string]float64{on(OverdueTotalMetric, PathNativeSession): 3})
	})
}

// The path of the third session changes while a message is under way. Whichever side brings it, and also
// where both do, the message has one receipt.
func TestAMessageUnderWayWhileThePathChangesIsReceivedOnce(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name          string
		from, to      map[string]any
		before, after bool
		wants         string
		took          time.Duration
		duplicates    float64
		timesOfNative float64
	}{
		{"to the native path, which brings it", legacyPath(), offeredNative(), false, true, MailPathNative, time.Second, 0, 1},
		{"to the native path, and both bring it", legacyPath(), offeredNative(), true, true, MailPathLegacy, 0, 1, 0},
		{"to the listener, which brings it", offeredNative(), legacyPath(), false, true, MailPathLegacy, time.Second, 0, 0},
		{"to the listener, and both bring it", offeredNative(), legacyPath(), true, true, MailPathNative, 0, 1, 1},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			withNative(t, func(r *nativeRig) {
				r.broker.says(http.StatusOK, row.from)
				r.run()
				text := r.next()
				bring := func(path map[string]any) {
					if path["envoy_path"] == "native" {
						r.brings(text)
					} else {
						r.deliver(t, text)
					}
				}
				if row.before {
					bring(row.from)
				}
				r.goesTo(row.to)
				if row.after {
					bring(row.to)
				}
				r.receipts(receipt{"1", row.wants, row.took, false})
				r.times(row.timesOfNative, row.timesOfNative)
				r.expect(t, map[string]float64{
					on(DuplicatesMetric, PathNativeSession):       row.duplicates,
					on(OldestUnreceivedMetric, PathNativeSession): 0,
				})
			})
		})
	}
}

// Mail that came while the session was on neither path waits in the mailbox, and a page brings it.
func TestMailThatCameBeforeTheSessionIsReadFromItsMailbox(t *testing.T) {
	t.Parallel()
	withNative(t, func(r *nativeRig) {
		r.broker.says(http.StatusOK, legacyPath())
		r.run()
		text := r.next()
		r.brings(text)
		r.receipts()
		r.goesTo(offeredNative())
		r.receipts(receipt{"1", MailPathNative, 0, false})
	})
}

func (r *nativeRig) topics(want ...line) {
	r.t.Helper()
	got := r.lines("topics")
	same := func(a, b line) bool {
		return a.MailPath == b.MailPath && a.Result == b.Result && a.Code == b.Code && slices.Equal(a.Topics, b.Topics) && a.Session == nativeID && a.Topic == nativeTopic
	}
	if !slices.EqualFunc(got, want, same) {
		r.t.Errorf("the probe says of the third session's topics\n%+v, want\n%+v", got, want)
	}
}

func (r *nativeRig) registers() {
	r.t.Helper()
	if !r.probe.registerSession(r.t.Context(), r.probe.third) {
		r.t.Fatal("the registration did not land")
	}
}

func (r *nativeRig) gaps(since ...time.Time) {
	r.t.Helper()
	var got []time.Time
	for _, l := range r.lines("gap") {
		if l.Code != native.SessionMailGapKindLost || l.Session != nativeID || l.MailPath != MailPathNative || l.Since == nil {
			r.t.Fatalf("the probe wrote the gap %+v, want one of lost mail of the third session", l)
		}
		got = append(got, *l.Since)
	}
	if !slices.EqualFunc(got, since, time.Time.Equal) {
		r.t.Errorf("the probe wrote gaps since %s, want %s", got, since)
	}
}

func TestTheThirdSessionFollowsItsOwnTopicOnEachPath(t *testing.T) {
	t.Parallel()
	missing := func(path string, topics ...string) line {
		return line{MailPath: path, Result: TopicMissing, Topics: topics}
	}
	followed := func(path string, topics ...string) line {
		return line{MailPath: path, Result: TopicFollowed, Topics: topics}
	}
	const other = "notifications.team.another"
	t.Run("a session with no list", func(t *testing.T) {
		t.Parallel()
		withNative(t, func(r *nativeRig) {
			r.run()
			r.after(time.Second)
			r.topics(missing(MailPathNative), followed(MailPathNative, nativeTopic))
		})
	})
	t.Run("a list that lacks it", func(t *testing.T) {
		t.Parallel()
		withNative(t, func(r *nativeRig) {
			r.hub.mail.Follows(other)
			r.run()
			r.after(time.Second)
			r.topics(missing(MailPathNative, other), followed(MailPathNative, other, nativeTopic))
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
			r.topics(followed(MailPathNative, other, nativeTopic))
		})
	})
	t.Run("a move that loses it", func(t *testing.T) {
		t.Parallel()
		withNative(t, func(r *nativeRig) {
			r.broker.says(http.StatusOK, legacyPath())
			r.run()
			r.registers()
			r.hub.mail.Moves(other)
			r.goesTo(offeredNative())
			r.topics(missing(MailPathLegacy), followed(MailPathLegacy, nativeTopic), missing(MailPathNative, other), followed(MailPathNative, other, nativeTopic))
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
			r.topics(followed(MailPathNative, nativeTopic), followed(MailPathNative, nativeTopic))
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
			r.topics(followed(MailPathNative, nativeTopic))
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
			r.topics(missing(MailPathNative), followed(MailPathNative, nativeTopic), missing(MailPathNative, other), followed(MailPathNative, other, nativeTopic))
		})
	})
	t.Run("a topic that the read service refuses", func(t *testing.T) {
		t.Parallel()
		withNative(t, func(r *nativeRig) {
			r.hub.mail.Refuses(nativeTopic, native.SessionTopicReasonNoRight)
			r.run()
			r.after(time.Minute)
			refused := line{MailPath: MailPathNative, Result: TopicRefused, Code: native.SessionTopicReasonNoRight}
			r.topics(missing(MailPathNative), refused)
		})
	})
	t.Run("a stay on the other path where nothing is said", func(t *testing.T) {
		t.Parallel()
		withNative(t, func(r *nativeRig) {
			r.broker.says(http.StatusOK, legacyPath())
			r.run()
			r.registers()
			r.hub.set(func(h *stubHub) { h.refuse = errCut })
			r.goesTo(offeredNative())
			r.goesTo(legacyPath())
			r.registers()
			r.topics(missing(MailPathLegacy), followed(MailPathLegacy, nativeTopic), followed(MailPathLegacy, nativeTopic))
		})
	})
	t.Run("at the listener", func(t *testing.T) {
		t.Parallel()
		withNative(t, func(r *nativeRig) {
			r.registers()
			r.registers()
			r.topics(missing(MailPathLegacy), followed(MailPathLegacy, nativeTopic))
			var asked [][]string
			for _, registration := range r.listener.registrations {
				asked = append(asked, registration.Topics)
			}
			if want := [][]string{{}, {nativeTopic}, {nativeTopic}}; !slices.EqualFunc(asked, want, slices.Equal) {
				t.Errorf("the session registered with the topics %q, want %q", asked, want)
			}
		})
	})
}

func TestTheListenersWordThatASessionIsElsewhereBringsANewToken(t *testing.T) {
	t.Parallel()
	withNative(t, func(r *nativeRig) {
		r.broker.says(http.StatusOK, legacyPath())
		r.run()
		r.listener.elsewhere = true
		r.broker.says(http.StatusOK, offeredNative())
		if r.probe.registerSession(r.t.Context(), r.probe.third) {
			t.Fatal("a refused registration landed")
		}
		r.after(time.Second)
		if r.hub.dials != 1 || r.left.Load() != 1 {
			t.Errorf("the session dialled the native path %d times and left the listener %d times, want once each", r.hub.dials, r.left.Load())
		}
	})
}

// A wake of the client reaches one loop that waits for a new token, and here that is the keeper of the
// listener's connection.
func TestTheListenersWordReachesTheSessionBesideTheKeeperOfItsConnection(t *testing.T) {
	t.Parallel()
	withNative(t, func(r *nativeRig) {
		r.broker.says(http.StatusOK, legacyPath())
		r.probe.native.listens = func(ctx context.Context) {
			r.stays.Add(1)
			_ = r.client.Run(ctx, func(context.Context, *cipherclient.Token) error { return nil })
			r.left.Add(1)
		}
		r.run()
		r.renew(http.StatusOK, legacyPath())
		r.listener.elsewhere = true
		r.broker.says(http.StatusOK, offeredNative())
		if r.probe.registerSession(r.t.Context(), r.probe.third) {
			t.Fatal("a refused registration landed")
		}
		r.after(time.Second)
		if r.hub.dials != 1 || r.left.Load() != 1 {
			t.Errorf("the session dialled the native path %d times and left the listener %d times, want once each", r.hub.dials, r.left.Load())
		}
	})
}

// A listener that leaves the registration of the third session without an answer holds up neither the
// registrations of the other two nor the claim of the role.
func TestARegistrationOfTheThirdSessionThatWaitsHoldsUpNoOther(t *testing.T) {
	t.Parallel()
	withNative(t, func(r *nativeRig) {
		r.probe.third.http = &http.Client{Transport: roundtrip.Handler(http.HandlerFunc(func(_ http.ResponseWriter, request *http.Request) {
			<-request.Context().Done()
		}))}
		r.probe.third.retry = 1
		ended := make(chan struct{})
		go func() {
			defer close(ended)
			r.probe.retryPass(r.t.Context(), r.probe.third, 1)
		}()
		synctest.Wait()
		if !r.probe.passes.TryLock() {
			t.Fatal("the third session's registration holds the lock of the other two")
		}
		r.probe.passes.Unlock()
		began := time.Now()
		r.probe.registerAll(r.t.Context())
		if took := time.Since(began); took != 0 || !r.probe.claimed {
			t.Errorf("the other two sessions registered after %s, and the role is claimed: %t; want it at once", took, r.probe.claimed)
		}
		<-ended
	})
}

func newProbeOfTheThirdSessionAlone(t *testing.T, listener *stubListener) *Probe {
	t.Helper()
	broker := httptest.NewServer(&stubBroker{status: http.StatusOK, answer: legacyPath()})
	t.Cleanup(broker.Close)
	token := filepath.Join(t.TempDir(), "token")
	if err := os.WriteFile(token, []byte("an identity the stub reads not\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	environment := map[string]string{
		ListenerURLSetting: listener.server.URL, NATSURLsSetting: "nats://127.0.0.1:4222", MetricsAddrSetting: "127.0.0.1:0", NativeSessionSetting: nativeID,
		cipherclient.IdentityVar: cipherclient.IdentityKubernetes, cipherclient.MachineTokenFileVar: token, cipherclient.BrokerURLVar: broker.URL,
	}
	getenv := func(name string) string { return environment[name] }
	settings, err := LoadSettings(getenv)
	if err != nil {
		t.Fatal(err)
	}
	p, err := New(settings, Deps{Clock: clocktest.New(stateStart), Getenv: getenv, Stdout: &logtest.Buffer{}, Log: slog.New(slog.DiscardHandler)})
	if err != nil {
		t.Fatal(err)
	}
	return p
}

// A registration that does not land is made again 20 to 40 s later in a probe without the first two sessions
// too, and the probe goes on whatever that retry brings.
func TestARefusedRegistrationOfTheThirdSessionAloneIsMadeAgain(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name     string
		refusals int
		landed   bool
		retries  int
	}{
		{"and the listener refuses the retry", 2, false, 2},
		{"and the listener takes the retry", 1, true, 1},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			listener := newStubListener(t)
			p := newProbeOfTheThirdSessionAlone(t, listener)
			var retries []func()
			p.afterRetry = func(_ time.Duration, fire func()) { retries = append(retries, fire) }
			listener.refuseRegistrations(row.refusals)
			if p.registerSession(t.Context(), p.third) || len(retries) != 1 {
				t.Fatalf("a refused registration landed or armed %d retries, want one", len(retries))
			}
			retries[0]()
			if p.third.landed != row.landed || len(retries) != row.retries {
				t.Errorf("after the retry the session has landed: %t, with %d retries armed in all; want %t and %d", p.third.landed, len(retries), row.landed, row.retries)
			}
		})
	}
}

func TestAProbeOfTheThirdSessionAloneHasNoFirstRoleToMove(t *testing.T) {
	t.Parallel()
	listener := newStubListener(t)
	p := newProbeOfTheThirdSessionAlone(t, listener)
	for name, move := range map[string]func() error{"ReleaseRole": p.ReleaseRole, "ClaimRole": p.ClaimRole} {
		if err := move(); err == nil || !strings.Contains(err.Error(), SessionSetting) {
			t.Errorf("%s says %v, want an error that names %s", name, err, SessionSetting)
		}
	}
	if asked := len(listener.released) + len(listener.claims); asked != 0 {
		t.Errorf("the probe asked the listener %d times to move a role, want never", asked)
	}
}

func TestADialOfTheListenersHubEndsWithItsContext(t *testing.T) {
	t.Parallel()
	r := newStateRig(t)
	r.probe.settings.NATSURLs = []string{"nats://127.0.0.1:1"}
	r.probe.lookup = func(string) (string, bool) { return "", false }
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if conn, err := r.probe.dialListenersHub(ctx, r.probe.holder); !errors.Is(err, context.Canceled) {
		t.Fatalf("the dial ended with %v and the connection %v, want the end of its context", err, conn)
	}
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
		if l := r.lines("unreadable"); len(l) != 1 || l[0].Session != nativeID || l[0].MailPath != MailPathNative || l[0].ID == "" {
			t.Errorf("the probe wrote %+v, want one unreadable message of the native path", l)
		}
		r.after(nativeBeat)
		if handled := r.hub.mail.Handled(); handled != 1 {
			t.Errorf("the session has confirmed its mail up to %d, want the unreadable message confirmed", handled)
		}
	})
}

func TestTheProbesEndKeepsTheThirdSessionsTopics(t *testing.T) {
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
