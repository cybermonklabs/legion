//go:build testhooks

package main

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"testing"

	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/bus/bustest"
	"github.com/sjawhar/envoy/internal/cmdtest"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/logtest"
	"github.com/sjawhar/envoy/internal/roles"
	"github.com/sjawhar/envoy/internal/rolestore/rolestoretest"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire"
	"github.com/sjawhar/envoy/natscred"
	"github.com/sjawhar/envoy/natsgrant"
)

const passRoleStorage = "role-storage/-/*"

type sidesHub struct {
	*passHub
	admin *natsgo.Conn
	logs  *logtest.Buffer
}

func startSidesHub(t *testing.T, small, rest roles.Group, listeners ...string) *sidesHub {
	t.Helper()
	hub := &sidesHub{passHub: startPassHub(t, append(listeners, passRoleService, passRoleStorage)...), logs: &logtest.Buffer{}}
	hub.admin = hub.Admin(t)
	if err := bustest.Provision(hub.admin, 1); err != nil {
		t.Fatalf("provision the hub's buckets: %v", err)
	}
	cluster := &testnats.Cluster{Servers: []*testnats.Server{testnats.ServerAt(hub.URL())}}
	rolestoretest.ProvisionMissing(t, cluster, hub.admin)
	rolestoretest.Private(t, hub.admin)
	rolestoretest.Serve(t, hub.admin, small, rest)
	return hub
}

func (h *sidesHub) serveRoles(t *testing.T) {
	t.Helper()
	calls, _ := natscred.RoleService(natscred.ServiceFile(h.credential(t, passRoleService), natscred.ServiceTokenFileEnvVar))
	stores, _ := natscred.RoleStorage(natscred.ServiceFile(h.credential(t, passRoleStorage), natscred.ServiceTokenFileEnvVar))
	dial := func(credential natsgo.Option, inbox string) func(context.Context) (*natsgo.Conn, error) {
		return func(context.Context) (*natsgo.Conn, error) {
			return natsgo.Connect(h.URL(), credential, natsgo.CustomInboxPrefix(inbox), natsgo.NoReconnect())
		}
	}
	runRoleService(t, h.logs, dial(calls, natsgrant.RoleServiceInbox), dial(stores, natsgrant.RoleStorageInbox))
}

func (h *sidesHub) listener(t *testing.T, entry, machine string, env ...string) *listenerProcess {
	t.Helper()
	return startListenerProcessAsIs(t, cmdtest.Build(t, "envoy-listener"), h.URL(), machine,
		append(env, bus.ServiceTokenFileEnvVar+"="+h.credential(t, entry), bus.AllowRemoteEnvVar+"=1")...)
}

func (h *sidesHub) written(t *testing.T, bucket, key string) bool {
	t.Helper()
	js, err := h.admin.JetStream()
	if err != nil {
		t.Fatal(err)
	}
	info, err := js.StreamInfo("KV_"+bucket, &natsgo.StreamInfoRequest{SubjectsFilter: "$KV." + bucket + "." + key})
	if err != nil {
		t.Fatal(err)
	}
	return len(info.State.Subjects) > 0
}

