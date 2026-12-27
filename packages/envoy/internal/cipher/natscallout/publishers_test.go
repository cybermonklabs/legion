//go:build unix

package natscallout

import (
	"bytes"
	"encoding/json"
	"os"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/internal/cipher/config"
	"github.com/sjawhar/envoy/natsgrant"
)

const gatePublishersFile = "../../../scripts/lib/legacy-subjects-gate-callout-publishers.json"

// mayPublishNotifications is the gate's own rule for a user of the hub: can_publish_notifications
// in scripts/lib/legacy-subjects-gate-publishers.jq.
func mayPublishNotifications(grant natsgrant.Permissions) bool {
	reaches := func(entry string) bool {
		first, _, more := strings.Cut(entry, ".")
		return entry == "" || entry == ">" ||
			more && (first == "notifications" || first == "*") && !strings.HasPrefix(entry, "notifications.envoy.github_rate.")
	}
	covers := func(entry string) bool { return entry == ">" || entry == "*.>" || entry == "notifications.>" }
	return (len(grant.Publish) == 0 || slices.ContainsFunc(grant.Publish, reaches)) && !slices.ContainsFunc(grant.PublishDeny, covers)
}

// The gate for old subjects answers unknown on a hub whose auth service admits a kind that its list
// does not name, so each kind that config gains fails here until the list classifies it.
func TestTheGateCountsEveryCalloutKindWhoseGrantPublishesANotificationSubject(t *testing.T) {
	t.Parallel()
	type classified struct {
		Kinds   map[string]bool `json:"kinds"`
		Session bool            `json:"session"`
	}
	want := classified{Kinds: map[string]bool{}, Session: mayPublishNotifications(sessionAnswer(t, newSession(t, "ses_a", time.Hour)))}
	for _, kind := range config.NATSServiceKinds() {
		admitted := admittedServiceGrants(t, kind, operatorPhases)
		require.NotEmpty(t, admitted, kind)
		want.Kinds[string(kind)] = slices.ContainsFunc(admitted, mayPublishNotifications)
	}
	raw, err := os.ReadFile(gatePublishersFile)
	require.NoError(t, err)
	decoder := json.NewDecoder(bytes.NewReader(raw))
	decoder.DisallowUnknownFields()
	var list classified
	require.NoError(t, decoder.Decode(&list))
	require.Equal(t, want, list, "%s", gatePublishersFile)
}
