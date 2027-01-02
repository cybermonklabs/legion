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

func (p *dispatchProcess) refusedAccess(t *testing.T) []string {
	t.Helper()
	var told struct {
		Refused []string `json:"refused"`
	}
	if err := json.Unmarshal(p.call(t, http.MethodGet, "/healthz", "", http.StatusOK), &told); err != nil {
		t.Fatalf("read /healthz: %v", err)
	}
	return told.Refused
}

func (p *dispatchProcess) awaitRefused(t *testing.T, names ...string) {
	t.Helper()
	testwait.Eventually(t, "/healthz to name what is refused", func() bool { return slices.Equal(p.refusedAccess(t), names) })
}

func (h *rightHub) dropPresenceBucket(t *testing.T) {
	t.Helper()
	js, err := h.Admin(t).JetStream()
	if err == nil {
		err = js.DeleteKeyValue(native.PresenceBucket)
	}
	if err != nil {
		t.Fatalf("drop the bucket of the presence records: %v", err)
	}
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
		return hub.startDispatch(t, roles, nil)
	}
	t.Run("no answers of the endpoints", func(t *testing.T) {
		t.Parallel()
		dispatchSlots.reserve(t, 3)
		hub := startRightHub(t, noSessionReplies)
		rooms := start(t, hub, "rooms")
		waitReadyz(t, rooms)
		if refused := rooms.refusedAccess(t); len(refused) != 0 {
			t.Errorf("a process that reaches no session says on /healthz that %q are refused, want nothing", refused)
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
		hub.dropPresenceBucket(t)
		worker := start(t, hub, "worker")
		waitReadyz(t, worker, sessionPresence)
		worker.awaitLoggedLine(t, lineOf(sessionPresence))
		hub.makePresenceBucket(t)
		waitReadyz(t, worker)
	})
	t.Run("a NATS that is away", func(t *testing.T) {
		t.Parallel()
		hub := startRightHub(t, everyRight)
		hub.StopServer(t)
		worker := start(t, hub, "worker")
		waitReadyz(t, worker)
		if refused := worker.refusedAccess(t); len(refused) != 0 {
			t.Errorf("with NATS away /healthz says that %q are refused, want nothing", refused)
		}
	})
	for name, denial := range map[string]rightDenial{sessionEndpointReplies: noSessionReplies, sessionPresence: noPresenceReads} {
		t.Run(name+" refused after it was given", func(t *testing.T) {
			t.Parallel()
			hub := startRightHub(t, everyRight)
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
				return slices.Equal(web.refusedAccess(t), []string{name})
			})
			web.awaitLoggedLine(t, lineOf(name))
			waitReadyz(t, web)
			hub.giveOnNewConnections(t, everyRight)
			web.awaitRefused(t)
			waitReadyz(t, web)
		})
	}
}
