package aws_test

import (
	"testing"

	"github.com/stretchr/testify/require"

	envoyaws "github.com/cybermonklabs/legion/packages/envoy/infra/aws"
	envoynats "github.com/cybermonklabs/legion/packages/envoy/infra/nats"
)

func TestTheNatsServiceRefusesAProtectedSubjectBeforeRegistration(t *testing.T) {
	const key = "UCNPQVMRWOOJWCD7XDVLH6MEOVFBMTV4LAQSKZYROSETYJVFAWDMNKVA"
	for _, row := range []struct {
		name  string
		allow []string
	}{
		{"hold-barrier", []string{"notifications.envoy.hold.barrier"}},
		{"mailbox-hold-barrier", []string{"notifications.envoy.mailbox.hold.barrier"}},
		{"first-form", []string{"$JS.FC.KV_envoy_context_records.>"}},
		{"second-form", []string{"$JS.FC._.*.KV_envoy_context_records.>"}},
		{"every-subject", []string{">"}},
	} {
		t.Run(row.name, func(t *testing.T) {
			args := exampleArgs()
			args.Authorization.Users = append(args.Authorization.Users, envoyaws.UserArgs{
				Name: "example-custom", NKey: key, HasSeed: true,
				Publish:   &envoynats.RulesArgs{Allow: row.allow},
				Subscribe: &envoynats.RulesArgs{Allow: []string{"_INBOX.>"}},
			})
			mocks, _, err := run(t, args, true)
			require.ErrorContains(t, err, "every static user")
			require.ErrorContains(t, err, "users[4]")
			for _, resource := range mocks.Registrations() {
				require.NotContains(t, resource.Name, "example-nats", "the invalid grant must fail before registration")
			}
		})
	}
}
