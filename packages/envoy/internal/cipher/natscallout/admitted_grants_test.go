//go:build unix

package natscallout

import (
	"fmt"
	"slices"
	"testing"
	"time"

	"github.com/nats-io/nats-server/v2/server"
	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/cipher/config"
	"github.com/sjawhar/envoy/internal/cipher/sessionpath"
	"github.com/sjawhar/envoy/natsgrant"
	"github.com/sjawhar/envoy/natslayout"
	"github.com/sjawhar/envoy/natslevel"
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
	account := config.GlobalNATSAccount
	if kind == config.NATSConnectionCut {
		account = natslayout.SystemAccount
	}
	admit := func(owner natsgrant.ConsumerOwner, grant natsgrant.Permissions) {
		scoped, err := scopeGrant(entry, grant)
		if err != nil {
			return
		}
		grant = issued(inventory, Decision{Grant: scoped, Owner: owner, Families: familiesOf(kind)})
		if guard(account, Decision{Grant: grant}) == nil {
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
// operator, or a session's token, on legacy and on native.
type admittedGrant struct {
	name  string
	grant natsgrant.Permissions
}

const admittedOnNative = "session ses_a on native"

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
	session := newSession(t, "ses_a", time.Hour)
	onNative, err := Decide(t.Context(), Deps{Introspect: introspector(session), Paths: onPath(sessionpath.Native), NativeGrant: natsgrant.NativeSession, Lists: listAnswer("a-list", nil, nil)}, nil, session.request(t, "nonce"))
	require.NoError(t, err)
	return append(admitted, admittedGrant{"session ses_a", sessionAnswer(t, session)}, admittedGrant{admittedOnNative, onNative.Grant})
}

// matchesAny reports whether a literal subject matches an entry of entries by nats-server's own
// rule, an empty allow list matching every subject when empty says so.
func matchesAny(entries []string, subject string, emptyMatches bool) bool {
	if len(entries) == 0 {
		return emptyMatches
	}
	return slices.ContainsFunc(entries, func(entry string) bool { return server.SubjectMatchesFilter(subject, entry) })
}

// A user with a right to answer could answer on whatever subject a request names, past the crossings of its
// account.
func TestNoSignedUserMayAnswerWhereItIsAsked(t *testing.T) {
	t.Parallel()
	now := time.Now()
	for _, admitted := range everyAdmittedGrant(t) {
		decision := Decision{Grant: admitted.grant, Expires: now.Add(time.Hour)}
		user, refused := admit(config.GlobalNATSAccount, fixtureInventory(t), natslevel.Newest(), Request{UserNkey: "UUSER", ServerID: "NSERVER", Received: now}, decision, nil, now, nil)
		if refused != nil {
			account := natslayout.SystemAccount
			user, refused = admit(account, fixtureInventory(t), natslevel.Newest(), Request{UserNkey: "UUSER", ServerID: "NSERVER", Received: now}, decision, nil, now, nil)
		}
		require.Nil(t, refused, admitted.name)
		require.Nil(t, user.Resp, "%s may answer each request that it gets", admitted.name)
	}
}

// No kind this service admits, in any phase, may publish a stream's barrier but the operator in the
// held phase: an admitted grant's publish allow does not admit the barrier, or its publish deny
// refuses it.
func TestEveryAdmittedKindIsDeniedTheBarriers(t *testing.T) {
	t.Parallel()
	for _, admitted := range everyAdmittedGrant(t) {
		if admitted.name == fmt.Sprintf("%s (%s)", config.NATSOperator, natsgrant.OperatorPhaseHeld) {
			continue
		}
		grant := admitted.grant
		for _, barrier := range []string{bus.NotificationsHoldBarrier, bus.MailboxHoldBarrier, bus.RoleMailboxHoldBarrier} {
			require.False(t, matchesAny(grant.Publish, barrier, true) && !matchesAny(grant.PublishDeny, barrier, false),
				"%s may publish %s: allow %q, deny %q", admitted.name, barrier, grant.Publish, grant.PublishDeny)
		}
	}
}

func catchupSessionPublishes(grant natsgrant.Permissions) []string {
	var publishes []string
	for _, entry := range grant.Publish {
		if meet, ok := natsgrant.SubjectsMeet(entry, "envoy.catchup.v1.*.session.>"); ok && !matchesAny(grant.PublishDeny, meet, false) {
			publishes = append(publishes, meet)
		}
	}
	return publishes
}

// At each step and in each hold phase, no client this service places in CLIENTS publishes on
// catch-up's session subjects: an allow entry that meets them outside a deny covering that meeting is
// refused. The clients are a session, ClickHouse's reader and the service user of every kind config
// declares, each as this service answers it, but for connection-cut, which no step places in CLIENTS.
// While the hold row reads held, the operator's user service is the one such client, and every other is
// refused held. A session on native has such a subject, so this service refuses it there in every
// phase. Each grant that this service admits with no step, wherever a step would place its client, is
// held to the same, but for that session's: it publishes the subjects that this test names, under its
// own id and its own context, and no other.
func TestNoAdmittedKindPublishesACatchupSession(t *testing.T) {
	t.Parallel()
	contextID := roleContextID(t, newSession(t, "ses_a", time.Hour))
	allowed := map[string][]string{
		admittedOnNative: {
			"envoy.catchup.v1.heartbeat.session.ses_a." + contextID,
			"envoy.catchup.v1.list.session.ses_a." + contextID,
			"envoy.catchup.v1.mail.session.ses_a." + contextID,
			"envoy.catchup.v1.receipt.session.ses_a." + contextID,
			"envoy.catchup.v1.refuse.session.ses_a." + contextID,
		},
	}
	for _, admitted := range everyAdmittedGrant(t) {
		require.Equal(t, allowed[admitted.name], catchupSessionPublishes(admitted.grant), "the catch-up session subjects that %s publishes", admitted.name)
	}
	kinds := config.NATSServiceKinds()
	occupants := []natslayout.Occupant{sessionOccupant, clickHouseOccupant}
	for _, kind := range kinds {
		if kind != config.NATSConnectionCut {
			occupants = append(occupants, serviceOccupant(kind))
		}
	}
	for step, tag := range stepTags {
		t.Run(step, func(t *testing.T) {
			t.Parallel()
			r := newPlacementRig(t, kinds...)
			onNative := *r
			onNative.deps.Paths, onNative.deps.NativeGrant = onPath(sessionpath.Native), natsgrant.NativeSession
			onNative.deps.Lists = listAnswer("a-list", nil, nil)
			for _, phase := range operatorPhases {
				r.setPhase(t, phase)
				nativeRefusal := labelPathTryAgain
				if phase == natsgrant.OperatorPhaseHeld {
					nativeRefusal = labelHeld
				}
				onNative.refusedAs(t, nativeRefusal, sessionOccupant, tag)
				var clients []natslayout.Occupant
				for _, occupant := range occupants {
					if phase == natsgrant.OperatorPhaseHeld && occupant != operatorService {
						r.refusedAs(t, labelHeld, occupant, tag)
						continue
					}
					decision, user, refused := r.placed(t, occupant, tag)
					require.Nil(t, refused, "%+v under %s", occupant, phase)
					if user.Audience != "CLIENTS" {
						continue
					}
					clients = append(clients, occupant)
					require.Empty(t, catchupSessionPublishes(decision.Grant), "the catch-up session subjects that %+v publishes under %s", occupant, phase)
				}
				if phase == natsgrant.OperatorPhaseHeld {
					require.Equal(t, []natslayout.Occupant{operatorService}, clients)
					continue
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
