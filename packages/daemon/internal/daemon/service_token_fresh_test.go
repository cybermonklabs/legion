package daemon

import (
	"testing"
	"time"

	"github.com/sjawhar/envoy/consumernames"
	"github.com/sjawhar/legion/daemon/internal/natsauth"
	"github.com/sjawhar/legion/daemon/internal/testnkeys"
)

// A daemon whose NATS credential is its service token, the one the NATS auth service decides and so
// the one a grant held to its projects (natsgrant.WithinProjects) reaches, boots on fresh names:
// each generation's connection goes through the daemon's one dial (workflowRuntime.dial) and
// presents the token, as the daemon's own does. Behind the real NATS auth service (tokenHub), which
// refuses a connection that presents no token as no_credential, the fresh boot opens every durable
// of its table (natsgrant.DaemonConsumers), and the service is given the file's token at least once
// for the daemon's own connection and once for one generation of each durable. Each generation's
// connection is named <logical>/<generation> and then the daemon's build token ` legion@<commit>`,
// as the daemon's own connection's name ends in it (natsauth.ConnectionName). The fixed boot on
// the same token is the row's pass control: every call goes on the daemon's own connection, the
// one the dial hears. The control that fails is a generation dial that presents the seed alone
// (natsauth.Connect with the connection's seed, which the service token leaves empty): the auth
// service refuses it, and the fresh boot ends on "Authorization Violation". A generation dialled
// under its bare name, with no build token, fails the row naming that name.
func TestAFreshDaemonOnItsServiceTokenOpensEachGeneration(t *testing.T) {
	t.Parallel()
	project := daemonGrantConfig("").Project
	table := daemonGrantConsumers(t, project)
	for _, tc := range []struct {
		mode    consumernames.Mode
		minimum int
	}{
		{consumernames.ModeFixed, 1},
		{consumernames.ModeFresh, 1 + len(table)},
	} {
		t.Run(string(tc.mode), func(t *testing.T) {
			hub, _, _ := tokenHub(t, readServiceToken)
			token := testnkeys.ServiceToken(tokenAccount, time.Now().Add(time.Hour))
			cfg := daemonGrantConfig(hub.URL())
			cfg.ConsumerNames = tc.mode
			cfg.Revision = daemonGrantRevision
			credential, err := natsauth.DaemonCredential("", tokenFile(t, token), cfg.NatsURLs, "", lookup(nil))
			if err != nil {
				t.Fatalf("DaemonCredential of nats_daemon_service_token_file: %v", err)
			}
			nc, err := chooseNATSConnection(credential, "")
			if err != nil {
				t.Fatalf("chooseNATSConnection of the service token: %v", err)
			}
			logs := &syncBuffer{}
			w := grantWorkflow(t, logs)
			dialled := recordDials(w)
			if tc.mode == consumernames.ModeFresh {
				writeConvertedSentinel(t, w, cfg.Project)
			}
			if err := w.connect(t.Context(), cfg, nc); err != nil {
				t.Fatalf("the daemon on its service token, on %s names: %v\n%s\nthe auth service's log:\n%s", tc.mode, err, logs.String(), hub.ServiceLog())
			}
			defer w.closeNATS()
			given := hub.Tokens()
			if len(given) < tc.minimum {
				t.Fatalf("the auth service was given %d tokens on %s names, want at least %d: the daemon's own connection and each generation's", len(given), tc.mode, tc.minimum)
			}
			requirePresentedTheFilesToken(t, given, token)
			generations := withoutOwnConnection(t, dialled(), cfg)
			if tc.mode == consumernames.ModeFixed {
				if len(generations) > 0 {
					t.Fatalf("the fixed boot dialled %v beside the daemon's own connection, want none", generations)
				}
				return
			}
			requireGenerationConnections(t, generations, table, cfg.Revision)
		})
	}
}
