package main

import (
	"os/exec"
	"strconv"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/cmdtest"
	"github.com/sjawhar/envoy/internal/testport"
)

// listenerListening is the record the listener writes once it serves its port.
const listenerListening = `"msg":"envoy-listener listening"`

// ENVOY_CI_AGGREGATE_CHECKS names each repository's aggregate check as `<owner>/<name>=<check
// name>` entries parted by commas. A listener with the GitHub webhook route, started with a
// malformed entry, refuses its start before it serves, exiting 1 with a line that names the
// variable and the entry, so an operator fixes the value from that line alone: an entry with no =,
// one whose repository has no owner, one with no check after its =, and a second entry for one
// repository, compared without case. NATS refuses every connection, so nothing but a setting ends
// the start before it serves. The control is the same start with a well-formed value, which
// serves.
func TestAMalformedAggregateCheckEntryRefusesTheStart(t *testing.T) {
	t.Parallel()
	binary := cmdtest.Build(t, "envoy-listener")
	githubRoute := []string{
		"ENVOY_WEBHOOKS=github",
		"ENVOY_GITHUB_WEBHOOK_SECRET=" + webhookTestSecret,
		"ENVOY_VERDICT_APP_ID=1",
	}
	for i, row := range []struct {
		name, value, entry string
	}{
		{name: "an entry with no =", value: "cybermonklabs/legion", entry: "cybermonklabs/legion"},
		{name: "a repository with no owner", value: "/legion=ci-ok", entry: "/legion=ci-ok"},
		{name: "an entry with no check", value: "acme/widgets=ci-ok, cybermonklabs/legion=", entry: "cybermonklabs/legion="},
		{name: "one repository twice", value: "acme/widgets=ci-ok,ACME/Widgets=build", entry: "ACME/Widgets=build"},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			cmd := exec.Command(binary)
			cmd.Env = append([]string{
				"PORT=0",
				"ENVOY_LISTEN_HOST=127.0.0.1",
				"ENVOY_MACHINE_ID=aggregate-checks-refused-" + strconv.Itoa(i),
				"NATS_URLS=nats://" + testport.Refused(t),
				"ENVOY_API_TOKEN=" + listenerTestToken,
				"ENVOY_CI_AGGREGATE_CHECKS=" + row.value,
			}, githubRoute...)
			process := refusedStart(t, cmd)
			output := process.Output.String()
			if !strings.Contains(output, "ENVOY_CI_AGGREGATE_CHECKS: entry "+strconv.Quote(row.entry)) {
				t.Fatalf("the refused start's output does not name ENVOY_CI_AGGREGATE_CHECKS and the entry %q:\n%s", row.entry, output)
			}
		})
	}
	t.Run("control: a well-formed value", func(t *testing.T) {
		t.Parallel()
		listener := startListenerProcessAsIs(t, binary, "nats://"+testport.Refused(t), "aggregate-checks-control",
			append([]string{"ENVOY_CI_AGGREGATE_CHECKS= cybermonklabs/legion=ci-ok , acme/widgets=build"}, githubRoute...)...)
		listener.WaitForOutput(t, `"aggregate_checks":"cybermonklabs/legion=ci-ok,acme/widgets=build"`)
		listener.WaitForOutput(t, listenerListening)
	})
}
