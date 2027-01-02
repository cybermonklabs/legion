//go:build unix

package natscallout

import (
	"fmt"
	"slices"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/internal/cipher/config"
	"github.com/sjawhar/envoy/natscred"
	"github.com/sjawhar/envoy/natsgrant"
	"github.com/sjawhar/envoy/natslayout"
	"github.com/sjawhar/envoy/natslevel"
)

// TestLoginLevelRecordIssued holds each grant that the service signs to the newest level's record: a
// grant that is not exempt from a deny publishes on no subject of it, and one that is exempt does not take
// it. The held operator's deletes of the retention durables are left out: the record exempts more of them
// than the grant keeps. A builder that the service signs
// no grant of, or only inside another, is named here, so a new one joins the grants or this list.
func TestLoginLevelRecordIssued(t *testing.T) {
	t.Parallel()
	inventory := natsgrant.LevelExample()
	builderOf := map[config.NATSServiceKind]string{
		config.NATSListener: "Listener", config.NATSWebhookListener: "WebhookListener", config.NATSEdgeListener: "Edge",
		config.NATSDispatch: "Dispatch", config.NATSDispatchListener: "DispatchListener", config.NATSDaemon: "Daemon", config.NATSProofFrontier: "ProofFrontier",
		config.NATSOSSVFind: "OSSVFind", config.NATSOSSVFindConsumers: "OSSVFindConsumers", config.NATSTopology: "Topology",
		config.NATSIntakeReceiver: "IntakeReceiver", config.NATSMeasure: "Measure", config.NATSJSRead: "JSRead",
		config.NATSStepDown: "StepDown", config.NATSProbe: "HoldProbe", config.NATSConsumerAge: "ConsumerAge",
		config.NATSConsumerDrill: "ConsumerDrill", config.NATSCaptureRead: "CaptureRead", config.NATSAuditRead: "AuditRead",
		config.NATSAuditDrill: "AuditDrill", config.NATSAuditDrillControl: "AuditDrillControl",
		config.NATSBrokerWake: "kind:" + natsgrant.KindBrokerWake, config.NATSRoleStorage: "kind:" + natsgrant.KindRoleStorage,
		config.NATSRoleService: "RoleService", config.NATSCatchupStore: "kind:" + natsgrant.KindCatchupStore, config.NATSCatchupAnswer: "CatchupAnswer",
		config.NATSSessionMove:   "kind:" + natsgrant.KindSessionMove,
		config.NATSConnectionCut: "ConnectionCut",
		config.NATSLogMove:       "LogMoveSource",
		config.NATSLogStores:     "LogStoresSource",
		config.NATSFanout:        "kind:" + natsgrant.KindFanout, config.NATSFanoutAnswer: "FanoutAnswer",
		config.NATSSessionWatch:   "SessionWatch",
		config.NATSWakeAdvisories: "WakeAdvisories",
	}
	unissued := []string{
		"HeldAPI(JSRead)", "HeldAPI(Measure)", "HeldAPI(StepDown)", "HeldDaemon", "HeldSession", "Host", "ListenerHost", "NativeSession",
		"RoleDispatch", "RoleListener", "RolePassListener", "RoleSession", "SessionPattern", "WebhookListenerHost", "WithFlowControlDeny(HoldProbe)", "WithRoleLeaseKeyDeny(HoldProbe)",
	}
	type grant struct {
		builder string
		natsgrant.Permissions
		moved []string
	}
	session, err := natsgrant.Session("ses_a")
	require.NoError(t, err)
	sends, err := natsgrant.RoleSession("ses_a", measuredContext)
	require.NoError(t, err)
	grants := []grant{
		{"Session", issued(inventory, Decision{Grant: joined(session, sends)}), nil},
		{"ClickHouse", issued(inventory, Decision{Grant: natsgrant.ClickHouse(), Owner: natsgrant.ClickHouseOwner()}), nil},
	}
	layouts, err := stepLayouts()
	require.NoError(t, err)
	signsIn, placed, err := programDecision("program_example", layouts[natslayout.StepNative])
	require.NoError(t, err)
	require.True(t, placed)
	grants = append(grants, grant{"Program", issued(inventory, signsIn), nil})
	operatorIn := func(phase natsgrant.OperatorPhase, builder, user string, layout natslayout.Layout) {
		decision, admitted, err := operatorDecision(config.NATSService{Kind: config.NATSOperator, AllProjects: true}, user, layout, phase)
		require.NoError(t, err)
		require.True(t, admitted, "%s at %q", user, layout.Step)
		grants = append(grants, grant{builder, issued(inventory, decision), nil})
	}
	operator := func(builder, user string, layout natslayout.Layout) {
		operatorIn(natsgrant.OperatorPhaseHeld, builder, user, layout)
	}
	operator("HoldCensus", natscred.HoldCensusUser, natslayout.Layout{})
	stores := 0
	for _, layout := range layouts {
		if layout.Step == natslayout.StepNative {
			operatorIn(natsgrant.OperatorPhaseReleased, "Operator(released)", natscred.ServiceUser, layout)
		} else {
			operator("HeldClientsOperator", natscred.ServiceUser, layout)
		}
		for _, account := range layout.StoreAccounts() {
			if layout.Step == natslayout.StepNative {
				operatorIn(natsgrant.OperatorPhaseReleased, "OperatorReleasedIn", natslayout.OperatorUser(account.Name), layout)
			} else {
				operator("OperatorHeldIn", natslayout.OperatorUser(account.Name), layout)
			}
			stores++
		}
	}
	require.Positive(t, stores, "no layout step declares a store account")
	for _, user := range natslayout.LogMoveUsers()[1:] {
		for kind, builder := range map[config.NATSServiceKind]string{config.NATSLogMove: "LogMoveTarget", config.NATSLogStores: "LogStoresTarget"} {
			entry := config.NATSService{Kind: kind, AllProjects: true}
			decision, placed := serviceDecision(entry, user, serviceGrant(entry), layouts[natslayout.StepNative])
			require.True(t, placed, user)
			var moved []string
			if kind == config.NATSLogStores {
				moved = natslayout.LogMoveStores()[decision.Account]
			}
			grants = append(grants, grant{builder, issued(inventory, decision), moved})
		}
	}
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
			grants = append(grants, grant{builder, admitted[0], nil})
		}
	}
	const project = "EXAMPLE"
	daemon := config.NATSService{Kind: config.NATSDaemon, Account: inCluster(daemonAccount)}
	held := Deps{DaemonProjects: func(string, string) ([]string, bool) { return []string{project}, true }}
	permissions, err := entryGrant(held, daemon, "")
	require.NoError(t, err)
	scoped, _ := serviceDecision(daemon, daemon.User(), permissions, natslayout.Layout{})
	grants = append(grants, grant{"WithinProjects(Daemon)", issued(inventory, scoped), nil})

	var signed, declared []string
	for _, grant := range grants {
		signed = append(signed, grant.builder)
	}
	for _, builder := range natsgrant.Builders() {
		if !slices.Contains(unissued, builder.Name) {
			declared = append(declared, strings.NewReplacer("FIXTURE", project, "fixture", strings.ToLower(project)).Replace(builder.Name))
		}
	}
	slices.Sort(signed)
	slices.Sort(declared)
	require.Equal(t, declared, slices.Compact(signed), "the builders whose grants the service signs")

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
			if slices.Contains(deny.Exempt, grant.builder) {
				heldOperator := slices.Contains([]string{"Operator(held)", "OperatorHeldIn"}, grant.builder)
				if heldOperator && strings.HasPrefix(deny.Subject, "$JS.API.CONSUMER.DELETE.") && strings.Contains(deny.Subject, ".keep-to-max-age-g") {
					continue
				}
				require.False(t, denied[index][deny.Subject], "%s takes the deny of %s, which the level exempts it from: that adds a level", grant.builder, deny.Subject)
				continue
			}
			if slices.ContainsFunc(grant.moved, func(stream string) bool {
				return strings.HasPrefix(deny.Subject, "$JS.API.CONSUMER.CREATE."+stream+".") || strings.HasPrefix(deny.Subject, "$JS.API.CONSUMER.RESET."+stream+".")
			}) {
				continue
			}
			if !denied[index][deny.Subject] {
				require.True(t, natsgrant.PassesFamily(grant.Permissions, deny.Subject), "%s publishes on %s, which it is not exempt from: allow %q, deny %q",
					grant.builder, deny.Subject, grant.Publish, grant.PublishDeny)
			}
		}
	}
}
