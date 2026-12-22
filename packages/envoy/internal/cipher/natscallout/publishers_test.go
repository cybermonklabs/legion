//go:build unix

package natscallout

import (
	"bytes"
	"encoding/json"
	"os"
	"slices"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/internal/cipher/config"
	"github.com/sjawhar/envoy/natsgrant"
)

// calloutPublishersFile is the list legacy-subjects-gate.sh's fact (a3), the publishers, reads for
// a hub behind this auth service: each kind of BROKER_NATS_SERVICES entry with whether the grant
// the service admits it with may publish a notification subject, and the same for a session's
// token. The gate counts every entry of a kind marked true as a publisher, and reads an entry of a
// kind the list does not name as unknown.
const calloutPublishersFile = "../../../scripts/lib/legacy-subjects-gate-callout-publishers.json"

// reachesNotifications and publishesNotifications are the gate's rule
// (lib/legacy-subjects-gate-publishers.jq, reaches_notifications and can_publish_notifications): a
// publish allow entry reaches a notification subject when it is `>` or has two tokens or more, the
// first notifications or `*`, and is not under the github_rate lane,
// notifications.envoy.github_rate.<…>, which has one form the rename never moved; an allow list
// that is empty or holds a blank entry allows every subject; and a deny list takes a grant's
// notification subjects away only through one entry that matches them all.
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
// classifies every kind config declares, and no other, by whether this service admits it with a
// grant that may publish a notification subject, and a session's token the same way, each read
// from the grants themselves (serviceGrant, scopeGrant, guard and natsgrant.Session), the
// operator's under every phase natsgrant declares for the hold row (natsgrant.Operator). So a kind
// config gains fails this test until the gate classifies it, and so does a kind whose grant, in
// any phase, gains or loses such a publish.
func TestTheGateCountsEveryCalloutKindWhoseGrantPublishesANotificationSubject(t *testing.T) {
	t.Parallel()
	kinds := declaredValues[config.NATSServiceKind](t, kindConversion)
	for _, known := range []config.NATSServiceKind{config.NATSDispatch, config.NATSListener, config.NATSDaemon, config.NATSMeasure, config.NATSJSRead, config.NATSProofFrontier, config.NATSStepDown, config.NATSOSSVFind, config.NATSOSSVFindConsumers, config.NATSTopology, config.NATSEdgeListener, config.NATSOperator, config.NATSProbe} {
		require.Contains(t, kinds, known, "the read of config's source found the kinds %q, and not %s", kinds, known)
	}
	phases := declaredValues[natsgrant.OperatorPhase](t, noConversion)
	for _, known := range []natsgrant.OperatorPhase{natsgrant.OperatorPhaseReleased, natsgrant.OperatorPhasePrepare, natsgrant.OperatorPhaseHeld} {
		require.Contains(t, phases, known, "the read of natsgrant's source found the phases %q, and not %s", phases, known)
	}
	want := map[string]bool{}
	for _, kind := range kinds {
		want[string(kind)] = slices.ContainsFunc(admittedServiceGrants(kind, phases), publishesNotifications)
	}
	session, err := natsgrant.Session("ses_a")
	require.NoError(t, err)
	wantSession := guard(session) == nil && publishesNotifications(session)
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

// The rule itself, held on the shapes the gate's rows hold it on (legacy-subjects-gate.test.sh),
// and on three more that pin this copy's github_rate exception to a github_rate entry alone: one
// beside a family, the CI lane, and notifications.*.>.
func TestPublishesNotificationsReadsAllowAndDenyAsTheGateDoes(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name  string
		grant natsgrant.Permissions
		want  bool
	}{
		{"notifications.>", natsgrant.Permissions{Publish: []string{"notifications.>"}}, true},
		{"one family", natsgrant.Permissions{Publish: []string{"notifications.agent.>"}}, true},
		{"any first token", natsgrant.Permissions{Publish: []string{"*.>"}}, true},
		{"every subject", natsgrant.Permissions{Publish: []string{">"}}, true},
		{"no allow list", natsgrant.Permissions{}, true},
		{"a blank entry", natsgrant.Permissions{Publish: []string{" "}}, true},
		{"a deny of one family", natsgrant.Permissions{Publish: []string{">"}, PublishDeny: []string{"notifications.agent.>"}}, true},
		{"a deny of every notification subject", natsgrant.Permissions{Publish: []string{">"}, PublishDeny: []string{"notifications.>"}}, false},
		{"one token", natsgrant.Permissions{Publish: []string{"notifications"}}, false},
		{"another family", natsgrant.Permissions{Publish: []string{"$JS.API.>", "_INBOX.>", "agentstream.*.frames"}}, false},
		// The github_rate lane has one form, which the rename never moved: a grant that publishes
		// only its subjects publishes no subject the gate counts, and one beside it still does.
		{"the github_rate lane", natsgrant.Permissions{Publish: []string{"notifications.envoy.github_rate.>", "_INBOX.>"}}, false},
		{"the github_rate lane beside one family", natsgrant.Permissions{Publish: []string{"notifications.envoy.github_rate.>", "notifications.agent.>"}}, true},
		{"the CI lane", natsgrant.Permissions{Publish: []string{"notifications.ci.>"}}, true},
		{"any second token", natsgrant.Permissions{Publish: []string{"notifications.*.>"}}, true},
	} {
		require.Equal(t, row.want, publishesNotifications(row.grant), row.name)
	}
}
