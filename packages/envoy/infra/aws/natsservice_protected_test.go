package aws_test

import (
	"strconv"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"

	envoyaws "github.com/cybermonklabs/legion/packages/envoy/infra/aws"
	envoynats "github.com/cybermonklabs/legion/packages/envoy/infra/nats"
)

// Only the hub components refuse a static user that admits a subject every static user of a hub
// must be refused (gcp's TestTheHubRefusesAUserThatAdmitsAProtectedSubject); aws:NatsService's
// authorization, which core.Authorization validates and renders, refuses none. A user whose
// publish allows a stream barrier, a flow-control form of the context records or every subject
// passes Validate, registers, and reaches the NATS container's start script under its key with
// that allow.
func TestTheNatsServiceHoldsNoHubRefusal(t *testing.T) {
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
			require.NoError(t, args.Validate())
			command := natsCommand(t, args)
			require.Len(t, command, 1)
			script, ok := command[0].(string)
			require.True(t, ok, "the NATS container's command is %T", command[0])
			var line string
			for _, l := range strings.Split(script, "\n") {
				if strings.Contains(l, strconv.Quote(key)) {
					line = l
				}
			}
			require.NotEmpty(t, line, "the start script renders no user under the key")
			for _, subject := range row.allow {
				require.Contains(t, line, strconv.Quote(subject), "the rendered user does not allow %s", subject)
			}
		})
	}
}
