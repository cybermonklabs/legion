//go:build unix

package natscallout

import (
	"context"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/internal/cipher/config"
	"github.com/sjawhar/envoy/internal/cipher/identity"
	"github.com/sjawhar/envoy/internal/cipher/identity/boot"
	"github.com/sjawhar/envoy/listenerwire/native"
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

func TestEachListenerIdentityAloneReceivesItsOwnRoleSend(t *testing.T) {
	contextID, err := native.ListenerContextID("example-machine", native.CanonicalScope{Scope: "all"})
	require.NoError(t, err)
	send := "envoy.roles.v1.send.listener.example-machine." + contextID
	reply := "_INBOX_envoy.listener.example-machine." + contextID + ".>"
	senders := []config.NATSServiceKind{config.NATSListener, config.NATSWebhookListener, config.NATSDispatch}
	overlapping := func(entries []string, pattern string) []string {
		return slices.DeleteFunc(slices.Clone(entries), func(entry string) bool {
			return !natsgrant.SubjectsOverlap(strings.Fields(entry)[0], pattern)
		})
	}
	for _, kind := range config.NATSServiceKinds() {
		if kind == config.NATSOperator || kind == config.NATSRoleRPC {
			continue
		}
		t.Run(string(kind), func(t *testing.T) {
			for _, grant := range admittedServiceGrants(t, kind, nil) {
				sends := overlapping(grant.Publish, "envoy.roles.v1.send.listener.>")
				replies := overlapping(grant.Subscribe, "_INBOX_envoy.listener.>")
				if !slices.Contains(senders, kind) {
					require.Empty(t, sends)
					require.Empty(t, replies)
					continue
				}
				require.Equal(t, []string{send}, sends)
				require.Equal(t, []string{reply}, replies)
				executes := kind == config.NATSListener
				require.Equal(t, executes, len(overlapping(grant.Subscribe, "envoy.roles.v1.execute")) > 0)
				for _, read := range []string{"$JS.API.STREAM.INFO.KV_envoy_role_leases", "$JS.API.STREAM.MSG.GET.KV_envoy_role_leases"} {
					require.Equal(t, executes, len(overlapping(grant.Publish, read)) > 0, read)
				}
				require.Empty(t, overlapping(grant.Publish, "$JS.API.DIRECT.GET.KV_envoy_role_leases.>"))
			}
		})
	}
}
