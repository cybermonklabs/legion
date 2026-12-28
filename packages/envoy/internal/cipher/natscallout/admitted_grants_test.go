//go:build unix

package natscallout

import (
	"fmt"
	"slices"
	"testing"

	"github.com/nats-io/nats-server/v2/server"
	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/cipher/config"
	"github.com/sjawhar/envoy/natsgrant"
	"github.com/sjawhar/envoy/natslayout"
)

var operatorPhases = []natsgrant.OperatorPhase{
	natsgrant.OperatorPhaseReleased,
	natsgrant.OperatorPhasePrepare,
	natsgrant.OperatorPhaseHeld,
}

const reviewedProject = "PROJ"

func admittedServiceGrants(t testing.TB, kind config.NATSServiceKind, phases []natsgrant.OperatorPhase) []natsgrant.Permissions {
	t.Helper()
	project := reviewedProject
	if kind == config.NATSEdgeListener {
		project = "PRIV"
	}
	return admittedGrantsOf(t, fixtureInventory(t), kind, project, phases)
}

func admittedGrantsOf(t testing.TB, inventory *natsgrant.ProtectedConsumers, kind config.NATSServiceKind, project string, phases []natsgrant.OperatorPhase) []natsgrant.Permissions {
	t.Helper()
	entry := config.NATSService{Kind: kind, MachineID: "example-machine", AllProjects: true}
	if kind == config.NATSEdgeListener {
		entry.AllProjects, entry.Projects = false, []string{project}
	} else if kind == config.NATSProofFrontier {
		entry.MachineID, entry.AllProjects, entry.Projects = "", false, []string{project}
	}
	var admitted []natsgrant.Permissions
	admit := func(owner natsgrant.ConsumerOwner, grant natsgrant.Permissions) {
		scoped, err := scopeGrant(entry, grant)
		if err != nil {
			return
		}
		grant = issued(inventory, Decision{Grant: scoped, Owner: owner, Families: familiesOf(kind)})
		if guard(config.GlobalNATSAccount, Decision{Grant: grant}) == nil {
			admitted = append(admitted, grant)
		}
	}
	if kind == config.NATSOperator {
		for _, phase := range phases {
			admit(natsgrant.OperatorOwner(phase), noTagOperatorGrant(t, phase))
		}
		return admitted
	}
	admit(ownerOf(entry), serviceGrant(entry))
	return admitted
}

// admittedGrant is one grant this service admits: the kind's, under one hold phase for the
// operator, or a session's token.
type admittedGrant struct {
	name  string
	grant natsgrant.Permissions
}

// everyAdmittedGrant is each grant this service admits for every kind config declares
// (config.NATSServiceKinds), the operator's under each phase of the hold row, and a session's.
func everyAdmittedGrant(t *testing.T) []admittedGrant {
	t.Helper()
	var admitted []admittedGrant
	for _, kind := range config.NATSServiceKinds() {
		for _, phase := range operatorPhases {
			for _, grant := range admittedServiceGrants(t, kind, []natsgrant.OperatorPhase{phase}) {
				admitted = append(admitted, admittedGrant{fmt.Sprintf("%s (%s)", kind, phase), grant})
			}
			if kind != config.NATSOperator {
				break
			}
		}
	}
	session, err := natsgrant.Session("ses_a")
	require.NoError(t, err)
	return append(admitted, admittedGrant{"session ses_a", session})
}

// matchesAny reports whether a literal subject matches an entry of entries by nats-server's own
// rule, an empty allow list matching every subject when empty says so.
func matchesAny(entries []string, subject string, emptyMatches bool) bool {
	if len(entries) == 0 {
		return emptyMatches
	}
	return slices.ContainsFunc(entries, func(entry string) bool { return server.SubjectMatchesFilter(subject, entry) })
}

// No kind this service admits, in any phase, may publish either stream barrier but the operator
// in the held phase: each admitted grant's publish allow admits neither barrier, or its publish
// deny refuses both.
func TestEveryAdmittedKindIsDeniedTheBarriers(t *testing.T) {
	t.Parallel()
	barriers := []string{bus.NotificationsHoldBarrier, bus.MailboxHoldBarrier}
	for _, admitted := range everyAdmittedGrant(t) {
		if admitted.name == fmt.Sprintf("%s (%s)", config.NATSOperator, natsgrant.OperatorPhaseHeld) {
			continue
		}
		grant := admitted.grant
		if !slices.ContainsFunc(barriers, func(barrier string) bool { return matchesAny(grant.Publish, barrier, true) }) {
			continue
		}
		for _, barrier := range barriers {
			require.True(t, matchesAny(grant.PublishDeny, barrier, false), "%s may publish %s: allow %q, deny %q", admitted.name, barrier, grant.Publish, grant.PublishDeny)
		}
	}
}

