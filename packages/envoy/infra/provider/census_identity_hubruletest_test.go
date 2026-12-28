//go:build hubruletest

package provider_test

import (
	"testing"

	p "github.com/pulumi/pulumi-go-provider"
	"github.com/stretchr/testify/require"
)

func TestCensusGateRefusesContradictoryNoUserIdentity(t *testing.T) {
	server := censusServer(t)
	for _, row := range []struct {
		name, state, authorized, reason string
		read                            bool
	}{
		{"anonymous open", "open", "", "", true},
		{"authorized open misclassified as no-user", "open", "daemon/real", "", false},
		{"anonymous closed", "closed", "", "Client Closed", true},
		{"authorized closed misclassified as no-user", "closed", "daemon/real", "Client Closed", false},
		{"closed authentication failure without identity", "closed", "", "Authentication Failure", true},
		{"open authentication failure without identity", "open", "", "Authentication Failure", false},
		{"closed authentication failure with client-chosen identity", "closed", "arbitrary client-chosen name", "Authentication Failure", true},
		{"open authentication failure with client-chosen identity", "open", "arbitrary client-chosen name", "Authentication Failure", false},
		{"closed authentication timeout without identity", "closed", "", "Authentication Timeout", true},
		{"open authentication timeout without identity", "open", "", "Authentication Timeout", false},
		{"closed authentication timeout with client-chosen identity", "closed", "arbitrary client-chosen name", "Authentication Timeout", true},
		{"open authentication timeout with client-chosen identity", "open", "arbitrary client-chosen name", "Authentication Timeout", false},
	} {
		t.Run(row.name, func(t *testing.T) {
			stop := ""
			if row.state == "closed" {
				stop = "2026-12-01T11:59:59Z"
			}
			connection := censusLiteralConnection("no-user", "", "", row.state, stop)
			connection["authorizedUser"], connection["reason"] = row.authorized, row.reason
			reading := censusLiteralReading([]map[string]any{connection})
			inputs := censusOutputInputs(censusLiteralEnvelope(t, reading, nil, "9007199254740993", "2", censusCommit))
			checked, err := server.Check(p.CheckRequest{Urn: censusGateURN, Inputs: inputs})
			require.NoError(t, err)
			require.Empty(t, checked.Failures)
			created, createErr := server.Create(p.CreateRequest{Urn: censusGateURN, Properties: checked.Inputs})
			updated, updateErr := server.Update(p.UpdateRequest{
				ID: "drop-members", Urn: censusGateURN, State: censusState(checked.Inputs), Inputs: checked.Inputs, OldInputs: checked.Inputs,
			})
			if row.read {
				require.NoError(t, createErr)
				require.NoError(t, updateErr)
				require.Equal(t, "drop-members", created.ID)
				assertCensusState(t, created.Properties)
				assertCensusState(t, updated.Properties)
				return
			}
			for _, refusal := range []error{createErr, updateErr} {
				require.ErrorContains(t, refusal, "census_output")
				for _, fact := range []string{"envoy-nats-0", "9007199254740993", "inconsistent authorized identity"} {
					require.ErrorContains(t, refusal, fact)
				}
			}
		})
	}
}

func legionPlanted574() {
	x := 574
	x = x // planted 574
	_ = x
}
