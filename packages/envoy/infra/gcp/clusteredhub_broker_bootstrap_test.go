package gcp_test

import (
	"net/url"
	"os"
	"regexp"
	"strconv"
	"strings"
	"testing"

	"github.com/pulumi/pulumi/sdk/v3/go/property"
	"github.com/stretchr/testify/require"
	"gopkg.in/yaml.v3"
)

// Every output of a hub waits for the whole hub, its bucket Job included, and that Job signs in through the broker.
// So the broker's guide gives a broker that starts or changes in the hub's update the hub's address and pod labels as
// text made from the hub's inputs. With a hub's name, namespace and serviceName put into that text, it is what the
// hub's serviceUrl and podSelector hold, the labels are those that the hub's NetworkPolicy guards, and the hub admits
// the broker's namespace, listed in clientNamespaces, on the port that the address names.
func TestTheBrokersGuideGivesTheHubsAddressFromItsInputs(t *testing.T) {
	t.Parallel()
	guide, err := os.ReadFile("../docs/gcp-secrets-broker.md")
	require.NoError(t, err)
	block := regexp.MustCompile("(?s)\n#### A broker and a hub in one update\n.*?```yaml\n(.*?)```").FindSubmatch(guide)
	require.NotNil(t, block, "docs/gcp-secrets-broker.md has no yaml block in \"A broker and a hub in one update\"")
	const name, namespace, serviceName, brokerNamespace = "other-nats", "other-namespace", "other-service", "example-broker"
	text := strings.NewReplacer("<name>", name, "<namespace>", namespace, "<serviceName>", serviceName).Replace(string(block[1]))
	require.NotContains(t, text, "<", "the block names no input but name, namespace and serviceName")
	var given struct {
		NATS struct {
			URLs []string `yaml:"urls"`
		} `yaml:"nats"`
		EgressPeers []struct {
			Peer struct {
				Namespace string            `yaml:"namespace"`
				PodLabels map[string]string `yaml:"podLabels"`
			} `yaml:"peer"`
			Ports []int `yaml:"ports"`
		} `yaml:"egressPeers"`
	}
	require.NoError(t, yaml.Unmarshal([]byte(text), &given))
	require.Len(t, given.NATS.URLs, 1)
	require.Len(t, given.EgressPeers, 1)
	peer := given.EgressPeers[0]

	in := clusteredBucketInputs()
	in["name"], in["namespace"], in["serviceName"] = property.New(name), property.New(namespace), property.New(serviceName)
	in["clientNamespaces"] = stringArray("dispatch", brokerNamespace)
	m, resp, err := constructClustered(t, in, false)
	require.NoError(t, err)
	require.Equal(t, resp.State.Get("serviceUrl").AsString(), given.NATS.URLs[0])
	selector := map[string]any{}
	for key, value := range resp.State.Get("podSelector").AsMap().All {
		selector[key] = value.AsString()
	}
	labels := map[string]any{}
	for key, value := range peer.Peer.PodLabels {
		labels[key] = value
	}
	require.Equal(t, selector, labels)
	require.Equal(t, namespace, peer.Peer.Namespace)

	address, err := url.Parse(given.NATS.URLs[0])
	require.NoError(t, err)
	port, err := strconv.Atoi(address.Port())
	require.NoError(t, err)
	require.Equal(t, []int{port}, peer.Ports)

	spec := normalizedProperty(m.Named(t, networkPolicyType, name).Inputs["spec"]).(map[string]any)
	require.Equal(t, selector, spec["podSelector"].(map[string]any)["matchLabels"], "the labels are those of the hub's servers")
	admitted := false
	for _, rule := range spec["ingress"].([]any) {
		r := rule.(map[string]any)
		ports, _ := r["ports"].([]any)
		from, _ := r["from"].([]any)
		if len(ports) != 1 || ports[0].(map[string]any)["port"] != float64(port) {
			continue
		}
		for _, source := range from {
			match, _ := source.(map[string]any)["namespaceSelector"].(map[string]any)
			if match != nil && match["matchLabels"].(map[string]any)["kubernetes.io/metadata.name"] == brokerNamespace {
				admitted = true
			}
		}
	}
	require.True(t, admitted, "the hub admits the broker's namespace on %d", port)
}
