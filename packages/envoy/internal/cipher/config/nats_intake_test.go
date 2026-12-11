package config

import (
	"fmt"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/natscred"
)

func TestParseNATSServicesReadsTheIntakeKinds(t *testing.T) {
	for _, kind := range []NATSServiceKind{NATSIntakeReceiver, NATSIntakeProcessor} {
		t.Run(string(kind), func(t *testing.T) {
			account := "system:serviceaccount:example-ns:" + string(kind)
			raw := string(kind) + "/-/*=" + account
			entries, err := ParseNATSServices(raw, noIssuers)
			require.NoError(t, err)
			require.Equal(t, []NATSService{{Kind: kind, Account: inCluster(account), AllProjects: true, Text: raw}}, entries)
			require.Equal(t, string(kind)+"/"+account, entries[0].Name())
			require.Equal(t, natscred.ServiceUser, entries[0].User())
		})
	}
}

func TestParseNATSServicesRefusesAnIntakeEntryWithAMachineIDOrANarrowerScope(t *testing.T) {
	for _, kind := range []string{"intake-receiver", "intake-processor"} {
		for _, head := range []string{kind + "/host-a/*", kind + "/-/-", kind + "/-/ACME"} {
			raw := head + "=system:serviceaccount:example-ns:" + kind
			entries, err := ParseNATSServices(raw, noIssuers)
			require.ErrorContains(t, err, fmt.Sprintf("%q", raw))
			require.Nil(t, entries, "ParseNATSServices(%q) read a refused entry", raw)
		}
	}
}

func TestAnIntakeReceiverServiceTakesNoMachineAndAllProjects(t *testing.T) {
	t.Parallel()
	const account = "system:serviceaccount:example-ns:intake-receiver"
	services, err := ParseNATSServices("intake-receiver/-/*="+account, noIssuers)
	require.NoError(t, err)
	require.Len(t, services, 1)
	require.Equal(t, NATSIntakeReceiver, services[0].Kind)
	require.Empty(t, services[0].MachineID)
	require.True(t, services[0].AllProjects)
	for _, entry := range []string{"intake-receiver/machine/*=", "intake-receiver/-/-=", "intake-receiver/-/PROJ="} {
		_, err := ParseNATSServices(entry+account, noIssuers)
		require.ErrorContains(t, err, "BROKER_NATS_SERVICES")
	}
}
