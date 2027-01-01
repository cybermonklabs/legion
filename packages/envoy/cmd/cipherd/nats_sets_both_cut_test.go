//go:build unix

package main

import (
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/nats-io/nats.go"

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
	s.startCutting(t, settings, settings)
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
