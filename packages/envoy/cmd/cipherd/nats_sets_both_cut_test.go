//go:build unix

package main

import (
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	natsserver "github.com/nats-io/nats-server/v2/server"
	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/cipher/config"
	"github.com/sjawhar/envoy/internal/cipher/natslogin"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/natscred"
)

// bothSetsStand is a cutStand with a new set of three servers beside today's three.
type bothSetsStand struct {
	*cutStand
	native     []*nativeHub
	nativeDoor *hubDoor
}

func newBothSetsStand(t *testing.T) *bothSetsStand {
	t.Helper()
	s := &bothSetsStand{cutStand: newStoppedCutStand(t, deployedTimesBuild())}
	s.native = newNativeCluster(t, s.keys)
	var behind []doorServer
	for _, hub := range s.native {
		hub.start(t)
		behind = append(behind, doorServer{hub.name, hub.url()})
	}
	s.nativeDoor = startHubDoor(t, behind...)
	return s
}

func (s *bothSetsStand) knowingBoth(settings ...string) []string {
	return append(settings, "BROKER_NATIVE_NATS_URLS="+s.nativeDoor.url, "BROKER_NATIVE_NATS_SERVER_NAMES=m1,m2,m3")
}

func (s *bothSetsStand) startCuttingBoth(t *testing.T, settings ...[]string) {
	t.Helper()
	s.startCutting(t, settings...)
	for _, hub := range s.native {
		s.awaitCutsAt(t, hub.name)
	}
}

func (s *bothSetsStand) nativeSession(t *testing.T, name string) (pathSession, string) {
	t.Helper()
	p := s.session(t, name)
	token, told, problem := p.token(t, s.brokers[0])
	if told != "native" || problem != "" {
		t.Fatalf("the token of %s names the path %q and the problem %q, want native and none", name, told, problem)
	}
	return p, token
}

func (s *bothSetsStand) endPath(t *testing.T, session string) int64 {
	t.Helper()
	asked := s.nextMove()
	asked.From, asked.To = asked.To, asked.From
	return s.changePath(t, session, asked)
}

// requireOthersStay connects one more session at each of urls and has it still connected at the test's end.
func (s *bothSetsStand) requireOthersStay(t *testing.T, name string, urls ...string) (check func()) {
	t.Helper()
	p, token := s.nativeSession(t, name)
	signedIn := time.Now()
	var conns []*nats.Conn
	for _, url := range urls {
		conns = append(conns, s.in(t, p, url, token))
	}
	return func() {
		t.Helper()
		for i, conn := range conns {
			s.requireStays(t, conn, signedIn, name+" at "+urls[i])
		}
	}
}

func TestAnEndClosesTheConnectionsOnBothSets(t *testing.T) {
	t.Parallel()
	began := time.Now()
	s := newBothSetsStand(t)
	t.Logf("the six servers were ready after %s", time.Since(began).Round(time.Millisecond))
	settings := s.knowingBoth(offersNative, startsOnNative)
	s.startCuttingBoth(t, settings, settings)
	t.Logf("the auth processes cut after %s", time.Since(began).Round(time.Millisecond))
	today, native := s.hubs[1].URL(), s.native[1].url()
	othersStay := s.requireOthersStay(t, "ses_of_somebody_else", today, native)
	t.Run("the end of", func(t *testing.T) {
		t.Run("a path", func(t *testing.T) {
			t.Parallel()
			p, token := s.nativeSession(t, "ses_on_both_sets")
			conns := []*nats.Conn{s.in(t, p, today, token), s.in(t, p, native, token)}
			ended := time.Now()
			number := s.endPath(t, p.name)
			requireCutInTime(t, conns[0], ended, p.name+" on today's servers")
			requireCutInTime(t, conns[1], ended, p.name+" on the new servers")
			for _, url := range []string{today, native} {
				conn, err := p.signInAt(url, token)
				p.requireRefused(t, signedIn{conn: conn, err: err}, "at "+url+" after its path ended")
			}
			s.awaitCutOf(t, number)
			s.requireLogged(t, "session/"+p.name, "path_changed", "n2", number)
			s.requireLogged(t, "session/"+p.name, "path_changed", "m2", number)
		})
		t.Run("a pod", func(t *testing.T) {
			t.Parallel()
			pod := uuid.NewString()
			token := s.podToken(t, pod)
			signIns := map[string]func() (*nats.Conn, error){
				"today's servers": func() (*nats.Conn, error) { return serviceAt(today, token) },
				"the new servers": func() (*nats.Conn, error) {
					return nats.Connect(native, nats.UserInfo(natscred.ReaderUserPrefix+"store", token), nats.NoReconnect(), nats.Timeout(10*time.Second))
				},
			}
			conns := map[string]*nats.Conn{}
			for set, signIn := range signIns {
				conn, err := signIn()
				if err != nil {
					t.Fatalf("the pod is refused on %s: %v", set, err)
				}
				t.Cleanup(conn.Close)
				conns[set] = conn
			}
			ended := time.Now()
			_, number := s.end(t, map[string]any{"pod_uid": pod})
			for set, conn := range conns {
				requireCutInTime(t, conn, ended, "the pod on "+set)
			}
			for set, signIn := range signIns {
				if conn, err := signIn(); err == nil {
					conn.Close()
					t.Errorf("the ended pod is let in on %s", set)
				} else if !s.wasRefused(err) {
					t.Errorf("the sign-in of the ended pod on %s ended with %v, want the hub's refusal", set, err)
				}
			}
			s.awaitCutOf(t, number)
		})
	})
	othersStay()
	t.Logf("the test was over after %s", time.Since(began).Round(time.Millisecond))
}

