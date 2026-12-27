//go:build unix

package natscallout

import (
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"testing"

	"github.com/nats-io/nats-server/v2/server"
	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/internal/cipher/config"
	"github.com/sjawhar/envoy/natsgrant"
)

// publishesANotification reports whether grant may publish some subject under notifications.: an
// allow entry meets notifications.> where no deny entry refuses the whole meeting.
func publishesANotification(grant natsgrant.Permissions) bool {
	return slices.ContainsFunc(grant.Publish, func(entry string) bool {
		meet, ok := natsgrant.SubjectsMeet(entry, "notifications.>")
		return ok && !slices.ContainsFunc(grant.PublishDeny, func(deny string) bool { return server.SubjectMatchesFilter(meet, deny) })
	})
}

// The legacy-subjects gate's list of callout kinds marks each of catch-up's two kinds as
// publishing exactly when the grant this service admits it with may publish a notification
// subject: catchup-store's, which publishes the confirmation record on
// notifications.envoy.control.catchup.visibility, and not catchup-answer's.
func TestTheGateListMarksEachCatchupKindAsItsGrantPublishes(t *testing.T) {
	t.Parallel()
	raw, err := os.ReadFile(filepath.Join("..", "..", "..", "scripts", "lib", "legacy-subjects-gate-callout-publishers.json"))
	require.NoError(t, err)
	var list struct {
		Kinds map[string]bool `json:"kinds"`
	}
	require.NoError(t, json.Unmarshal(raw, &list))
	for _, kind := range []config.NATSServiceKind{config.NATSCatchupStore, config.NATSCatchupAnswer} {
		grants := admittedServiceGrants(t, kind, nil)
		require.NotEmpty(t, grants, "UNKNOWN: this service admits no %s", kind)
		listed, ok := list.Kinds[string(kind)]
		require.True(t, ok, "the gate's list classifies no %s", kind)
		require.Equal(t, slices.ContainsFunc(grants, publishesANotification), listed, "the gate's list marks %s publishing: %v", kind, listed)
	}
	require.True(t, publishesANotification(natsgrant.CatchupStore()), "catchup-store's grant publishes no notification subject")
}
