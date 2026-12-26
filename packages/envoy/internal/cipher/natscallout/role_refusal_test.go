//go:build unix

package natscallout

import (
	"context"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/internal/cipher/config"
	"github.com/sjawhar/envoy/internal/cipher/identity"
	"github.com/sjawhar/envoy/internal/cipher/identity/boot"
	"github.com/sjawhar/envoy/natscred"
	"github.com/sjawhar/envoy/natsgrant"
)

func TestRoleSelectorsCannotChooseAnUnlistedProfileOrAnotherAccount(t *testing.T) {
	const account = "system:serviceaccount:example-ns:role-service"
	const foreign = "system:serviceaccount:example-ns:other-service"
	listed, err := config.ParseNATSServices("role-service-rpc/-/*="+account, boot.Settings{})
	require.NoError(t, err)
	now := time.Now()
	deps := Deps{
		Now: func() time.Time { return now },
		ServiceToken: func(_ context.Context, token string) (identity.Caller, error) {
			return identity.Caller{Account: inCluster(token), IssuedAt: now, Expiry: now.Add(time.Hour)}, nil
		},
	}
	for _, request := range []Request{
		{User: natscred.RoleStorageUser, Password: account},
		{User: natscred.ServiceUser, Password: account},
		{User: natscred.RoleRPCUser, Password: foreign},
	} {
		decision, err := Decide(t.Context(), deps, listed, request)
		var refusal *Refusal
		require.ErrorAs(t, err, &refusal)
		require.Equal(t, labelServiceNotListed, refusal.Label)
		require.Equal(t, Decision{}, decision)
	}
	for _, request := range []Request{{User: "role-other", Password: account}, {User: natscred.RoleRPCUser}} {
		_, err := Decide(t.Context(), deps, listed, request)
		var refusal *Refusal
		require.ErrorAs(t, err, &refusal)
		require.Equal(t, labelNoCredential, refusal.Label)
	}
}

func TestOnlyAllProjectListenerEntriesReceiveExecutorRows(t *testing.T) {
	for _, row := range []struct {
		kind config.NATSServiceKind
		all  bool
		want bool
	}{
		{config.NATSListener, true, true},
		{config.NATSListener, false, false},
		{config.NATSWebhookListener, true, false},
		{config.NATSDispatch, true, false},
		{config.NATSEdgeListener, false, false},
	} {
		grant := serviceGrant(config.NATSService{Kind: row.kind, MachineID: "listener-a", AllProjects: row.all, Projects: []string{"PRIV"}})
		queue := "envoy.roles.v1.execute envoy-role-executors"
		if row.want {
			require.Contains(t, grant.Subscribe, queue)
			executor, err := natsgrant.ListenerExecutor("listener-a")
			require.NoError(t, err)
			for _, subject := range executor.Publish {
				require.Contains(t, grant.Publish, subject)
			}
		} else {
			require.NotContains(t, grant.Subscribe, queue)
		}
	}
}