func (s *bothSetsStand) nativeWithoutSignIns(t *testing.T) *nativeHub {
	t.Helper()
	for _, hub := range s.native {
		if !slices.ContainsFunc(hub.connections(t), func(conn *natsserver.ConnInfo) bool { return strings.HasPrefix(conn.Name, "envoy-broker-callout") }) {
			return hub
		}
	}
	t.Fatal("UNKNOWN: an auth process answers sign-ins at each new server, so none can stand still without holding some up")
	return nil
}

func (s *bothSetsStand) finished(t *testing.T, number int64) bool {
	t.Helper()
	return valueOf[bool](t, s.cutStand, `select finished_at is not null from nats_cuts where number = $1`, number)
}

func (s *bothSetsStand) silentOverdue(t *testing.T) float64 {
	t.Helper()
	return s.overdue(t)[0][`reason="server_silent"`]
}

func TestAnEndStaysOpenWhileOneServerIsSilent(t *testing.T) {
	t.Parallel()
	s := newBothSetsStand(t)
	s.startCuttingBoth(t, s.knowingBoth(offersNative, startsOnNative))
	silent := s.nativeWithoutSignIns(t)
	p, token := s.nativeSession(t, "ses_at_each_server")
	answering := map[string]*nats.Conn{}
	for _, hub := range s.hubs {
		answering[hub.Name()] = s.in(t, p, hub.URL(), token)
	}
	for _, hub := range s.native {
		answering[hub.name] = s.in(t, p, hub.url(), token)
	}
	last := answering[silent.name]
	delete(answering, silent.name)
	othersStay := s.requireOthersStay(t, "ses_of_somebody_else", s.hubs[0].URL(), silent.url())

	goOn := silent.freeze(t)
	ended := time.Now()
	number := s.endPath(t, p.name)
	for server, conn := range answering {
		requireCutInTime(t, conn, ended, p.name+" at "+server)
	}
	testwait.WithinPolling(t, time.Until(ended.Add(natslogin.RowOverdue+3*natslogin.LookLate)), 100*time.Millisecond, "the end to count as overdue for a silent server", func() bool { return s.silentOverdue(t) == 1 })
	testwait.Pause(2 * natslogin.LookLate)
	if s.finished(t, number) || s.silentOverdue(t) != 1 {
		t.Errorf("%s after the end, with %s silent, the end is finished: %t, and it counts %v times as overdue; want it open and one time", time.Since(ended).Round(time.Second), silent.name, s.finished(t, number), s.silentOverdue(t))
	}

	wentOn := time.Now()
	goOn()
	testwait.WithinPolling(t, time.Until(wentOn.Add(cutBound)), 10*time.Millisecond, "the connection at "+silent.name+" to be cut once that server goes on", last.IsClosed)
	s.awaitCutOf(t, number)
	othersStay()
	if counted := s.silentOverdue(t); counted != 1 {
		t.Errorf("once each server has answered the end counts %v times as overdue, want one time", counted)
	}
}

