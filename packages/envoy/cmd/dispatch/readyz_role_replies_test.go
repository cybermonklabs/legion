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

	"github.com/sjawhar/envoy/internal/bus"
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
	testnats.CreateStreamOn(t, h.Admin(t), natsgo.StreamConfig{Name: bus.Stream, Subjects: []string{"notifications.>"}})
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

func (p *dispatchProcess) requireReadyz(t *testing.T, status int, missing ...string) {
	t.Helper()
	var got readyzResponse
	if err := json.Unmarshal(p.call(t, http.MethodGet, "/readyz", "", status), &got); err != nil {
		t.Fatalf("read /readyz: %v", err)
	}
	if !slices.Equal(got.Missing, missing) {
		t.Fatalf("/readyz names %q as missing, want %q", got.Missing, missing)
	}
}

func TestReadyzNamesARefusedRoleReply(t *testing.T) {
	t.Parallel()
	missingLine := []string{"level=ERROR", `msg="dispatch: NATS access is missing"`, "access=" + roleServiceReplies, "Permissions Violation for Subscription"}
	t.Run("refused at the start", func(t *testing.T) {
		t.Parallel()
		dispatchSlots.reserve(t, 3)
		hub := startRightHub(t)
		hub.refuses.Store(true)
		rooms := hub.startDispatch(t, "rooms")
		rooms.requireReadyz(t, http.StatusOK)
		if told, _ := rooms.roleHealth(t); told.Delivery != roleDeliveryService || told.Replies != nil {
			t.Errorf("a process that asks the role service nothing says %+v on /healthz, want %q and no state", told, roleDeliveryService)
		}
		if count := hub.roleConnections(t); count != 0 {
			t.Errorf("a process that asks the role service nothing has %d connections to it, want none", count)
		}

		asking := []*dispatchProcess{hub.startDispatch(t, "api,rooms"), hub.startDispatch(t, "worker")}
		for _, process := range asking {
			process.requireReadyz(t, http.StatusServiceUnavailable, roleServiceReplies)
			process.awaitRoleReplies(t, "refused")
			process.awaitLog(t, missingLine...)
		}
		if count := hub.roleConnections(t); count != len(asking) {
			t.Errorf("an api and a worker have %d connections to the role service, want one each", count)
		}

		hub.giveOnNewConnections(t, true)
		for _, process := range asking {
			process.awaitRoleReplies(t, "confirmed")
			process.requireReadyz(t, http.StatusOK)
		}
	})
	t.Run("refused after it was given", func(t *testing.T) {
		t.Parallel()
		hub := startRightHub(t)
		worker := hub.startDispatch(t, "worker")
		worker.awaitRoleReplies(t, "confirmed")
		if worker.logged(missingLine[1]) {
			t.Fatalf("a right that is in place is named as missing:\n%s", worker.Output)
		}

		hub.giveOnNewConnections(t, false)
		worker.awaitRoleReplies(t, "refused")
		worker.awaitLog(t, missingLine...)
		worker.requireReadyz(t, http.StatusOK)

		hub.giveOnNewConnections(t, true)
		worker.awaitRoleReplies(t, "confirmed")
		worker.requireReadyz(t, http.StatusOK)
	})
}