func TestAListenerProcessFollowsBothSidesOnAHubWithAnAuthCallout(t *testing.T) {
	t.Parallel()
	const entry, machine = "listener/sides-plain/*", "sides-plain"
	hub := startSidesHub(t, onListener(sidesSmall), onService(), entry)
	hub.serveRoles(t)
	listener := hub.listener(t, entry, machine)
	listener.waitHealthy(t)
	js, err := hub.admin.JetStream()
	if err != nil {
		t.Fatal(err)
	}
	for _, row := range []struct {
		role    string
		service bool
	}{{sidesSmall, false}, {sidesRole, true}} {
		holder := claimRoleThrough(t, listener, row.role)
		if here := hub.written(t, bus.RoleClaimBucket, row.role); here == row.service {
			t.Errorf("the claim of %s lies at the listener: %t, want %t", row.role, here, !row.service)
		}
		status, body := callListener(t, listener.port, http.MethodGet, "/v1/roles/"+row.role, "")
		var found listenerwire.RoleHolder
		if err := json.Unmarshal([]byte(body), &found); err != nil || status != http.StatusOK || found.Holder != holder || found.HolderEpoch == 0 {
			t.Errorf("the lookup of %s answered %d %s, want %s with its epoch\n%s", row.role, status, body, holder, hub.logs)
		}
		status, body = callListener(t, listener.port, http.MethodPost, publishRoute, fmt.Sprintf(`{"topic":"notifications.role.%s","source_session":%q,"message":"for the holder"}`, row.role, holder))
		if status != http.StatusOK || !strings.Contains(body, holder) {
			t.Errorf("the send to %s answered %d %s, want it delivered to %s\n%s", row.role, status, body, holder, hub.logs)
		}
		if row.service {
			lane := contracts.LegacyAgentSubject(holder)
			testwait.Until(t, "the listener to bring the holder its mail from the role service", func() (uint64, bool) {
				info, err := js.StreamInfo(bus.Stream, &natsgo.StreamInfoRequest{SubjectsFilter: lane})
				if err != nil {
					t.Fatal(err)
				}
				return info.State.Subjects[lane], info.State.Subjects[lane] > 0
			})
		}
	}
	last := func(stream string) uint64 {
		info, err := js.StreamInfo(stream)
		if err != nil {
			t.Fatal(err)
		}
		return info.State.LastSeq
	}
	before, outcomes := last(bus.Stream), last("KV_"+bus.RoleOutcomesBucket)
	handed := hub.roleService(t).send(t, passOf(t, passSession(sidesOther, "INFRA"), passEnvelope(sidesRole, "agent", sidesOther, "handed-over", "to the wrong side")))
	if handed.status != http.StatusServiceUnavailable || !strings.Contains(handed.body, notSentPrefix) || !strings.Contains(handed.body, "is served by the role service, not by this listener") {
		t.Errorf("a hand-over of a role of the service was answered %d %s, want \"try again\"", handed.status, handed.body)
	}
	if last(bus.Stream) != before || last("KV_"+bus.RoleOutcomesBucket) != outcomes {
		t.Error("a hand-over of a role of the service was stored, or went back to the service")
	}
	names, err := testnats.ServerAt(hub.URL()).Connz()
	if err != nil {
		t.Fatal(err)
	}
	want, named := "role-rules=2 role-keys=yes", 0
	for _, connection := range names.Conns {
		if strings.HasPrefix(connection.Name, "envoy-listener ") && !strings.HasPrefix(connection.Name, "envoy-listener-lease") {
			named++
			if !strings.Contains(connection.Name, want) {
				t.Errorf("the hub lists the listener's connection as %q, want it to say %q", connection.Name, want)
			}
		}
	}
	if named != 1 {
		t.Errorf("the hub lists %d main connections of the listener, want one", named)
	}
	_, metrics := callListener(t, listener.port, http.MethodGet, "/metrics", "")
	for _, line := range []string{
		fmt.Sprintf(`envoy_listener_role_group_number{group=%q,side="listener"} 1`, bus.RoleGroupSmall),
		fmt.Sprintf(`envoy_listener_role_group_number{group=%q,side="service"} 1`, bus.RoleGroupRest),
		fmt.Sprintf(`envoy_listener_role_group_store{group=%q,store=%q,said="good"} 1`, bus.RoleGroupRest, bus.RoleGroupsCopyBucket),
	} {
		if !strings.Contains(metrics, line+"\n") {
			t.Errorf("/metrics lacks %q:\n%s", line, strings.Join(logLines(metrics, "envoy_listener_role_group"), ""))
		}
	}
}

func TestAListenerProcessWithoutTheRightToReadWhoServesARoleEndsAtItsStart(t *testing.T) {
	t.Parallel()
	const entry, machine = "dispatch/sides-earlier/*", "sides-earlier"
	hub := startSidesHub(t, onListener(sidesSmall), onListener(), entry)
	listener := hub.listener(t, entry, machine, bus.NoSessionConsumerGrantEnvVar+"=true")
	listener.WaitExit(t, "its start without the right to read the groups")
	output := listener.Output.String()
	if listener.Cmd.ProcessState.ExitCode() != 1 || !strings.Contains(output, "listener may not read who serves a role: its auth service does not grant it") {
		t.Errorf("the listener ended with %d and said:\n%s", listener.Cmd.ProcessState.ExitCode(), output)
	}
	if strings.Contains(output, `"msg":"envoy-listener /v1 open"`) {
		t.Error("the listener opened its routes before it ended")
	}
	if strings.Contains(output, "envoy-listener webhooks open") {
		t.Error("the listener took webhooks before it ended")
	}
}

func TestAListenerProcessOnAHubWithoutTheStoresFollowsThemOnceTheyAreThere(t *testing.T) {
	t.Parallel()
	const entry, machine = "listener/sides-later/*", "sides-later"
	hub := &sidesHub{passHub: startPassHub(t, entry, passRoleService, passRoleStorage), logs: &logtest.Buffer{}}
	hub.admin = hub.Admin(t)
	if err := bustest.Provision(hub.admin, 1); err != nil {
		t.Fatalf("provision the hub's buckets: %v", err)
	}
	listener := hub.listener(t, entry, machine)
	listener.waitHealthy(t)
	claimRoleThrough(t, listener, sidesSmall)
	if !hub.written(t, bus.RoleClaimBucket, sidesSmall) {
		t.Error("on a hub without a role service a claim is not the listener's own")
	}
	cluster := &testnats.Cluster{Servers: []*testnats.Server{testnats.ServerAt(hub.URL())}}
	rolestoretest.ProvisionMissing(t, cluster, hub.admin)
	rolestoretest.Private(t, hub.admin)
	rolestoretest.Serve(t, hub.admin, onListener(sidesSmall), onService())
	hub.serveRoles(t)
	testwait.Eventually(t, "the listener to follow the stores that were made after its start", func() bool {
		_, metrics := callListener(t, listener.port, http.MethodGet, "/metrics", "")
		return strings.Contains(metrics, fmt.Sprintf(`envoy_listener_role_group_number{group=%q,side="service"} 1`, bus.RoleGroupRest))
	})
	claimRoleThrough(t, listener, sidesRole)
	if hub.written(t, bus.RoleClaimBucket, sidesRole) || !hub.written(t, bus.RoleLeasesBucket, sidesRole) {
		t.Errorf("a claim after the stores were made lies at the listener: %t, at the service: %t", hub.written(t, bus.RoleClaimBucket, sidesRole), hub.written(t, bus.RoleLeasesBucket, sidesRole))
	}
}
