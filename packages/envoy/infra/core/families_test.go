package core_test

import (
	"slices"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/infra/core"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/natsgrant"
)

func TestRenderAppliesCanonicalFamilyDeniesToStaticUsers(t *testing.T) {
	var users []core.User
	for _, name := range []string{"gke", "envoy-hub", "dispatch", "dispatch-stg", "host", "session", "custom"} {
		_, public := testnats.User(t)
		users = append(users, core.User{Name: name, NKey: public,
			Publish:   &core.Rules{Allow: []string{"notifications.>"}},
			Subscribe: &core.Rules{Allow: []string{"_INBOX.>"}}})
	}
	text, err := (core.Authorization{Users: users, FamilyDenies: true}).Render(nil)
	require.NoError(t, err)
	rendered, err := core.ConfUsers([]byte(text))
	require.NoError(t, err)
	for _, user := range rendered {
		grant := natsgrant.Permissions{Publish: user.Publish.Allow, PublishDeny: user.Publish.Deny}
		require.Equal(t, !slices.Contains([]string{"gke", "envoy-hub", "dispatch", "dispatch-stg"}, user.Name), natsgrant.PassesFamily(grant, "notifications.envoy.kept.fence.>"), user.Name)
		require.Equal(t, !slices.Contains([]string{"gke", "envoy-hub"}, user.Name), natsgrant.PassesFamily(grant, "notifications.envoy.kept.binding.>"), user.Name)
		require.True(t, natsgrant.PassesFamily(grant, "notifications.envoy.mailbox.>"), user.Name)
	}
}
