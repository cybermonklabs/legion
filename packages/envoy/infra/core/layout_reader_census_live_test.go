package core_test

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/natscensus"
	"github.com/sjawhar/envoy/natscred"
	"github.com/sjawhar/envoy/natsgrant"
	"github.com/sjawhar/envoy/natslayout"
)

// The census reads each of the ten reader accounts on each of three servers started from the
// containment render with the fixture context-source rows, and finds no $JS.API.> import from $SYS
// in any, while JETSTREAM, which holds JetStream, lists that import: the server adds it to each
// account that holds JetStream or imports no $JS.API.INFO. A census waits out each request, so the
// read at start and the read after a reload are two tests.
func TestNoReaderAccountImportsTheSystemAPIRoute(t *testing.T) {
	t.Parallel()
	h, l := readerLayout(t)
	c := startRigCluster(t, h.text(t, l))
	h.startCallout(t, c.urls(), "held")
	requireNoReaderSystemAPIRoute(t, c, l)
}

// TestNoReaderAccountImportsTheSystemAPIRoute's census, after each server reloads its
// configuration.
func TestNoReaderAccountImportsTheSystemAPIRouteAfterAReload(t *testing.T) {
	t.Parallel()
	h, l := readerLayout(t)
	text := h.text(t, l)
	c := startRigCluster(t, text)
	h.startCallout(t, c.urls(), "held")
	for _, s := range c.servers {
		s.reload(t, text)
	}
	requireNoReaderSystemAPIRoute(t, c, l)
}

func readerLayout(t *testing.T) (*rigHub, natslayout.Layout) {
	t.Helper()
	h := newRigHub(t, natslayout.StepContainment)
	in, fixture := productionInputs(t, nil), contextInputs()
	in.ContextSourceServices, in.ContextSourceStreams = fixture.ContextSourceServices, fixture.ContextSourceStreams
	return h, h.layout(t, &in)
}

// readerAccounts are the containment cut's reader accounts, one for each of its ten store accounts.
var readerAccounts = []string{"READER_JETSTREAM", "READER_MAILBOXES", "READER_LEGACY", "READER_ROLECLAIMS", "READER_CISTATE",
	"READER_ROLELEASES", "READER_ROLESUCCESSION", "READER_PRESENCE", "READER_REDELIVERY", "READER_STORE"}

func requireNoReaderSystemAPIRoute(t *testing.T, c *rigCluster, l natslayout.Layout) {
	t.Helper()
	census, err := service(t, c.servers[0].url, natsgrant.KindOperator, natscred.HoldCensusUser, natsgrant.HoldCensusInbox)
	require.NoError(t, err)
	got := censusOf(t, census, c.names, accountNames(l))
	for _, server := range c.names {
		var readers []string
		jetStreamRouted := false
		for _, g := range got.Accounts {
			switch {
			case g.Server != server:
			case g.Account == natslayout.JetStreamAccount:
				jetStreamRouted = systemAPIRouted(t, g)
			case strings.HasPrefix(g.Account, "READER_"):
				readers = append(readers, g.Account)
				require.False(t, systemAPIRouted(t, g), "%s imports $JS.API.> from %s on %s", g.Account, natslayout.SystemAccount, server)
			}
		}
		require.ElementsMatch(t, readerAccounts, readers, "the reader accounts the census read on %s", server)
		require.True(t, jetStreamRouted, "the census read no $JS.API.> import from %s in %s on %s", natslayout.SystemAccount, natslayout.JetStreamAccount, server)
	}
}

func systemAPIRouted(t *testing.T, g natscensus.AccountGraph) bool {
	t.Helper()
	for _, raw := range g.Imports {
		var imp struct {
			Subject string `json:"subject"`
			Account string `json:"account"`
		}
		require.NoError(t, json.Unmarshal(raw, &imp))
		if imp.Account == natslayout.SystemAccount && imp.Subject == "$JS.API.>" {
			return true
		}
	}
	return false
}
