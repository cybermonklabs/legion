package daemon

import (
	"context"
	"os"
	"strings"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/runtime/fake"
	"github.com/sjawhar/legion/daemon/internal/runtime/tmux"
)

// A tmux daemon on dispatch_token_broker trades its own machine identity for a token of its own
// session, and no pane gets that token: a pane has no identity to trade, so its Dispatch bearer is
// the one dispatch_token_file holds. Boot writes the panes' token file from dispatch_token_file
// and plans no bearer for the daemon's own calls (plan.dispatchToken); every request the daemon's
// own client sends Dispatch, the boot's whoami and a read, carries the traded token under DPoP and
// never the panes' bearer; the panes' file never holds the traded token; and the environment every
// pane inherits (tmux.PaneEnvironment of the daemon's own) holds none of the machine identity the
// daemon trades: its kind, audience and account names, and its token file. AGENT_SECRETS_URL names
// the broker and no identity, and a pane keeps it, as it keeps it from an operator's shell.
func TestATmuxPanesDispatchBearerIsNeverTheDaemonsTradedToken(t *testing.T) {
	t.Parallel()
	const paneToken = "pane-dispatch-bearer-6d0e"
	broker := newCredentialBroker(t, mintsTheDaemonsToken)
	cfg := testConfig(t)
	dispatchServer := newCredentialDispatch(t, daemonWhoami(cfg.Project))
	cfg.DispatchURL, cfg.DispatchTokenBroker = dispatchServer.URL, true
	cfg.DispatchTokenFile = writeSecret(t, "dispatch-token", paneToken)
	identity := podIdentity(t, broker.url)
	identity["AGENT_SECRETS_MACHINE_AUDIENCE"] = "legion-broker-exchange"
	identity["AGENT_SECRETS_POOL_ACCOUNT"] = "legion-daemon@example.iam.gserviceaccount.com"
	identity["AGENT_SECRETS_POOL_AUDIENCE"] = "//iam.googleapis.com/pool"
	var extra []string
	for name, value := range identity {
		extra = append(extra, name+"="+value)
	}
	o := fakeRuntime(fake.NewRuntime(), &built{})
	o.environ = tmuxBootEnviron(cfg.StateDir, extra...)

	p, err := prepare(cfg, quietLogger(), o)
	if err != nil {
		t.Fatalf("prepare: %v", err)
	}
	if p.dispatchToken != "" {
		t.Fatalf("boot planned a Dispatch bearer for the daemon's own calls under dispatch_token_broker (the panes' bearer: %t), want none",
			p.dispatchToken == paneToken)
	}
	paneFile, err := os.ReadFile(runtime.SecretFilePath(cfg.StateDir, runtime.DispatchTokenFileName))
	if err != nil {
		t.Fatalf("read the panes' Dispatch token file: %v", err)
	}
	if got := strings.TrimSpace(string(paneFile)); got != paneToken {
		t.Errorf("the panes' Dispatch token file holds %q (the daemon's traded token: %t), want dispatch_token_file's bearer",
			got, got == daemonBrokerToken)
	}

	transport, err := settledDispatch(context.Background(), cfg, p.dispatchToken, getenvOf(identity), quietLogger())
	if err != nil {
		t.Fatalf("settle the daemon's Dispatch credential: %v", err)
	}
	if _, err := dispatch.New(cfg.DispatchURL, transport).ListIssues(context.Background(), cfg.Project, nil); err != nil {
		t.Fatalf("list the project's issues: %v", err)
	}
	requests := dispatchServer.received()
	if len(requests) != 2 {
		t.Errorf("Dispatch received %d requests, want the boot's whoami and the read", len(requests))
	}
	for _, request := range requests {
		if request.header.Get("Authorization") != "DPoP "+daemonBrokerToken || request.header.Get("DPoP") == "" {
			t.Errorf("%s %s carried Authorization %q and DPoP %q, want the traded token under DPoP beside a proof",
				request.method, request.target, request.header.Get("Authorization"), request.header.Get("DPoP"))
		}
	}
	if strings.TrimSpace(string(paneFile)) == daemonBrokerToken {
		t.Errorf("the panes' Dispatch token file holds the token the daemon traded for its own session")
	}

	pane := tmux.PaneEnvironment(o.environ, cfg.StateDir)
	for name := range identity {
		if value, ok := pane[name]; ok && name != "AGENT_SECRETS_URL" {
			t.Errorf("a pane inherits %s=%q, the daemon's own broker identity", name, value)
		}
	}
	if _, ok := pane["AGENT_SECRETS_URL"]; !ok {
		t.Errorf("a pane inherits no AGENT_SECRETS_URL from %q: the environment read is not the daemon's", o.environ)
	}
}
