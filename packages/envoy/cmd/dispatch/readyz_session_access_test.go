//go:build multiprocess

package main

import (
	"encoding/json"
	"net/http"
	"slices"
	"testing"

	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire/native"
	"github.com/sjawhar/envoy/natsgrant"
)

var (
	noSessionReplies = rightDenial{subscribe: []string{natsgrant.DispatchEndpointsReplyPrefix(rightMachine) + ".>"}}
	noPresenceReads  = rightDenial{publish: append(natsgrant.KVRead(native.PresenceBucket),
		"$JS.API.DIRECT.GET.KV_"+native.PresenceBucket, "$JS.API.DIRECT.GET.KV_"+native.PresenceBucket+".>")}
)

type sessionHealth struct {
	Delivery        string   `json:"session_delivery"`
	NativeFollowers bool     `json:"native_followers"`
	Refused         []string `json:"refused"`
}

func (p *dispatchProcess) sessionHealth(t *testing.T) (told sessionHealth) {
	t.Helper()
	if err := json.Unmarshal(p.call(t, http.MethodGet, "/healthz", "", http.StatusOK), &told); err != nil {
		t.Fatalf("read /healthz: %v", err)
	}
	return told
}

func (p *dispatchProcess) awaitRefused(t *testing.T, names ...string) {
	t.Helper()
	testwait.Eventually(t, "/healthz to name what is refused", func() bool { return slices.Equal(p.sessionHealth(t).Refused, names) })
}

func (h *rightHub) makePresenceBucket(t *testing.T) {
	t.Helper()
	testnats.CreateKeyValueOn(t, h.Admin(t), &natsgo.KeyValueConfig{Bucket: native.PresenceBucket})
}

func TestReadyzNamesWhatASessionReadLacks(t *testing.T) {
	t.Parallel()
	lineOf := func(name string) lineWant {
		return logLine("dispatch: NATS access is missing").with("access", name).at("ERROR")
	}
	start := func(t *testing.T, hub *rightHub, roles string) *dispatchProcess {
		t.Helper()
		return hub.startDispatch(t, roles, sessionDeliverySetting, sessionDeliveryEnvoy)
	}
	t.Run("no answers of the endpoints", func(t *testing.T) {
		t.Parallel()
		dispatchSlots.reserve(t, 3)
		hub := startRightHub(t, noSessionReplies)
		hub.makePresenceBucket(t)
		rooms := start(t, hub, "rooms")
		waitReadyz(t, rooms)
		if told := rooms.sessionHealth(t); told.Delivery != sessionDeliveryEnvoy || len(told.Refused) != 0 {
			t.Errorf("a process that reaches no session says %+v on /healthz, want %q and nothing refused", told, sessionDeliveryEnvoy)
		}
		if count := hub.connections(t, sessionsConnection) + hub.connections(t, sessionSendsConnection); count != 0 {
			t.Errorf("a process that reaches no session has %d connections for them, want none", count)
		}
		reaching := []*dispatchProcess{start(t, hub, "api"), start(t, hub, "worker")}
		for _, process := range reaching {
			waitReadyz(t, process, sessionEndpointReplies)
			process.awaitRefused(t, sessionEndpointReplies)
			process.awaitLoggedLine(t, lineOf(sessionEndpointReplies))
		}
		hub.giveOnNewConnections(t, everyRight)
		for _, process := range reaching {
			waitReadyz(t, process)
			process.awaitRefused(t)
		}
	})
	t.Run("no right to the presence records", func(t *testing.T) {
		t.Parallel()
		hub := startRightHub(t, noPresenceReads)
		hub.makePresenceBucket(t)
		worker := start(t, hub, "worker")
		waitReadyz(t, worker, sessionPresence)
		worker.awaitLoggedLine(t, lineOf(sessionPresence))
		hub.giveOnNewConnections(t, everyRight)
		waitReadyz(t, worker)
		worker.awaitRefused(t)
	})
	t.Run("no presence bucket", func(t *testing.T) {
		t.Parallel()
		hub := startRightHub(t, everyRight)
		worker := start(t, hub, "worker")
		waitReadyz(t, worker, sessionPresence)
		worker.awaitLoggedLine(t, lineOf(sessionPresence))
		hub.makePresenceBucket(t)
		waitReadyz(t, worker)
	})
	t.Run("no answers of fan-out", func(t *testing.T) {
		t.Parallel()
		dispatchSlots.reserve(t, 3)
		hub := startRightHub(t, rightDenial{subscribe: []string{natsgrant.FanoutDispatchAnswers + ".>"}})
		hub.makePresenceBucket(t)
		start := func(role, setting string) *dispatchProcess {
			return hub.startDispatch(t, role, sessionDeliverySetting, sessionDeliveryEnvoy, nativeFollowersSetting, setting)
		}
		for _, unasking := range []struct{ role, setting string }{{"worker", "on"}, {"api", "off"}} {
			waitReadyz(t, start(unasking.role, unasking.setting))
			if count := hub.connections(t, fanoutConnection); count != 0 {
				t.Errorf("a process of the role %s at %s has %d connections for fan-out's answers, want none", unasking.role, unasking.setting, count)
			}
		}
		web := start("api", "on")
		waitReadyz(t, web, fanoutReplies)
		web.awaitLoggedLine(t, lineOf(fanoutReplies))
		if !web.sessionHealth(t).NativeFollowers {
			t.Error("/healthz says that the list of followers leaves native ones out")
		}
		hub.giveOnNewConnections(t, everyRight)
		waitReadyz(t, web)
	})
	t.Run("a NATS that is away", func(t *testing.T) {
		t.Parallel()
		hub := startRightHub(t, everyRight)
		hub.StopServer(t)
		worker := start(t, hub, "worker")
		waitReadyz(t, worker)
		if told := worker.sessionHealth(t); len(told.Refused) != 0 {
			t.Errorf("with NATS away /healthz says that %q are refused, want nothing", told.Refused)
		}
	})
	for name, denial := range map[string]rightDenial{sessionEndpointReplies: noSessionReplies, sessionPresence: noPresenceReads} {
		t.Run(name+" refused after it was given", func(t *testing.T) {
			t.Parallel()
			hub := startRightHub(t, everyRight)
			hub.makePresenceBucket(t)
			web := start(t, hub, "api")
			waitReadyz(t, web)
			readSessions := func() { _, _ = web.tryCall(http.MethodGet, "/api/v1/agents", "", http.StatusOK) }
			readSessions()
			if web.loggedLine(lineOf(name)) {
				t.Fatalf("a right that is in place is named as missing:\n%s", web.Output)
			}
			hub.giveOnNewConnections(t, denial)
			testwait.Eventually(t, "/healthz to name what a read of the sessions was refused", func() bool {
				readSessions()
				return slices.Equal(web.sessionHealth(t).Refused, []string{name})
			})
			web.awaitLoggedLine(t, lineOf(name))
			waitReadyz(t, web)
			hub.giveOnNewConnections(t, everyRight)
			web.awaitRefused(t)
			waitReadyz(t, web)
		})
	}
}
