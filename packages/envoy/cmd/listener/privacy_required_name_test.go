package main

import (
	"os"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/ciphertoken/ciphertokentest"
	"github.com/sjawhar/envoy/internal/cmdtest"
	"github.com/sjawhar/envoy/internal/listenertest"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/testnatscallout"
)

func TestEveryConnectionOfTheListenersProgramSaysThatItJudgesEveryCaller(t *testing.T) {
	t.Parallel()
	binary := cmdtest.Build(t, "envoy-listener")
	serves := func(env ...string) func(t *testing.T, server *testnats.Server, machine string) {
		return func(t *testing.T, server *testnats.Server, machine string) {
			startListenerProcessAsIs(t, binary, server.URL(), machine, append(env, "ENVOY_INSTANCE_ID="+machine)...).waitHealthy(t)
		}
	}
	for _, row := range []struct {
		mode, machine string
		start         func(t *testing.T, server *testnats.Server, machine string)
		want          []string
	}{
		{"shared", "named-shared", serves(),
			[]string{"envoy-listener named-shared", "envoy-listener-lease named-shared", "envoy-role-lane", "envoy-session-consumers"}},
		{"beside Dispatch", "named-beside", serves(bus.NoSessionConsumerGrantEnvVar + "=true"),
			[]string{"envoy-listener named-beside", "envoy-listener-lease named-beside", "envoy-role-lane", "envoy-session-consumers"}},
		{"on a host", "named-host", serves(bus.ListenerRoleEnvVar + "=" + bus.ListenerRoleHost),
			[]string{"envoy-listener named-host", "envoy-listener-lease named-host", "envoy-role-lane", "envoy-session-consumers"}},
		{"with a service token that it renews", "named-token", func(t *testing.T, server *testnats.Server, machine string) {
			const account = "system:serviceaccount:example-ns:example-listener"
			_, file := testnatscallout.ServiceToken(t, account, time.Now().Add(-45*time.Minute))
			later, _ := testnatscallout.ServiceToken(t, account, time.Now())
			serves(bus.ServiceTokenFileEnvVar+"="+file)(t, server, machine)
			if err := os.WriteFile(file, []byte(later), 0o600); err != nil {
				t.Fatalf("write the listener's later token: %v", err)
			}
			testwait.Eventually(t, "a try of the later token for each of the listener's four connections", func() bool {
				tried := map[string]bool{}
				for _, connection := range server.Connections(t) {
					if client, _, _ := strings.Cut(connection.Name, " "); strings.Contains(connection.Name, " probe") {
						tried[client] = true
					}
				}
				return len(tried) == 4
			})
		}, []string{"envoy-listener named-token", "envoy-listener probe named-token", "envoy-listener-lease named-token", "envoy-listener-lease probe named-token",
			"envoy-role-lane", "envoy-role-lane probe", "envoy-session-consumers", "envoy-session-consumers probe"}},
		{"edge", "named-edge", func(t *testing.T, server *testnats.Server, machine string) {
			startEdgeListenerProcess(t, binary, server.URL(), machine, edgeProject, ciphertokentest.NewStubBroker(t).Server.URL, edgeAccountToken,
				"ENVOY_INSTANCE_ID="+machine).waitHealthy(t)
		}, []string{"envoy-listener named-edge", "envoy-relay-sockets", "envoy-session-consumers"}},
		{"raise-holder-epochs", "named-raise", func(t *testing.T, server *testnats.Server, machine string) {
			if stdout, stderr, exit := runRaiseCommand(t, binary, []string{"NATS_URLS=" + server.URL(), "ENVOY_MACHINE_ID=" + machine}); exit != 0 {
				t.Fatalf("the command exited %d with %q and %q, want 0", exit, stdout, stderr)
			}
		}, []string{"envoy-raise-holder-epochs"}},
	} {
		t.Run(row.mode, func(t *testing.T) {
			t.Parallel()
			server, uri := testnats.Start(t)
			listenertest.Provision(t, uri, nil)
			setupPublishTestClientOn(t, uri)
			var others []uint64
			for _, connection := range server.Connections(t) {
				others = append(others, connection.Cid)
			}
			row.start(t, server, row.machine)
			var opened []string
			for _, connection := range server.Connections(t) {
				if slices.Contains(others, connection.Cid) {
					continue
				}
				client, judges := strings.CutSuffix(connection.Name, bus.PrivacyRequiredSuffix)
				if !judges {
					t.Errorf("the listener's program opened the connection %q, which does not end in %q", connection.Name, bus.PrivacyRequiredSuffix)
				}
				client, _, _ = strings.Cut(client, " legion@")
				opened = append(opened, client)
			}
			slices.Sort(opened)
			if opened = slices.Compact(opened); !slices.Equal(opened, row.want) {
				t.Errorf("UNKNOWN: the server took the listener's connections %q, want %q, so a connection is not in the check", opened, row.want)
			}
		})
	}
}
