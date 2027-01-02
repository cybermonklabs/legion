package core_test

import (
	"crypto/sha256"
	"encoding/hex"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/nats-io/nats-server/v2/conf"
	natsserver "github.com/nats-io/nats-server/v2/server"
	"github.com/stretchr/testify/require"

	"github.com/cybermonklabs/legion/packages/envoy/infra/core"
	"github.com/cybermonklabs/legion/packages/envoy/natslayout"
)

func parsedHubOptions(t *testing.T, text string) *natsserver.Options {
	t.Helper()
	path := filepath.Join(t.TempDir(), "nats.conf")
	require.NoError(t, os.WriteFile(path, []byte(text), 0o600))
	opts, err := natsserver.ProcessConfigFile(path)
	require.NoError(t, err)
	opts.NoSigs = true
	server, err := natsserver.NewServer(opts)
	require.NoError(t, err)
	server.Shutdown()
	return opts
}

func TestCalloutTimeoutIsReloadableWithoutPodRoll(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name     string
		a        core.Authorization
		baseline string
	}{
		{"public", withCallout(), "authorization-callout-before-timeout.golden"},
		{"private", privateOnly(), "authorization-callout-private-before-timeout.golden"},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			header := hubHeader
			if row.name == "private" {
				header = []string{"Rendered by envoy-infra from placeholder inputs.", "Public keys only."}
			}
			before := golden(t, row.baseline)
			text, err := row.a.Render(header)
			require.NoError(t, err)
			require.NotContains(t, text, "write_deadline")
			require.NotContains(t, text, "write_timeout")
			parsed, err := conf.Parse(text)
			require.NoError(t, err)
			authorization, ok := parsed["authorization"].(map[string]any)
			require.True(t, ok, "the render declares no authorization block")
			require.Equal(t, int64(2), authorization["timeout"], "the render writes the authorization timeout, which nats-server would otherwise take as its default of 2 s")
			require.Contains(t, text, "  timeout: 2\n")
			require.Equal(t, before, strings.Replace(text, "  timeout: 2\n", "", 1))
			require.NotContains(t, row.a.CalloutLines(), "timeout")
			blockStart := strings.Index(before, "  auth_callout {\n")
			require.GreaterOrEqual(t, blockStart, 0)
			blockEnd := strings.Index(before[blockStart:], "  }\n") + blockStart + len("  }\n")
			tailStart := strings.Index(before, "# a replica of the auth service")
			require.Positive(t, tailStart)
			baselineLines := before[blockStart:blockEnd] + before[tailStart:]
			require.Equal(t, baselineLines, row.a.CalloutLines())
			annotations, err := core.PodTemplateAnnotations(row.a)
			require.NoError(t, err)
			sum := sha256.Sum256([]byte(baselineLines))
			require.Equal(t, hex.EncodeToString(sum[:]), annotations[core.AuthCalloutAnnotation])
		})
	}
	without, err := hubShaped().Render(hubHeader)
	require.NoError(t, err)
	require.NotContains(t, without, "timeout")
	require.Equal(t, golden(t, "authorization-no-callout-before-timeout.golden"), without)
}

func TestStepAnnotationDoesNotChangeANoneRender(t *testing.T) {
	t.Parallel()
	a := withCallout()
	before := golden(t, "authorization-callout-before-timeout.golden")
	deny, err := core.DenyRenderDigestOf([]byte(before))
	require.NoError(t, err)
	blockStart := strings.Index(before, "  auth_callout {\n")
	blockEnd := strings.Index(before[blockStart:], "  }\n") + blockStart + len("  }\n")
	tailStart := strings.Index(before, "# a replica of the auth service")
	sum := sha256.Sum256([]byte(before[blockStart:blockEnd] + before[tailStart:]))
	annotations, err := core.PodTemplateAnnotations(a)
	require.NoError(t, err)
	require.Equal(t, map[string]string{
		core.DenyRenderAnnotation:  deny,
		core.AuthCalloutAnnotation: hex.EncodeToString(sum[:]),
		core.NoAuthUserAnnotation:  "UAZUULVPMGDGSEXFS26DBYEAMLBGWFX6HKOCQGIWTDBZARXTK3VRF5W5",
	}, annotations)
	for _, step := range layoutSteps {
		a := defaultRenderInput(t)
		a.Layout, a.StaticPublishDeny = step, fanoutDenies
		annotations, err := core.PodTemplateAnnotations(a)
		require.NoError(t, err)
		require.Equal(t, string(step), annotations[natslayout.StepAnnotation])
	}
}

func TestRenderedHubKeepsTenThousandClosedClients(t *testing.T) {
	t.Parallel()
	for _, step := range append([]natslayout.Step{natslayout.StepNone}, layoutSteps...) {
		for _, held := range []bool{false, true} {
			a := kindedRenderInput(t)
			a.Layout, a.Held, a.StaticPublishDeny = step, held, fanoutDenies
			text, err := a.Render(hubHeader)
			require.NoError(t, err)
			require.Equal(t, 10000, parsedHubOptions(t, text).MaxClosedClients, "step %q held %v", step, held)
			if step == natslayout.StepNone {
				a.Callout = nil
				text, err := a.Render(hubHeader)
				require.NoError(t, err)
				require.Equal(t, 10000, parsedHubOptions(t, text).MaxClosedClients, "no callout held %v", held)
			}
		}
	}
}
