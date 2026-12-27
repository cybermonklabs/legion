package aws_test

import (
	"encoding/json"
	"flag"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"

	envoyaws "github.com/sjawhar/envoy/infra/aws"
	"github.com/sjawhar/envoy/infra/internal/pulumitest"
)

var update = flag.Bool("update", false, "write testdata/aws-unchanged from this tree's render")

func renderedHub(t *testing.T, args *envoyaws.NatsServiceArgs) map[string]string {
	t.Helper()
	_, children := runNats(t, args)
	return renderOf(t, children)
}

func renderedListener(t *testing.T, args *envoyaws.WebhookListenerArgs) map[string]string {
	t.Helper()
	return renderOf(t, runListenerWithRandom(t, args))
}

func renderedDispatch(t *testing.T, args *envoyaws.DispatchArgs) map[string]string {
	t.Helper()
	children, err := runDefaultDispatch(t, args)
	require.NoError(t, err)
	return renderOf(t, children)
}

func renderedBroker(t *testing.T, args *envoyaws.SecretsBrokerArgs) map[string]string {
	t.Helper()
	children, err := runDefaultBroker(t, args)
	require.NoError(t, err)
	return renderOf(t, children)
}

func renderOf(t *testing.T, children map[string]pulumitest.Registration) map[string]string {
	t.Helper()
	sorted := func(urns []string) []string { return slices.Sorted(slices.Values(urns)) }
	render := map[string]string{}
	for name, c := range children {
		text, err := json.Marshal(map[string]any{
			"type": c.Type, "inputs": c.Inputs.Mappable(), "parent": c.RPC.GetParent(), "dependencies": sorted(c.RPC.GetDependencies()),
			"protect": c.RPC.GetProtect(), "retainOnDelete": c.RPC.GetRetainOnDelete(), "ignoreChanges": c.RPC.GetIgnoreChanges(),
			"replaceOnChanges": c.RPC.GetReplaceOnChanges(), "deleteBeforeReplace": c.RPC.GetDeleteBeforeReplace(), "aliases": len(c.RPC.GetAliases()),
			"create": c.RPC.GetCustomTimeouts().GetCreate(), "update": c.RPC.GetCustomTimeouts().GetUpdate(), "delete": c.RPC.GetCustomTimeouts().GetDelete(),
		})
		require.NoError(t, err)
		render[name] = string(text)
	}
	return render
}

func renderDifferences(want, got map[string]string) []string {
	var differences []string
	for _, name := range slices.Sorted(maps.Keys(want)) {
		if text, ok := got[name]; !ok {
			differences = append(differences, name+" is gone")
		} else if text != want[name] {
			differences = append(differences, fmt.Sprintf("%s is\n%s\nwant\n%s", name, text, want[name]))
		}
	}
	for _, name := range slices.Sorted(maps.Keys(got)) {
		if _, ok := want[name]; !ok {
			differences = append(differences, name+" is new")
		}
	}
	return differences
}

func readRender(t *testing.T, golden string) map[string]string {
	t.Helper()
	render := map[string]string{}
	for line := range strings.Lines(readGolden(t, filepath.Join("aws-unchanged", golden+".tsv"))) {
		name, text, ok := strings.Cut(strings.TrimSuffix(line, "\n"), "\t")
		require.True(t, ok, line)
		render[name] = text
	}
	return render
}

func TestAWSUnchangedWithoutTheNewInputs(t *testing.T) {
	for golden, render := range map[string]func(t *testing.T) map[string]string{
		"nats-service":             func(t *testing.T) map[string]string { return renderedHub(t, exampleArgs()) },
		"nats-service-minimal":     func(t *testing.T) map[string]string { return renderedHub(t, minimalNatsArgs()) },
		"webhook-listener":         func(t *testing.T) map[string]string { return renderedListener(t, exampleListenerArgs()) },
		"webhook-listener-minimal": func(t *testing.T) map[string]string { return renderedListener(t, minimalListenerArgs()) },
		"dispatch":                 func(t *testing.T) map[string]string { return renderedDispatch(t, listenerDispatchArgs()) },
		"dispatch-minimal":         func(t *testing.T) map[string]string { return renderedDispatch(t, minimalDispatchArgs()) },
		"secrets-broker":           func(t *testing.T) map[string]string { return renderedBroker(t, certificateBrokerArgs()) },
		"secrets-broker-minimal":   func(t *testing.T) map[string]string { return renderedBroker(t, minimalBrokerArgs()) },
	} {
		t.Run(golden, func(t *testing.T) {
			got := render(t)
			if *update {
				var text strings.Builder
				for _, name := range slices.Sorted(maps.Keys(got)) {
					text.WriteString(name + "\t" + got[name] + "\n")
				}
				dir := filepath.Join("testdata", "aws-unchanged")
				require.NoError(t, os.MkdirAll(dir, 0o755))
				require.NoError(t, os.WriteFile(filepath.Join(dir, golden+".tsv"), []byte(text.String()), 0o644))
				return
			}
			if differences := renderDifferences(readRender(t, golden), got); len(differences) > 0 {
				t.Fatalf("a stack with none of the new inputs renders otherwise than testdata/aws-unchanged/%s.tsv (after an intended change, go test -run '^TestAWSUnchangedWithoutTheNewInputs$' ./aws/ -update writes it, from packages/envoy/infra):\n%s",
					golden, strings.Join(differences, "\n\n"))
			}
		})
	}
}

func TestOneNewInputChangesTheAWSRender(t *testing.T) {
	bucketsUser := exampleArgs()
	bucketsUser.BucketsNkey = keyAuth
	throughCallout := throughTheAuthService(exampleListenerArgs(), exampleWebhookEntry)
	dispatchToken := listenerDispatchArgs()
	dispatchToken.NatsAudience = "envoy-nats"
	authService := natsBrokerArgs()
	for golden, row := range map[string]struct {
		got  map[string]string
		want []string
	}{
		"nats-service":           {renderedHub(t, bucketsUser), []string{"example-nats-service is\n", "example-nats-task is\n"}},
		"webhook-listener":       {renderedListener(t, throughCallout), []string{"example-listener-task is\n", "example-listener-task-sts-identity-token is new"}},
		"dispatch":               {renderedDispatch(t, dispatchToken), []string{"dispatch-task is\n", "dispatch-task-sts-identity-token is new"}},
		"secrets-broker-minimal": {renderedBroker(t, authService), []string{"agent-secrets-broker-task is\n"}},
	} {
		differences := strings.Join(renderDifferences(readRender(t, golden), row.got), "\n")
		for _, want := range row.want {
			require.Contains(t, differences, want, golden)
		}
	}
}