func TestTheCutWorksWithOneSetAwayFromTheStart(t *testing.T) {
	t.Parallel()
	s := newBothSetsStand(t)
	rows := map[string]int64{}
	var ended time.Time
	for _, there := range []struct {
		set, url, door, awaySetting string
		servers                     []string
	}{
		{"the new servers", s.native[0].url(), s.nativeDoor.url, "BROKER_NATS_URLS", []string{"m1", "m2", "m3"}},
		{"today's servers", s.hubs[0].URL(), s.hub, "BROKER_NATIVE_NATS_URLS", []string{"n1", "n2", "n3"}},
	} {
		s.startUntilAnswering(t, there.door, append(s.knowingBoth(offersNative, startsOnNative), there.awaySetting+"=nats://"+reservedAddress(t)))
		for _, server := range there.servers {
			s.awaitCutsAt(t, server)
		}
		p, token := s.nativeSession(t, fmt.Sprintf("ses_%d", len(rows)))
		conn := s.in(t, p, there.url, token)
		othersStay := s.requireOthersStay(t, fmt.Sprintf("ses_other_%d", len(rows)), there.url)
		ended = time.Now()
		rows[there.set] = s.endPath(t, p.name)
		requireCutInTime(t, conn, ended, p.name+" on "+there.set+" alone")
		othersStay()
	}
	testwait.WithinPolling(t, time.Until(ended.Add(natslogin.RowOverdue+3*natslogin.LookLate)), 100*time.Millisecond, "both ends to count as overdue for a silent server", func() bool { return s.silentOverdue(t) == float64(len(rows)) })
	for set, number := range rows {
		if s.finished(t, number) {
			t.Errorf("the end whose connection was on %s is finished, and the other set was never asked", set)
		}
	}
	s.startCuttingBoth(t, s.knowingBoth(offersNative, startsOnNative))
	for _, number := range rows {
		s.awaitCutOf(t, number)
	}
}

func TestAnotherListWaitsForTheNewSet(t *testing.T) {
	t.Parallel()
	s := newBothSetsStand(t)
	settings := s.withEntries(twoLists()...)
	for process := range settings {
		settings[process] = s.knowingBoth(settings[process]...)
	}
	s.startCuttingBoth(t, settings...)
	l := s.twoListed(t, "ses_listed", s.native[2].url())
	l.url = s.hubs[0].URL()
	looks := map[string]bool{}
	for until := time.Now().Add(secondQuestionIsOver); len(looks) < 2 || time.Now().Before(until); testwait.Pause(aRefusedProgramsPause) {
		if time.Now().After(until.Add(otherListIsInWithin)) {
			t.Fatalf("%d looks were stored while the first list was connected on the new servers, want one after the other", len(looks))
		}
		l.requireOtherRefused(t, "on today's servers while the first one was connected on the new ones")
		if look := s.lookOf(t, l.name); look != nil {
			looks[look.generation] = true
		}
	}
	over := s.listIsOver(t, l.name)
	l.conn.Close()
	closed := time.Now()
	testwait.WithinPolling(t, otherListIsInWithin, aRefusedProgramsPause, "the other list to be let in on today's servers", func() bool { return l.tryOther(t) != nil })
	if now := time.Now(); !now.Before(over) {
		t.Errorf("the other list got in %s after the first one's connection closed, once the first one was over by itself", now.Sub(closed))
	}
	s.requireNothingCut(t)
}

func TestAServerThatItsSettingLacksIsToldWithTheSetting(t *testing.T) {
	t.Parallel()
	s := newBothSetsStand(t)
	s.start(t, append(s.knowingBoth(), "BROKER_NATS_SERVER_NAMES=n1,n2,no-server", "BROKER_NATIVE_NATS_SERVER_NAMES=m1,m2,no-new-server"))
	for setting, server := range map[string]string{config.NATSServerNamesVariable: "n3", config.NativeNATSServerNamesVariable: "m3"} {
		s.brokers[0].AwaitRecord(t, natslogin.CutUnnamed, map[string]any{"setting": setting, "server": server})
	}
}