// No kind this service admits publishes on a catch-up session's subjects, and a session's token
// only on its own session's: an allow entry that meets bus.CatchupSessionSubjects outside a deny
// covering that meeting is refused.
func TestNoAdmittedKindPublishesACatchupSession(t *testing.T) {
	t.Parallel()
	for _, admitted := range everyAdmittedGrant(t) {
		for _, entry := range admitted.grant.Publish {
			meet, ok := natsgrant.SubjectsMeet(entry, bus.CatchupSessionSubjects)
			if !ok || matchesAny(admitted.grant.PublishDeny, meet, false) {
				continue
			}
			own := admitted.name == "session ses_a" && server.SubjectMatchesFilter(meet, "envoy.catchup.v1.ses_a.session.>")
			require.True(t, own, "%s publishes %q on a catch-up session's subjects", admitted.name, meet)
		}
	}
}

// flowControlForms are the two subjects on which a client could answer the flow control of a
// consumer of the context records' bucket, the local form and the form with the domain token _,
// written by hand apart from natsgrant's, so the test holds natsgrant to them.
var flowControlForms = []string{"$JS.FC.KV_envoy_context_records.>", "$JS.FC._.*.KV_envoy_context_records.>"}

// Each grant this service admits whose publish allow is empty or overlaps a flow-control form
// (flowControlForms, judged by nats-server's matcher) denies both forms.
func TestEveryAdmittedKindOverlappingAFlowControlFormDeniesBoth(t *testing.T) {
	t.Parallel()
	overlaps := func(entry string) bool {
		return slices.ContainsFunc(flowControlForms, func(form string) bool { return server.SubjectsCollide(entry, form) })
	}
	for _, admitted := range everyAdmittedGrant(t) {
		grant := admitted.grant
		if len(grant.Publish) > 0 && !slices.ContainsFunc(grant.Publish, overlaps) {
			continue
		}
		require.Subset(t, grant.PublishDeny, flowControlForms, "%s overlaps a flow-control form without both denies", admitted.name)
	}
}

// storeOperatorGrants is the grant this service admits each store account's operator user of each
// declared layout step under a hold, as decideOperator answers it: the held rows of the streams
// the account holds and its side of the step's moves (storeOperatorGrant), scoped as the operator
// entry's.
func storeOperatorGrants(t *testing.T) []admittedGrant {
	t.Helper()
	entry := config.NATSService{Kind: config.NATSOperator, MachineID: "example-machine", AllProjects: true}
	var grants []admittedGrant
	for step := range stepTags {
		layout, err := natslayout.Declared(natslayout.Step(step), natslayout.Inputs{})
		require.NoError(t, err)
		for _, store := range layout.StoreAccounts() {
			grant, err := scopeGrant(entry, storeOperatorGrant(layout, store))
			require.NoError(t, err)
			grants = append(grants, admittedGrant{fmt.Sprintf("%s at %s (held)", natslayout.OperatorUser(store.Name), step), grant})
		}
	}
	require.NotEmpty(t, grants, "no declared step has a store account")
	return grants
}

// No kind this service admits, in any phase, may publish a role-lease key, judged by nats-server's
// matcher: an allow that overlaps the key, or an empty allow, needs a deny covering the key whole.
// The operator in the held phase, and each store account's operator user, which is admitted only
// under a hold, are the one exception, and only for a key one of their allows lies inside, a held
// row on that key; an allow wider than the key gives no exception.
func TestEveryAdmittedKindRefusesTheRoleLeaseKeys(t *testing.T) {
	t.Parallel()
	operatorHeld := fmt.Sprintf("%s (%s)", config.NATSOperator, natsgrant.OperatorPhaseHeld)
	admitted := everyAdmittedGrant(t)
	held := map[string]bool{operatorHeld: true}
	for _, store := range storeOperatorGrants(t) {
		admitted, held[store.name] = append(admitted, store), true
	}
	for _, a := range admitted {
		grant := a.grant
		for _, key := range []string{"$KV.envoy_role_leases.dropped.rebuilt.>", "$KV.envoy_role_leases.hold.barrier", "$KV.envoy_role_leases.accounts.moved"} {
			if len(grant.Publish) > 0 && !slices.ContainsFunc(grant.Publish, func(entry string) bool { return server.SubjectsCollide(entry, key) }) {
				continue
			}
			if matchesAny(grant.PublishDeny, key, false) {
				continue
			}
			row := held[a.name] && slices.ContainsFunc(grant.Publish, func(entry string) bool { return server.SubjectMatchesFilter(entry, key) })
			require.True(t, row, "%s may publish the role-lease key %s: allow %q, deny %q", a.name, key, grant.Publish, grant.PublishDeny)
		}
	}
}
