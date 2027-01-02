package main

import (
	"os/exec"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/cmdtest"
	"github.com/sjawhar/envoy/internal/testport"
)

func TestTheListenerRefusesToStartWithASettingOfARetiredKindOfListener(t *testing.T) {
	t.Parallel()
	binary := cmdtest.Build(t, "envoy-listener")
	for name, value := range map[string]string{"ENVOY_EDGE_PROJECTS": "EXAMPLE", "ENVOY_LISTENER_ROLE": "host"} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			lookup := func(value string) func(string) (string, bool) {
				return func(asked string) (string, bool) { return value, asked == name }
			}
			if err := refuseRetiredSettings(lookup("")); err != nil {
				t.Fatalf("control: %s set to nothing = %v, want it taken", name, err)
			}
			if err := refuseRetiredSettings(lookup(value)); err == nil || !strings.Contains(err.Error(), name+" is set") {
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
