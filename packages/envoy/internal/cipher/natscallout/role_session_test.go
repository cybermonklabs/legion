//go:build unix

package natscallout

import (
	"testing"
	"time"

	natsserver "github.com/nats-io/nats-server/v2/server"
	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/listenerwire/native"
	"github.com/sjawhar/envoy/natsgrant"
)

func sessionAnswerGrant(t *testing.T, session *session) natsgrant.Permissions {
	t.Helper()
	grant, err := natsgrant.Session(session.id)
	require.NoError(t, err)
	contextID, err := native.ContextID(session.id, session.answer.ProjectScope, false, session.answer.Projects, session.answer.Owner, uint64(session.answer.BindingGeneration))
	require.NoError(t, err)
	role, err := natsgrant.RoleSession(session.id, contextID)
	require.NoError(t, err)
	grant.Publish = append(grant.Publish, role.Publish...)
	grant.Subscribe = append(grant.Subscribe, role.Subscribe...)
	grant.PublishDeny = append(grant.PublishDeny, role.PublishDeny...)
	grant.SubscribeDeny = append(grant.SubscribeDeny, role.SubscribeDeny...)
	return grant
}

func TestSessionRoleAdmissionUsesVerifiedBindingScopeAndProjects(t *testing.T) {
	for _, scope := range []struct {
		name     string
		projects []string
	}{
		{"named", []string{"SETUP"}},
		{"public", nil},
	} {
		for _, binding := range []int64{0, 7} {
			session := newJobSession(t, "ses_role", time.Hour, scope.name, scope.projects...)
			session.answer.BindingGeneration = binding
			if binding != 0 {
				session.answer.Owner = "theorem-session"
				session.answer.ActorUID = "actor-7"
			}
			decision, err := Decide(t.Context(), Deps{Introspect: introspector(session)}, nil, session.request(t, "nonce"))
			require.NoError(t, err)
			contextID, err := native.ContextID("ses_role", scope.name, false, scope.projects, session.answer.Owner, uint64(binding))
			require.NoError(t, err)
			publishes := func(subject string) bool {
				for _, deny := range decision.Grant.PublishDeny {
					if natsserver.SubjectMatchesFilter(subject, deny) {
						return false
					}
				}
				for _, allow := range decision.Grant.Publish {
					if natsserver.SubjectMatchesFilter(subject, allow) {
						return true
					}
				}
				return false
			}
			for _, verb := range []string{"read", "send"} {
				require.True(t, publishes("envoy.roles.v1."+verb+".session.ses_role."+contextID))
				require.False(t, publishes("envoy.roles.v1."+verb+".dispatch.ses_role"))
				other, err := native.ContextID("ses_role", scope.name, false, []string{"OTHER"}, session.answer.Owner, uint64(binding))
				require.NoError(t, err)
				require.False(t, publishes("envoy.roles.v1."+verb+".session.ses_role."+other))
				other, err = native.ContextID("ses_role", scope.name, false, scope.projects, session.answer.Owner, uint64(binding+1))
				require.NoError(t, err)
				require.False(t, publishes("envoy.roles.v1."+verb+".session.ses_role."+other))
			}
			require.Equal(t, sessionAnswerGrant(t, session), decision.Grant)
		}
	}
}
