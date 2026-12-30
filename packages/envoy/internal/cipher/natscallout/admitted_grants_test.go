//go:build unix

package natscallout

import (
	"fmt"
	"slices"
	"strings"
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

const (
	reviewedProject     = "PROJ"
	reviewedEdgeProject = "P1"
)

func admittedServiceGrants(t testing.TB, kind config.NATSServiceKind, phases []natsgrant.OperatorPhase) []natsgrant.Permissions {
	t.Helper()
	project := reviewedProject
	if kind == config.NATSEdgeListener {
		project = reviewedEdgeProject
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

func everyAdmittedGrant(t *testing.T) []admittedGrant {
	t.Helper()
	var admitted []admittedGrant
	for _, kind := range hubServiceKinds(t) {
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

// Beside the held operator's, no grant that this service admits may put the hold's barrier on a stream or
// on the role leases, and one that may put it on another bucket writes that whole bucket. That is no harm:
// the hold takes the sequence of its own put's acknowledgement as the store's floor. The map names those
// kinds, so that a new one shows here, one whose right this service adds itself among them.
func TestAnAdmittedKindWritesAHoldBarrierOnlyWithTheWholeBucket(t *testing.T) {
	t.Parallel()
	accounts := declaredLayout(t, natslayout.StepContainment).StoreAccounts()
	writers := map[string][]string{}
	for _, admitted := range everyAdmittedGrant(t) {
		if admitted.name == fmt.Sprintf("%s (%s)", config.NATSOperator, natsgrant.OperatorPhaseHeld) {
			continue
		}
		kind, _, _ := strings.Cut(admitted.name, " ")
		for _, account := range accounts {
			for _, stream := range account.JetStream.Streams {
				barrier := holdBarrierOf(stream)
				if barrier == "" || !admits(admitted.grant, barrier) {
					continue
				}
				bucket, isBucket := strings.CutPrefix(stream, "KV_")
				require.True(t, isBucket && bucket != bus.RoleLeasesBucket, "%s publishes %s", admitted.name, barrier)
				require.Contains(t, admitted.grant.Publish, "$KV."+bucket+".>", "%s publishes %s and not the whole bucket", admitted.name, barrier)
				writers[bucket] = append(writers[bucket], kind)
			}
		}
	}
	for _, kinds := range writers {
		slices.Sort(kinds)
	}
	everyListenerBucket := []string{"dispatch", "edge-listener", "listener", "webhook-listener"}
	require.Equal(t, map[string][]string{
		"envoy_interests":          everyListenerBucket,
		"envoy_sessions":           everyListenerBucket,
		"envoy_known_sessions":     everyListenerBucket,
		"envoy_dpop_proofs":        everyListenerBucket,
		"envoy_roles":              everyListenerBucket,
		"envoy_ci_state":           everyListenerBucket,
		"envoy_merge_state":        everyListenerBucket,
		"legion_agents":            everyListenerBucket,
		"envoy_consumer_repairs":   {"edge-listener", "listener", "webhook-listener"},
		"envoy_session_consumers":  {"listener", "webhook-listener"},
		"envoy_webhook_redelivery": {"dispatch"},
		"envoy_private_projects":   {"dispatch"},
	}, writers)
}

// At each step and in each hold phase, no client this service places in CLIENTS publishes on
// catch-up's session subjects, a session's own among them: an allow entry that meets them outside a
// deny covering that meeting is refused. The clients are the service user of every kind that has a
// grant at the hub, a session and ClickHouse's reader, each as this service answers it. Each grant
// that this service admits with no step, wherever a step would place its client, is held to the same.
func TestNoAdmittedKindPublishesACatchupSession(t *testing.T) {
	t.Parallel()
	requireNoCatchupSession := func(t *testing.T, grant natsgrant.Permissions, whose string) {
		t.Helper()
		for _, entry := range grant.Publish {
			meet, ok := natsgrant.SubjectsMeet(entry, "envoy.catchup.v1.*.session.>")
			require.True(t, !ok || matchesAny(grant.PublishDeny, meet, false), "%s publishes %q on a catch-up session's subjects", whose, meet)
		}
	}
	for _, admitted := range everyAdmittedGrant(t) {
		requireNoCatchupSession(t, admitted.grant, admitted.name)
	}
	kinds := hubServiceKinds(t)
	occupants := []natslayout.Occupant{sessionOccupant, clickHouseOccupant}
	for _, kind := range kinds {
		occupants = append(occupants, serviceOccupant(kind))
	}
	for step, tag := range stepTags {
		t.Run(step, func(t *testing.T) {
			t.Parallel()
			r := newPlacementRig(t, kinds...)
			for _, phase := range operatorPhases {
				r.setPhase(t, phase)
				var clients []natslayout.Occupant
				for _, occupant := range occupants {
					decision, user, refused := r.placed(t, occupant, tag)
					require.Nil(t, refused, "%+v under %s", occupant, phase)
					if user.Audience != "CLIENTS" {
						continue
					}
					clients = append(clients, occupant)
					requireNoCatchupSession(t, decision.Grant, fmt.Sprintf("%+v under %s", occupant, phase))
				}
				require.Contains(t, clients, sessionOccupant)
			}
		})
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
