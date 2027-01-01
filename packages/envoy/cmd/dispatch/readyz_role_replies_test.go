//go:build multiprocess

package main

import (
	"context"
	"encoding/json"
	"net/http"
	"slices"
	"sync/atomic"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/envoybus/envoybustest"
	"github.com/sjawhar/envoy/internal/cipher/config"
	"github.com/sjawhar/envoy/internal/cipher/natscallout"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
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
		func(ctx context.Context, deps natscallout.Deps, services []config.NATSService, request natscallout.Request) (natscallout.Decision, error) {
			decision, err := natscallout.Decide(ctx, deps, services, request)
			denial := h.denies.Load()
			decision.Grant.PublishDeny = slices.Concat(decision.Grant.PublishDeny, denial.publish)
			decision.Grant.SubscribeDeny = slices.Concat(decision.Grant.SubscribeDeny, denial.subscribe)
			return decision, err
		})
	testnats.CreateStreamOn(t, h.Admin(t), natsgo.StreamConfig{Name: envoybustest.Stream, Subjects: []string{"notifications.>"}})
	return h
}

func (h *rightHub) startDispatch(t *testing.T, roles, setting, value string) *dispatchProcess {
	t.Helper()
	database := storetest.Open(t)
	process := startTaggedRole(t, database, "nats-access", roles, dispatchOptions{
		NATSURL: h.URL(), SkipProvision: true,
		Env: map[string]string{
			"NATS_SERVICE_TOKEN_FILE": writeFile(t, "nats-token", "dispatch-platform-token\n"),
			setting:                   value,
			machineIDSetting:          rightMachine,
		},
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
	Delivery string  `json:"role_delivery"`
	Replies  *string `json:"role_service_replies"`
}

func (p *dispatchProcess) roleHealth(t *testing.T) (told roleHealth, replies string) {
	t.Helper()
	if err := json.Unmarshal(p.call(t, http.MethodGet, "/healthz", "", http.StatusOK), &told); err != nil {
		t.Fatalf("read /healthz: %v", err)
	}
	if told.Replies != nil {
		replies = *told.Replies
	}
	return told, replies
}

func (p *dispatchProcess) awaitRoleReplies(t *testing.T, want string) {
	t.Helper()
	testwait.Eventually(t, "/healthz to say that the replies are "+want, func() bool {
		_, replies := p.roleHealth(t)
		return replies == want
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
		rooms := hub.startDispatch(t, "rooms", roleDeliverySetting, roleDeliveryService)
		waitReadyz(t, rooms)
		if told, _ := rooms.roleHealth(t); told.Delivery != roleDeliveryService || told.Replies != nil {
			t.Errorf("a process that asks the role service nothing says %+v on /healthz, want %q and no state", told, roleDeliveryService)
		}
		if count := hub.connections(t, roleServiceConnection); count != 0 {
			t.Errorf("a process that asks the role service nothing has %d connections to it, want none", count)
		}

		asking := []*dispatchProcess{
			hub.startDispatch(t, "api,rooms", roleDeliverySetting, roleDeliveryService), hub.startDispatch(t, "worker", roleDeliverySetting, roleDeliveryService),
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
	t.Run("at the listener", func(t *testing.T) {
		t.Parallel()
		worker := startTaggedRole(t, storetest.Open(t), "role-replies", "worker", dispatchOptions{})
		worker.waitHealthy(t)
		if told, _ := worker.roleHealth(t); told.Delivery != deliveryListener || told.Replies != nil {
			t.Errorf("/healthz says %+v with the setting unset, want %q and no state", told, deliveryListener)
		}
	})
	t.Run("refused after it was given", func(t *testing.T) {
		t.Parallel()
		hub := startRightHub(t, everyRight)
		worker := hub.startDispatch(t, "worker", roleDeliverySetting, roleDeliveryService)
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
