//go:build unix

package natscallout

import (
	"fmt"
	"slices"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/internal/cipher/config"
	"github.com/sjawhar/envoy/natscred"
	"github.com/sjawhar/envoy/natsgrant"
	"github.com/sjawhar/envoy/natslayout"
	"github.com/sjawhar/envoy/natslevel"
)

// TestLoginLevelRecordIssued holds each grant that the service signs to the newest level's record: a
// grant that is not exempt from a deny publishes on no subject of it.
func TestLoginLevelRecordIssued(t *testing.T) {
	t.Parallel()
	inventory := natsgrant.LevelExample()
	builderOf := map[config.NATSServiceKind]string{
		config.NATSListener: "Listener", config.NATSWebhookListener: "WebhookListener", config.NATSEdgeListener: "Edge",
		config.NATSDispatch: "Dispatch", config.NATSDaemon: "Daemon", config.NATSProofFrontier: "ProofFrontier",
		config.NATSOSSVFind: "OSSVFind", config.NATSOSSVFindConsumers: "OSSVFindConsumers", config.NATSTopology: "Topology",
	}
	type grant struct {
		builder string
		natsgrant.Permissions
	}
	session, err := natsgrant.Session("ses_a")
	require.NoError(t, err)
	grants := []grant{
		{"Session", issued(inventory, Decision{Grant: session})},
		{"ClickHouse", issued(inventory, Decision{Grant: natsgrant.ClickHouse(), Owner: natsgrant.ClickHouseOwner()})},
	}
	layouts, err := stepLayouts()
	require.NoError(t, err)
	operator := func(builder, user string, layout natslayout.Layout) {
		decision, admitted, err := operatorDecision(config.NATSService{Kind: config.NATSOperator, AllProjects: true}, user, layout, natsgrant.OperatorPhaseHeld)
		require.NoError(t, err)
		require.True(t, admitted, "%s at %q", user, layout.Step)
		grants = append(grants, grant{builder, issued(inventory, decision)})
	}
	operator("HoldCensus", natscred.HoldCensusUser, natslayout.Layout{})
	stores := 0
	for _, layout := range layouts {
		for _, account := range layout.StoreAccounts() {
			operator("OperatorHeldIn", natslayout.OperatorUser(account.Name), layout)
			stores++
		}
	}
	require.Positive(t, stores, "no layout step declares a store account")
	for _, kind := range config.NATSServiceKinds() {
		phases := []natsgrant.OperatorPhase{""}
		if kind == config.NATSOperator {
			phases = operatorPhases
		}
		for _, phase := range phases {
			builder := builderOf[kind]
			if kind == config.NATSOperator {
				builder = fmt.Sprintf("Operator(%s)", phase)
			}
			admitted := admittedGrantsOf(t, inventory, kind, "EXAMPLE", []natsgrant.OperatorPhase{phase})
			require.Len(t, admitted, 1, "the grants of %s %s", kind, phase)
			grants = append(grants, grant{builder, admitted[0]})
		}
	}

	denied := make([]map[string]bool, len(grants))
	for index, grant := range grants {
		denied[index] = map[string]bool{}
		for _, subject := range grant.PublishDeny {
			denied[index][subject] = true
		}
	}
	records := natslevel.Records()
	for _, deny := range records[len(records)-1].Denies {
		for index, grant := range grants {
			if !slices.Contains(deny.Exempt, grant.builder) && !denied[index][deny.Subject] {
				require.True(t, natsgrant.PassesFamily(grant.Permissions, deny.Subject), "%s publishes on %s, which it is not exempt from: allow %q, deny %q",
					grant.builder, deny.Subject, grant.Publish, grant.PublishDeny)
			}
		}
	}
}
