//go:build natslive

package catchup

import (
	"context"
	"errors"
	"log/slog"
	"strings"
	"sync"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/goroutinetest"
	"github.com/sjawhar/envoy/internal/logtest"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/natsversion"
)

const refusedPinVersion = "2.0.1"

var closingPinRule = natsversion.HubRule{Minimum: "2.0.0", Refused: []string{refusedPinVersion}}

type closingPin struct {
	service *Service
	pin     *bus.Client
	pinHub  *testnats.Proxy
	storage *testnats.HandshakeHold
	logs    *logtest.Buffer
	making  func()
}

func newClosingPin(t *testing.T, rule natsversion.HubRule) *closingPin {
	t.Helper()
	_, uri := testnats.Start(t)
	p := &closingPin{pinHub: testnats.StartProxy(t, uri), storage: testnats.StartHandshakeHold(t, uri), logs: &logtest.Buffer{}}
	p.service = newFormGateService(t, uri, slog.New(slog.NewJSONHandler(p.logs, nil)))
	p.service.hubGate = func(service natsversion.Service, clients ...*bus.Client) *bus.HubGate {
		if making := p.making; making != nil {
			p.making = nil
			making()
		}
		return bus.NewHubGateForTest(t, service, rule, clients...)
	}
	p.service.store = hubClient(t, p.storage.URL(), bus.WithReconnectWait(10*time.Millisecond))
	p.service.answer = hubClient(t, uri)
	p.dialPin(t)
	if !p.service.checkHub(testwait.Context(t)) {
		t.Fatalf("control: the hub check refused while every connection stood on a passing server:\n%s", p.logs.String())
	}
	return p
}

func hubClient(t *testing.T, url string, options ...bus.ConnectOption) *bus.Client {
	t.Helper()
	noEnv := func(string) (string, bool) { return "", false }
	client, err := bus.Connect([]string{url}, append([]bus.ConnectOption{bus.WithEnvironment(noEnv), bus.WithoutStreamSubjects()}, options...)...)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(client.Close)
	return client
}

func (p *closingPin) dialPin(t *testing.T) {
	t.Helper()
	p.pin = hubClient(t, p.pinHub.URL(), bus.WithoutReconnect())
	p.service.pinnedClient = p.pin
}

func (p *closingPin) dialRefusedPin(t *testing.T) {
	t.Helper()
	p.pinHub.Cut()
	p.pinHub.Restore()
	p.pinHub.AnnounceBuild(refusedPinVersion, "0badbad")
	p.dialPin(t)
}

func (p *closingPin) closePinSocket(t *testing.T) {
	t.Helper()
	p.pinHub.Cut()
	now, cancel := context.WithCancel(testwait.Context(t))
	cancel()
	testwait.Until(t, "the pinned connection's socket to close", func() (error, bool) {
		_, err := p.pin.HubBuild(now)
		return err, err != nil
	})
}

func (p *closingPin) endPin(t *testing.T) {
	t.Helper()
	p.closePinSocket(t)
	testwait.Until(t, "the pinned client to note its connection's end", func() (bool, bool) {
		connected := p.pin.Connected()
		return connected, !connected
	})
}

func (p *closingPin) holdEndNote(t *testing.T) (release func()) {
	t.Helper()
	held := make(chan struct{})
	release = sync.OnceFunc(func() { close(held) })
	t.Cleanup(release)
	conn := p.pin.Connection()
	note := conn.DisconnectErrHandler()
	conn.SetDisconnectErrHandler(func(conn *natsgo.Conn, err error) {
		<-held
		note(conn, err)
	})
	return release
}

func (p *closingPin) recheckAs(t *testing.T, making func()) bool {
	t.Helper()
	ForgetHubVerdictForTest(p.service)
	p.making = making
	return p.service.checkHub(testwait.Context(t))
}

type runningHubCheck struct {
	goroutine uint64
	answered  <-chan bool
}

func (p *closingPin) startCheck(t *testing.T) runningHubCheck {
	t.Helper()
	ctx := testwait.Context(t)
	started, answered := make(chan uint64, 1), make(chan bool, 1)
	go func() {
		started <- goroutinetest.ID()
		answered <- p.service.checkHub(ctx)
	}()
	return runningHubCheck{goroutine: testwait.Receive(t, "the hub check's goroutine to start", started), answered: answered}
}

func (c runningHubCheck) waitsForASocket() (string, bool) {
	stack, live := goroutinetest.Trace(c.goroutine)
	return stack, live && strings.Contains(stack, "[select]") && strings.Contains(stack, "bus.connectedHubSocket(")
}

func (p *closingPin) lastCheck(t *testing.T) map[string]any {
	t.Helper()
	var last map[string]any
	for _, line := range logtest.JSONLines(t, p.logs.String()) {
		if line["msg"] == hubCheckLine {
			last = line
		}
	}
	return last
}

