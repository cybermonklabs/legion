package core_test

import (
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/infra/core"
	"github.com/sjawhar/envoy/internal/testnats"
)

// Only the hub components refuse a static user that admits a subject every static user of a hub
// must be refused (gcp's TestTheHubRefusesAUserThatAdmitsAProtectedSubject). The generic
// authorization, which the ECS service and the start script render, refuses no such user: one
// whose publish allows a stream barrier, a flow-control form of the context records or every
// subject passes Validate, renders with its publish rules as given, and gets a start script.
func TestTheGenericValidatorHoldsNoHubRefusal(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name   string
		allow  []string
		admits []string
	}{
		{"hold-barrier", requiredDenies[0:1], requiredDenies[0:1]},
		{"mailbox-hold-barrier", requiredDenies[1:2], requiredDenies[1:2]},
		{"first-form", requiredDenies[2:3], requiredDenies[2:3]},
		{"second-form", requiredDenies[3:4], requiredDenies[3:4]},
		{"role-mail-barrier", requiredDenies[4:5], requiredDenies[4:5]},
		{"every-subject", []string{">"}, requiredDenies},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			_, key := testnats.User(t)
			publish := core.Rules{Allow: row.allow}
			require.Equal(t, row.admits, core.AdmittedRequiredDenySubjects(&publish), "the row's user admits other subjects than it names")
			a := core.Authorization{Users: []core.User{{
				Name: "example-custom", NKey: key, HasSeed: true,
				Publish: &publish, Subscribe: &core.Rules{Allow: []string{"_INBOX.>"}},
			}}}
			require.NoError(t, a.Validate())
			text, err := a.Render(nil)
			require.NoError(t, err)
			users, err := core.ConfUsers([]byte(text))
			require.NoError(t, err)
			require.Len(t, users, 1)
			require.Equal(t, key, users[0].NKey)
			require.Equal(t, &core.Rules{Allow: row.allow}, users[0].Publish, "the render changed the user's publish rules")
			_, err = a.StartScript(nil, []string{"--jetstream"}, "/tmp/nats-server.conf")
			require.NoError(t, err)
		})
	}
}
