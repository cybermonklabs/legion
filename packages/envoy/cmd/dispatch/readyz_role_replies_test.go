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

	"github.com/cybermonklabs/legion/packages/envoy/envoybus/envoybustest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/config"
	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/natscallout"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store/storetest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testnats"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
	"github.com/cybermonklabs/legion/packages/envoy/testnatscallout"
)

const (
	rightMachine = "example-dispatch"
	rightAccount = "system:serviceaccount:dispatch:dispatch"
	rightReplies = "_INBOX_envoy.dispatch." + rightMachine + ".roles.>"
)

type rightHub struct {
	*testnatscallout.Hub
	refuses atomic.Bool
}

func startRightHub(t *testing.T) *rightHub {
	t.Helper()
	h := &rightHub{}
	h.Hub = testnatscallout.StartDeciding(t, "dispatch/"+rightMachine+"/*="+rightAccount,
		func(context.Context, string) (string, bool, time.Time, time.Time, error) {
			now := time.Now()
			return rightAccount, false, now, now.Add(50 * time.Minute), nil
		},
		func(ctx context.Context, deps natscallout.Deps, services []config.NATSService, request natscallout.Request) (natscallout.Decision, error) {
			decision, err := natscallout.Decide(ctx, deps, services, request)
			if h.refuses.Load() {
				decision.Grant.SubscribeDeny = append(slices.Clone(decision.Grant.SubscribeDeny), rightReplies)
			}
			return decision, err
		})
	testnats.CreateStreamOn(t, h.Admin(t), natsgo.StreamConfig{Name: envoybustest.Stream, Subjects: []string{"notifications.>"}})
	return h
}

func (h *rightHub) startDispatch(t *testing.T, roles string) *dispatchProcess {
	t.Helper()
	database := storetest.Open(t)
	process := startTaggedRole(t, database, "role-replies", roles, dispatchOptions{
		NATSURL: h.URL(), SkipProvision: true,
		Env: map[string]string{
			"NATS_SERVICE_TOKEN_FILE": writeFile(t, "nats-token", "dispatch-platform-token\n"),
			roleDeliverySetting:       roleDeliveryService,
			machineIDSetting:          rightMachine,
		},
	})
	process.waitHealthy(t)
	return process
}

func (h *rightHub) giveOnNewConnections(t *testing.T, right bool) {
	t.Helper()
	h.refuses.Store(!right)
	h.StopServer(t)
	h.StartServer(t)
}

func (h *rightHub) roleConnections(t *testing.T) int {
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
		if conn.Name == roleServiceConnection {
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
		dispatchSlots.reserve(t, 2)
		hub := startRightHub(t)
		hub.refuses.Store(true)
		web := hub.startDispatch(t, "api,rooms")
		waitReadyz(t, web)
		if told, _ := web.roleHealth(t); told.Delivery != roleDeliveryService || told.Replies != nil {
			t.Errorf("a process that sends no role message says %+v on /healthz, want %q and no state", told, roleDeliveryService)
		}
		if count := hub.roleConnections(t); count != 0 {
			t.Errorf("a process that sends no role message has %d connections for them, want none", count)
		}

		worker := hub.startDispatch(t, "worker")
		waitReadyz(t, worker, roleServiceReplies)
		worker.awaitRoleReplies(t, "refused")
		worker.awaitLoggedLine(t, missingLine)
		if count := hub.roleConnections(t); count != 1 {
			t.Errorf("the control: a worker has %d connections for role messages, want 1", count)
		}

		hub.giveOnNewConnections(t, true)
		worker.awaitRoleReplies(t, "confirmed")
		waitReadyz(t, worker)
	})
	t.Run("at the listener", func(t *testing.T) {
		t.Parallel()
		worker := startTaggedRole(t, storetest.Open(t), "role-replies", "worker", dispatchOptions{})
		worker.waitHealthy(t)
		if told, _ := worker.roleHealth(t); told.Delivery != roleDeliveryListener || told.Replies != nil {
			t.Errorf("/healthz says %+v with the setting unset, want %q and no state", told, roleDeliveryListener)
		}
	})
	t.Run("refused after it was given", func(t *testing.T) {
		t.Parallel()
		hub := startRightHub(t)
		worker := hub.startDispatch(t, "worker")
		worker.awaitRoleReplies(t, "confirmed")
		if worker.loggedLine(anyMissing) {
			t.Fatalf("a right that is in place is named as missing:\n%s", worker.Output)
		}

		hub.giveOnNewConnections(t, false)
		worker.awaitRoleReplies(t, "refused")
		worker.awaitLoggedLine(t, missingLine)
		waitReadyz(t, worker)

		hub.giveOnNewConnections(t, true)
		worker.awaitRoleReplies(t, "confirmed")
		waitReadyz(t, worker)
	})
}
