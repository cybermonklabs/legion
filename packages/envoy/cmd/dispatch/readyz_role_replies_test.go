//go:build multiprocess

package main

import (
	"context"
	"encoding/json"
	"maps"
	"net/http"
	"slices"
	"sync/atomic"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/envoybus/envoybustest"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire/native"
	"github.com/sjawhar/envoy/testnatscallout"
)

const (
	rightMachine = "example-dispatch"
	rightAccount = "system:serviceaccount:dispatch:dispatch"
)

type rightDenial struct{ publish, subscribe []string }

var (
	everyRight    = rightDenial{}
	noRoleReplies = rightDenial{subscribe: []string{"_INBOX_envoy.dispatch." + rightMachine + ".roles.>"}}
)

type rightHub struct {
	*testnatscallout.Hub
	denies atomic.Pointer[rightDenial]
}

func startRightHub(t *testing.T, denial rightDenial) *rightHub {
	t.Helper()
	h := &rightHub{}
	h.denies.Store(&denial)
	h.Hub = testnatscallout.StartDeciding(t, "dispatch/"+rightMachine+"/*="+rightAccount,
		func(context.Context, string) (string, bool, time.Time, time.Time, error) {
			now := time.Now()
			return rightAccount, false, now, now.Add(50 * time.Minute), nil
		},
		func(ctx context.Context, deps testnatscallout.Deps, services []testnatscallout.Service, request testnatscallout.Request) (testnatscallout.Decision, error) {
			decision, err := testnatscallout.Decide(ctx, deps, services, request)
			denial := h.denies.Load()
			decision.Grant.PublishDeny = slices.Concat(decision.Grant.PublishDeny, denial.publish)
			decision.Grant.SubscribeDeny = slices.Concat(decision.Grant.SubscribeDeny, denial.subscribe)
			return decision, err
		})
	testnats.CreateStreamOn(t, h.Admin(t), natsgo.StreamConfig{Name: envoybustest.Stream, Subjects: []string{"notifications.>"}})
	testnats.CreateKeyValueOn(t, h.Admin(t), &natsgo.KeyValueConfig{Bucket: native.PresenceBucket})
	return h
}

func (h *rightHub) startDispatch(t *testing.T, roles string, settings map[string]string) *dispatchProcess {
	t.Helper()
	database := storetest.Open(t)
	env := map[string]string{"NATS_SERVICE_TOKEN_FILE": writeFile(t, "nats-token", "dispatch-platform-token\n"), machineIDSetting: rightMachine}
	maps.Copy(env, settings)
	process := startTaggedRole(t, database, "nats-access", roles, dispatchOptions{
		NATSURL: h.URL(), SkipProvision: true, Env: env,
	})
	process.waitHealthy(t)
	return process
}

func (h *rightHub) giveOnNewConnections(t *testing.T, denial rightDenial) {
	t.Helper()
	h.denies.Store(&denial)
	h.StopServer(t)
	h.StartServer(t)
}

func (h *rightHub) connections(t *testing.T, name string) int {
	t.Helper()
	response, err := http.Get(h.MonitorURL() + "/connz")
	if err != nil {
		t.Fatalf("read the hub's connections: %v", err)
	}
	defer response.Body.Close()
	var listed struct {
		Connections []struct {
			Name string `json:"name"`
		} `json:"connections"`
	}
	if err := json.NewDecoder(response.Body).Decode(&listed); err != nil {
		t.Fatalf("read the hub's connections: %v", err)
	}
	count := 0
	for _, conn := range listed.Connections {
		if conn.Name == name {
			count++
		}
	}
	return count
}

type roleHealth struct {
	Database bool    `json:"db"`
	Replies  *string `json:"role_service_replies"`
}

func (p *dispatchProcess) readRoleHealth(t *testing.T) (told roleHealth, healthy bool) {
	t.Helper()
	answer := p.send(t, http.MethodGet, "/healthz", "", asUser(dispatchTestLogin))
	if err := json.Unmarshal(answer.body, &told); err != nil {
		t.Fatalf("read /healthz: %v: %s", err, answer.body)
	}
	if answer.status != http.StatusOK && told.Database {
		t.Fatalf("GET /healthz: status %d, want %d: %s", answer.status, http.StatusOK, answer.body)
	}
	return told, answer.status == http.StatusOK
}

func (p *dispatchProcess) roleReplies(t *testing.T) *string {
	t.Helper()
	var told roleHealth
	testwait.Eventually(t, "/healthz to answer from a database probe that did not run out of its time", func() (healthy bool) {
		told, healthy = p.readRoleHealth(t)
		return healthy
	})
	return told.Replies
}

func (p *dispatchProcess) awaitRoleReplies(t *testing.T, want string) {
	t.Helper()
	testwait.Eventually(t, "/healthz to answer 200 and say that the replies are "+want, func() bool {
		told, healthy := p.readRoleHealth(t)
		return healthy && told.Replies != nil && *told.Replies == want
	})
}

func TestReadyzNamesARefusedRoleReply(t *testing.T) {
	t.Parallel()
	anyMissing := logLine("dispatch: NATS access is missing")
	missingLine := anyMissing.with("access", roleServiceReplies).holding("error", "Permissions Violation for Subscription").at("ERROR")
	t.Run("refused at the start", func(t *testing.T) {
		t.Parallel()
		dispatchSlots.reserve(t, 3)
		hub := startRightHub(t, noRoleReplies)
		rooms := hub.startDispatch(t, "rooms", nil)
		waitReadyz(t, rooms)
		if replies := rooms.roleReplies(t); replies != nil {
			t.Errorf("a process that asks the role service nothing says %q on /healthz, want no state", *replies)
		}
		if count := hub.connections(t, roleServiceConnection); count != 0 {
			t.Errorf("a process that asks the role service nothing has %d connections to it, want none", count)
		}

		asking := []*dispatchProcess{
			hub.startDispatch(t, "api,rooms", nil), hub.startDispatch(t, "worker", nil),
		}
		for _, process := range asking {
			waitReadyz(t, process, roleServiceReplies)
			process.awaitRoleReplies(t, "refused")
			process.awaitLoggedLine(t, missingLine)
		}
		if count := hub.connections(t, roleServiceConnection); count != len(asking) {
			t.Errorf("an api and a worker have %d connections to the role service, want one each", count)
		}

		hub.giveOnNewConnections(t, everyRight)
		for _, process := range asking {
			process.awaitRoleReplies(t, "confirmed")
			waitReadyz(t, process)
		}
	})
	t.Run("without NATS", func(t *testing.T) {
		t.Parallel()
		worker := startTaggedRole(t, storetest.Open(t), "role-replies", "worker", dispatchOptions{})
		worker.waitHealthy(t)
		if replies := worker.roleReplies(t); replies != nil {
			t.Errorf("/healthz says %q without NATS, want no state", *replies)
		}
	})
	t.Run("refused after it was given", func(t *testing.T) {
		t.Parallel()
		hub := startRightHub(t, everyRight)
		worker := hub.startDispatch(t, "worker", nil)
		worker.awaitRoleReplies(t, "confirmed")
		if worker.loggedLine(anyMissing) {
			t.Fatalf("a right that is in place is named as missing:\n%s", worker.Output)
		}

		hub.giveOnNewConnections(t, noRoleReplies)
		worker.awaitRoleReplies(t, "refused")
		worker.awaitLoggedLine(t, missingLine)
		waitReadyz(t, worker)

		hub.giveOnNewConnections(t, everyRight)
		worker.awaitRoleReplies(t, "confirmed")
		waitReadyz(t, worker)
	})
}