func (p *closingPin) requireLeft(t *testing.T) {
	t.Helper()
	check := p.lastCheck(t)
	if _, named := check["pinned"]; named || check["verdict"] != hubCheckPasses {
		t.Errorf("the check that the closed pinned connection left logged %v, want a pass of the storage and answering connections alone", check)
	}
	if err := p.service.storePermission(); err != nil {
		t.Errorf("the closed pinned connection holds the replica's stores: %v", err)
	}
	if stopped := p.logs.Lines("catch-up serves nothing while a cause does not hold"); stopped != "" {
		t.Errorf("the closed pinned connection stopped the replica:\n%s", stopped)
	}
	p.dialRefusedPin(t)
	if p.service.checkHub(testwait.Context(t)) {
		t.Error("the hub check passed the next pinned dial, which reached a server the rule refuses")
	}
}

func TestAPinThatClosesBeforeItsOwnHubCheckLeavesTheGate(t *testing.T) {
	t.Parallel()
	p := newClosingPin(t, closingPinRule)
	if !p.recheckAs(t, func() { p.endPin(t) }) {
		t.Fatalf("the hub check refused a replica whose pinned connection closed after the check read it as connected:\n%s", p.logs.String())
	}
	p.requireLeft(t)
}

func TestAPinThatClosesDuringTheStorageWaitLeavesTheGate(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name  string
		noted bool
	}{
		{"its client noted the end", true},
		{"its socket closed before its client noted the end", false},
	} {
		t.Run(row.name, func(t *testing.T) {
			p := newClosingPin(t, closingPinRule)
			note := p.holdEndNote(t)
			p.storage.HoldReconnect(t, p.service.store.Connection())
			t.Cleanup(p.storage.Release)
			check := p.startCheck(t)
			testwait.UntilBeforeAnswer(t, "the hub check to pass the pinned connection and wait for the storage connection's next socket", "the hub check", check.answered, check.waitsForASocket)
			if row.noted {
				note()
				p.endPin(t)
			} else {
				p.closePinSocket(t)
				if !p.pin.Connected() {
					t.Fatal("control: the pinned client noted its end while the test held the note")
				}
			}
			p.storage.Release()
			testwait.Until(t, "the hub check to answer, or to wait on the pinned client outside its gate", func() (string, bool) {
				if len(check.answered) > 0 {
					return "answered", true
				}
				stack, waits := check.waitsForASocket()
				return stack, waits && !strings.Contains(stack, "bus.(*HubGate).")
			})
			note()
			if !testwait.Receive(t, "the hub check to answer", check.answered) {
				t.Fatalf("the hub check refused a replica whose pinned connection closed while the check waited for the storage connection:\n%s", p.logs.String())
			}
			p.requireLeft(t)
		})
	}
}

func TestAClosedRequiredConnectionStillRefusesTheHubCheck(t *testing.T) {
	t.Parallel()
	storage := func(s *Service) *bus.Client { return s.store }
	answering := func(s *Service) *bus.Client { return s.answer }
	for _, row := range []struct {
		name      string
		required  func(*Service) *bus.Client
		pinCloses bool
	}{
		{"storage", storage, false},
		{"storage and pinned", storage, true},
		{"answering", answering, false},
		{"answering and pinned", answering, true},
	} {
		t.Run(row.name, func(t *testing.T) {
			p := newClosingPin(t, closingPinRule)
			passes := p.recheckAs(t, func() {
				if row.pinCloses {
					p.endPin(t)
				}
				row.required(p.service).Close()
			})
			if passes || p.service.causeHolds(servingHubCheck) {
				t.Errorf("the hub check passed with a closed required connection:\n%s", p.logs.String())
			}
			if err := p.service.storePermission(); !errors.Is(err, errStoresHeld) {
				t.Errorf("the store permission after the refusal answers %v, want errStoresHeld", err)
			}
		})
	}
}

func TestALivePinOnARefusedServerRefusesTheHubCheckUntilItCloses(t *testing.T) {
	t.Parallel()
	p := newClosingPin(t, closingPinRule)
	p.dialRefusedPin(t)
	if p.recheckAs(t, nil) {
		t.Errorf("the hub check passed a live pinned connection on a server the rule refuses:\n%s", p.logs.String())
	}
	check := p.lastCheck(t)
	if read, _ := check["pinned"].(map[string]any); read["version"] != refusedPinVersion || check["verdict"] == hubCheckPasses {
		t.Errorf("the refusal logged %v, want the pinned connection's version %s", check, refusedPinVersion)
	}
	p.endPin(t)
	if !p.service.checkHub(testwait.Context(t)) {
		t.Errorf("the hub check still refused once the refused pinned connection closed:\n%s", p.logs.String())
	}
}

func TestAnEmptyHubRulePassesAClosingPin(t *testing.T) {
	t.Parallel()
	p := newClosingPin(t, natsversion.HubRule{})
	if !p.recheckAs(t, func() { p.endPin(t) }) {
		t.Errorf("a rule that checks no service refused a replica whose pinned connection closed:\n%s", p.logs.String())
	}
}
