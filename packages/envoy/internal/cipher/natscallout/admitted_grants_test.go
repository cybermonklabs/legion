//go:build unix

package natscallout

import (
	"bytes"
	"encoding/json"
	"fmt"
	"os"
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

// reviewedProject is the project the reviewed supported operations (natslayout/reviewed) name in a
// proof-frontier durable, the project admittedServiceGrants builds that kind's grant for.
const reviewedProject = "PROJ"

// admittedServiceGrants applies scopeGrant and guard, in the configured account, to the service's
// broadest grant for each kind, and each grant of the operator's hold phases as a server with no
// step tag has it answered (noTagOperatorGrant).
func admittedServiceGrants(t testing.TB, kind config.NATSServiceKind, phases []natsgrant.OperatorPhase) []natsgrant.Permissions {
	t.Helper()
	entry := config.NATSService{Kind: kind, MachineID: "example-machine", AllProjects: true}
	if kind == config.NATSEdgeListener {
		entry.AllProjects, entry.Projects = false, []string{"PRIV"}
	} else if kind == config.NATSProofFrontier {
		entry.MachineID, entry.AllProjects, entry.Projects = "", false, []string{reviewedProject}
	}
	var admitted []natsgrant.Permissions
	admit := func(entry config.NATSService, grant natsgrant.Permissions) {
		if scoped, err := scopeGrant(entry, grant); err == nil && guard(config.GlobalNATSAccount, Decision{Grant: scoped}) == nil {
			admitted = append(admitted, scoped)
		}
	}
	if kind == config.NATSOperator {
		for _, phase := range phases {
			admit(entry, noTagOperatorGrant(t, phase))
		}
		return admitted
	}
	admit(entry, serviceGrant(entry))
	return admitted
}

// calloutPublishersFile is the list legacy-subjects-gate.sh's fact (a3), the publishers, reads for
// a hub behind this auth service: each kind of BROKER_NATS_SERVICES entry with whether the grant
// the service admits it with may publish a notification subject, and the same for a session's
// token. The gate counts every entry of a kind marked true as a publisher, and reads an entry of a
// kind the list does not name as unknown.
const calloutPublishersFile = "../../../scripts/lib/legacy-subjects-gate-callout-publishers.json"

// reachesNotifications and publishesNotifications are the gate's rule
// (lib/legacy-subjects-gate-publishers.jq, reaches_notifications and can_publish_notifications): a
// publish allow entry reaches a notification subject when it is `>` or has two tokens or more, the
// first notifications or `*`, and lies outside the github_rate lane
// (notifications.envoy.github_rate.), whose one form the rename never moved; an allow list that is
// empty or holds a blank entry allows every subject; and a deny list takes a grant's notification
// subjects away only through one entry that matches them all.
func reachesNotifications(pattern string) bool {
	pattern = strings.TrimSpace(pattern)
	tokens := strings.Split(pattern, ".")
	return !strings.HasPrefix(pattern, "notifications.envoy.github_rate.") &&
		(pattern == ">" || (len(tokens) >= 2 && (tokens[0] == "notifications" || tokens[0] == "*")))
}

func publishesNotifications(grant natsgrant.Permissions) bool {
	open := len(grant.Publish) == 0 || slices.ContainsFunc(grant.Publish, func(entry string) bool { return strings.TrimSpace(entry) == "" })
	if !open && !slices.ContainsFunc(grant.Publish, reachesNotifications) {
		return false
	}
	return !slices.ContainsFunc(grant.PublishDeny, func(entry string) bool {
		entry = strings.TrimSpace(entry)
		return entry == ">" || entry == "*.>" || entry == "notifications.>"
	})
}

// calloutPublishers is the gate's list as the gate reads it. Session is a pointer so a list that
// leaves it out is told from one that says false.
type calloutPublishers struct {
	Kinds   map[string]bool `json:"kinds"`
	Session *bool           `json:"session"`
}

// TestTheGateCountsEveryCalloutKindWhoseGrantPublishesANotificationSubject: the gate's list
// classifies every kind config declares (config.NATSServiceKinds), and no other, by whether this
// service admits it with a grant that may publish a notification subject, and a session's token
// the same way, each read from the grants themselves (serviceGrant, scopeGrant, guard and
// natsgrant.Session), the operator's under every phase of the hold row (natsgrant.Operator). So a
// kind config gains fails this test until the gate classifies it, and so does a kind whose grant,
// in any phase, gains or loses such a publish.
func TestTheGateCountsEveryCalloutKindWhoseGrantPublishesANotificationSubject(t *testing.T) {
	t.Parallel()
	want := map[string]bool{}
	for _, kind := range config.NATSServiceKinds() {
		want[string(kind)] = slices.ContainsFunc(admittedServiceGrants(t, kind, operatorPhases), publishesNotifications)
	}
	session, err := natsgrant.Session("ses_a")
	require.NoError(t, err)
	wantSession := guard(config.GlobalNATSAccount, Decision{Grant: session}) == nil && publishesNotifications(session)
	wantJSON, err := json.Marshal(calloutPublishers{Kinds: want, Session: &wantSession})
	require.NoError(t, err)

	raw, err := os.ReadFile(calloutPublishersFile)
	require.NoError(t, err)
	decoder := json.NewDecoder(bytes.NewReader(raw))
	decoder.DisallowUnknownFields()
	var list calloutPublishers
	require.NoError(t, decoder.Decode(&list))
	require.Equal(t, want, list.Kinds, "%s must classify every kind config declares, and no other, by whether its admitted grant may publish a notification subject: write %s", calloutPublishersFile, wantJSON)
	require.NotNil(t, list.Session, "%s must say whether a session's grant may publish a notification subject: write %s", calloutPublishersFile, wantJSON)
	require.Equal(t, wantSession, *list.Session, "%s must say whether a session's grant may publish a notification subject: write %s", calloutPublishersFile, wantJSON)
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
