package aws_test

import (
	"slices"
	"strings"
	"testing"

	"github.com/pulumi/pulumi/sdk/v3/go/property"
	"github.com/stretchr/testify/require"
)

const audienceFixtureMarker = "fixture-audience-marker"

func roleTokenAudienceAtLimit() string {
	const prefix = "https://recipient.example/id?key=" + audienceFixtureMarker + "&source=aws+task/"
	return prefix + strings.Repeat("界", 1000-len(prefix))
}

func TestSecretsBrokerOutboundRoleTokenAudienceLimit(t *testing.T) {
	audience := roleTokenAudienceAtLimit()
	for _, pair := range []struct{ url, audience string }{
		{"projectAccessUrl", "projectAccessAudience"},
		{"envoyUrl", "envoyAudience"},
	} {
		t.Run(pair.audience, func(t *testing.T) {
			in := map[string]property.Value{pair.url: property.New("https://recipient.example")}
			t.Run("too_long", func(t *testing.T) {
				in[pair.audience] = property.New(audience + "界")
				m, _, err := constructBroker(t, in, false)
				requireRoleTokenAudienceRefusal(t, err, pair.audience)
				require.Empty(t, m.Registrations())
			})
			t.Run("at_limit", func(t *testing.T) {
				in[pair.audience] = property.New(audience)
				m, _, err := constructBroker(t, in, false)
				require.NoError(t, err)
				containers := containerDefinitions(t, brokerConstructChildren(t, m), "agent-secrets-broker-task")
				requireRenderedRoleTokenAudience(t, containers, audience)
			})
		})
	}
}

func TestDispatchAirlockRoleTokenAudienceLimit(t *testing.T) {
	audience := roleTokenAudienceAtLimit()
	t.Run("too_long", func(t *testing.T) {
		in := dispatchAirlockInputs(t, map[string]property.Value{"audience": property.New(audience + "界")})
		m, _, err := constructDispatchFrom(t, "dispatch", in)
		requireRoleTokenAudienceRefusal(t, err, "airlock.audience")
		require.Empty(t, m.Registrations())
	})
	t.Run("at_limit_after_trimming", func(t *testing.T) {
		in := dispatchAirlockInputs(t, map[string]property.Value{"audience": property.New("\u3000" + audience + " ")})
		m, _, err := constructDispatchFrom(t, "dispatch", in)
		require.NoError(t, err)
		containers := containerDefinitions(t, childrenOf(t, m), "dispatch-task")
		requireRenderedRoleTokenAudience(t, containers, audience)
	})
}

func requireRoleTokenAudienceRefusal(t *testing.T, err error, field string) {
	t.Helper()
	require.Error(t, err)
	if strings.Contains(err.Error(), audienceFixtureMarker) {
		t.Fatal("the refusal printed the audience value")
	}
	require.ErrorContains(t, err, field)
	require.ErrorContains(t, err, "1000")
}

func requireRenderedRoleTokenAudience(t *testing.T, containers []map[string]any, want string) {
	t.Helper()
	for _, container := range containers {
		entryPoint, _ := container["entryPoint"].([]any)
		if slices.Equal(entryPoint, []any{"envoy-infra", "aws-role-token"}) {
			command, _ := container["command"].([]any)
			i := slices.Index(command, "--audience")
			require.GreaterOrEqual(t, i, 0)
			require.Less(t, i+1, len(command))
			require.Equal(t, want, command[i+1])
			return
		}
	}
	t.Fatal("the task has no role token writer")
}
