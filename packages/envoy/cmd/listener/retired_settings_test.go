package main

import (
	"os/exec"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/ciphertoken/ciphertokentest"
	"github.com/sjawhar/envoy/internal/cmdtest"
	"github.com/sjawhar/envoy/internal/listener/callers"
	"github.com/sjawhar/envoy/internal/testport"
)

func TestTheListenerRefusesToStartWithASettingOfARetiredKindOfListener(t *testing.T) {
	t.Parallel()
	binary := cmdtest.Build(t, "envoy-listener")
	for name, value := range map[string]string{"ENVOY_EDGE_PROJECTS": "EXAMPLE", "ENVOY_LISTENER_ROLE": "host"} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			alone := func(value string) func(string) string {
				return func(asked string) string {
					if asked != name {
						return ""
					}
					return value
				}
			}
			if err := refuseRetiredSettings(alone("")); err != nil {
				t.Fatalf("control: %s set to nothing = %v, want it taken", name, err)
			}
			if err := refuseRetiredSettings(alone(value)); err == nil || !strings.Contains(err.Error(), name+" is set") {
				t.Fatalf("%s=%s = %v, want a refusal that names it", name, value, err)
			}

			cmd := exec.Command(binary)
			cmd.Env = []string{
				"ENVOY_MACHINE_ID=retired-setting",
				"NATS_URLS=nats://" + testport.Refused(t),
				"ENVOY_API_TOKEN=" + listenerTestToken,
				name + "=" + value,
			}
			if output := refusedStart(t, cmd).Output.String(); !strings.Contains(output, name+" is set, and this release has no listener of that kind") {
				t.Errorf("the listener did not refuse its start naming %s:\n%s", name, output)
			}
		})
	}
}

func TestTheListenerBesideDispatchRefusesToStartWithABroker(t *testing.T) {
	t.Parallel()
	binary := cmdtest.Build(t, "envoy-listener")
	besideDispatch := []string{bus.NoSessionConsumerGrantEnvVar + "=true"}
	broker := brokerProcessEnv(t, ciphertokentest.NewStubBroker(t))
	started := func(settings []string) *exec.Cmd {
		cmd := exec.Command(binary)
		cmd.Env = append([]string{
			"PORT=0",
			"ENVOY_LISTEN_HOST=127.0.0.1",
			"ENVOY_MACHINE_ID=beside-dispatch-broker",
			"NATS_URLS=nats://" + testport.Refused(t),
			"ENVOY_API_TOKEN=" + listenerTestToken,
		}, settings...)
		return cmd
	}
	for name, alone := range map[string][]string{"beside Dispatch": besideDispatch, "with a broker": broker} {
		cmdtest.Start(t, "the listener "+name, started(alone)).WaitForOutput(t, "envoy-listener listening")
	}

	const refusal = bus.NoSessionConsumerGrantEnvVar + "=true with " + callers.EnvBrokerURL + " set: the listener holds no broker token"
	if output := refusedStart(t, started(slices.Concat(besideDispatch, broker))).Output.String(); !strings.Contains(output, refusal) {
		t.Errorf("the listener did not refuse its start with %q:\n%s", refusal, output)
	}
}
