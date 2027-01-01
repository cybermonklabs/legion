package main

import (
	"debug/elf"
	"debug/gosym"
	"strings"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/cmdtest"
	"github.com/stretchr/testify/require"
)

func TestTheBuiltReceiverLinksOnlyItsCloudsAndWebhookDependencies(t *testing.T) {
	t.Parallel()
	binary, err := elf.Open(cmdtest.Build(t, name))
	require.NoError(t, err)
	defer binary.Close()
	pcln, text := binary.Section(".gopclntab"), binary.Section(".text")
	require.NotNil(t, pcln)
	require.NotNil(t, text)
	data, err := pcln.Data()
	require.NoError(t, err)
	table, err := gosym.NewTable(nil, gosym.NewLineTable(data, text.Addr))
	require.NoError(t, err)
	packages := make(map[string]bool)
	for _, function := range table.Funcs {
		packages[function.PackageName()] = true
		if strings.HasPrefix(function.Name, "github.com/nats-io/nats.go.") &&
			(strings.HasSuffix(function.Name, ".Connect") || strings.HasSuffix(function.Name, ".connect")) {
			t.Errorf("receiver binary links NATS connection code %s", function.Name)
		}
	}
	for _, required := range []string{
		"main",
		"github.com/cybermonklabs/legion/packages/envoy/internal/intake/receiver",
		"cloud.google.com/go/pubsub/v2/apiv1",
		"github.com/aws/aws-sdk-go-v2/service/sqs",
	} {
		require.True(t, packages[required], "receiver binary is missing linked functions from %s", required)
	}
	for _, forbidden := range []string{
		"github.com/cybermonklabs/legion/packages/envoy/internal/cistore",
		"github.com/cybermonklabs/legion/packages/envoy/internal/bus",
		"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch",
		"github.com/cybermonklabs/legion/packages/envoy/dispatchwire",
		"github.com/cybermonklabs/legion/packages/envoy/internal/githubapp",
		"github.com/google/go-github",
		"github.com/shurcooL/githubv4",
	} {
		for path := range packages {
			if path == forbidden || strings.HasPrefix(path, forbidden+"/") {
				t.Errorf("receiver binary links functions from %s", path)
			}
		}
	}
}
