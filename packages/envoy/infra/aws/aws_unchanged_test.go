package aws_test

import (
	"bytes"
	"encoding/json"
	"flag"
	"os"
	"path/filepath"
	"slices"
	"testing"

	"github.com/stretchr/testify/require"

	envoyaws "github.com/sjawhar/envoy/infra/aws"
	"github.com/sjawhar/envoy/infra/internal/pulumitest"
)

var updateUnchanged = flag.Bool("update", false, "rewrite testdata/aws-unchanged from the components' render")

type unchangedResource struct {
	Type                    string         `json:"type"`
	Parent                  string         `json:"parent,omitempty"`
	Dependencies            []string       `json:"dependencies,omitempty"`
	Protect                 bool           `json:"protect,omitempty"`
	RetainOnDelete          bool           `json:"retainOnDelete,omitempty"`
	DeleteBeforeReplace     bool           `json:"deleteBeforeReplace,omitempty"`
	IgnoreChanges           []string       `json:"ignoreChanges,omitempty"`
	ReplaceOnChanges        []string       `json:"replaceOnChanges,omitempty"`
	AdditionalSecretOutputs []string       `json:"additionalSecretOutputs,omitempty"`
	Aliases                 int            `json:"aliases,omitempty"`
	CreateTimeout           string         `json:"createTimeout,omitempty"`
	UpdateTimeout           string         `json:"updateTimeout,omitempty"`
	DeleteTimeout           string         `json:"deleteTimeout,omitempty"`
	Inputs                  map[string]any `json:"inputs"`
}

func unchangedRender(t *testing.T, children map[string]pulumitest.Registration) []byte {
	t.Helper()
	resources := map[string]unchangedResource{}
	for name, c := range children {
		timeouts := c.RPC.GetCustomTimeouts()
		resources[name] = unchangedResource{
			Type: c.Type, Parent: c.RPC.GetParent(), Dependencies: slices.Sorted(slices.Values(c.RPC.GetDependencies())),
			Protect: c.RPC.GetProtect(), RetainOnDelete: c.RPC.GetRetainOnDelete(), DeleteBeforeReplace: c.RPC.GetDeleteBeforeReplace(),
			IgnoreChanges: c.RPC.GetIgnoreChanges(), ReplaceOnChanges: c.RPC.GetReplaceOnChanges(),
			AdditionalSecretOutputs: c.RPC.GetAdditionalSecretOutputs(), Aliases: len(c.RPC.GetAliases()),
			CreateTimeout: timeouts.GetCreate(), UpdateTimeout: timeouts.GetUpdate(), DeleteTimeout: timeouts.GetDelete(),
			Inputs: c.Inputs.Mappable(),
		}
	}
	var text bytes.Buffer
	encoder := json.NewEncoder(&text)
	encoder.SetEscapeHTML(false)
	encoder.SetIndent("", "  ")
	require.NoError(t, encoder.Encode(resources))
	return text.Bytes()
}

func TestAWSStacksRenderAsBefore(t *testing.T) {
	hub := func(args *envoyaws.NatsServiceArgs) func(*testing.T) map[string]pulumitest.Registration {
		return func(t *testing.T) map[string]pulumitest.Registration {
			_, children := runNats(t, args)
			return children
		}
	}
	listener := func(args *envoyaws.WebhookListenerArgs) func(*testing.T) map[string]pulumitest.Registration {
		return func(t *testing.T) map[string]pulumitest.Registration { return runListenerWithRandom(t, args) }
	}
	dispatch := func(args *envoyaws.DispatchArgs) func(*testing.T) map[string]pulumitest.Registration {
		return func(t *testing.T) map[string]pulumitest.Registration {
			children, err := runDefaultDispatch(t, args)
			require.NoError(t, err)
			return children
		}
	}
	broker := func(args *envoyaws.SecretsBrokerArgs) func(*testing.T) map[string]pulumitest.Registration {
		return func(t *testing.T) map[string]pulumitest.Registration {
			children, err := runDefaultBroker(t, args)
			require.NoError(t, err)
			return children
		}
	}
	for stack, children := range map[string]func(*testing.T) map[string]pulumitest.Registration{
		"nats-service":             hub(exampleArgs()),
		"nats-service-minimal":     hub(minimalNatsArgs()),
		"nats-service-clustered":   hub(clusterNatsArgs()),
		"webhook-listener":         listener(exampleListenerArgs()),
		"webhook-listener-minimal": listener(minimalListenerArgs()),
		"dispatch":                 dispatch(listenerDispatchArgs()),
		"dispatch-minimal":         dispatch(minimalDispatchArgs()),
		"secrets-broker":           broker(certificateBrokerArgs()),
		"secrets-broker-minimal":   broker(minimalBrokerArgs()),
	} {
		t.Run(stack, func(t *testing.T) {
			render := unchangedRender(t, children(t))
			golden := filepath.Join("aws-unchanged", stack+".golden")
			if *updateUnchanged {
				path := filepath.Join("testdata", golden)
				require.NoError(t, os.MkdirAll(filepath.Dir(path), 0o755))
				require.NoError(t, os.WriteFile(path, render, 0o644))
				return
			}
			var want, got map[string]any
			require.NoError(t, json.Unmarshal([]byte(readGolden(t, golden)), &want))
			require.NoError(t, json.Unmarshal(render, &got))
			require.Equal(t, want, got, "an existing stack changes: if it should, run go test -run '^TestAWSStacksRenderAsBefore$' ./aws/ -update in packages/envoy/infra")
		})
	}
}
