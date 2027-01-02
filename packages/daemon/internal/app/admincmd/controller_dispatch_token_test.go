package admincmd

import (
	"bytes"
	"context"
	"io/fs"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/daemon/internal/app/legiontest"
	"github.com/cybermonklabs/legion/packages/daemon/internal/clicmd"
	"github.com/cybermonklabs/legion/packages/envoy/cipheraddr"
	"github.com/cybermonklabs/legion/packages/envoy/cipherclient"
	"github.com/cybermonklabs/legion/packages/envoy/tlstimeout"
	"github.com/cybermonklabs/legion/packages/envoy/tlstimeout/tlstimeouttest"
)

var defaultTransport = http.DefaultTransport.(*http.Transport)

func (c *operatorMachine) provesAnIdentity(broker *legiontest.StubBroker) {
	c.t.Helper()
	projected := filepath.Join(c.dir, "projected-token")
	if err := os.WriteFile(projected, []byte("projected.service.account.token\n"), 0o600); err != nil {
		c.t.Fatal(err)
	}
	c.t.Setenv("AGENT_SECRETS_URL", broker.URL)
	c.t.Setenv("AGENT_SECRETS_MACHINE_IDENTITY", "kubernetes")
	c.t.Setenv("AGENT_SECRETS_MACHINE_TOKEN_FILE", projected)
	c.t.Setenv("AGENT_SECRETS_SESSION", "legion-demo-controller")
}

func TestAControllerOnTheBrokerRouteIsHandedNoBearerPointer(t *testing.T) {
	d := legiontest.NewControllerDaemon(t)
	c := newControllerStart(t, d, controllerOptions{dispatchBroker: true})
	broker := legiontest.NewStubBroker(t, "")
	c.provesAnIdentity(broker)
	t.Setenv("DISPATCH_TOKEN", "a-person-s-dispatch-token")
	t.Setenv("DISPATCH_TOKEN_FILE", filepath.Join(c.dir, "dispatch-token"))

	code, _, errb := c.run()
	if code != 0 {
		t.Fatalf("legion controller start = %d, stderr %q", code, errb)
	}
	for _, env := range []map[string]string{c.env(), c.probeEnv()} {
		for _, name := range []string{"DISPATCH_TOKEN_FILE", "DISPATCH_TOKEN"} {
			if value, set := env[name]; set {
				t.Errorf("%s = %q; a machine with an identity of its own is handed no bearer, and Dispatch refuses this token as one", name, value)
			}
		}
		if got := env["DISPATCH_URL"]; got != "https://dispatch.test" {
			t.Errorf("DISPATCH_URL = %q, want the configured Dispatch", got)
		}
		for name, want := range map[string]string{
			"AGENT_SECRETS_URL":                broker.URL,
			"AGENT_SECRETS_MACHINE_IDENTITY":   "kubernetes",
			"AGENT_SECRETS_MACHINE_TOKEN_FILE": filepath.Join(c.dir, "projected-token"),
			"AGENT_SECRETS_SESSION":            "legion-demo-controller",
		} {
			if got := env[name]; got != want {
				t.Errorf("%s = %q, want %q: the session trades for its own credential", name, got, want)
			}
		}
		for name, value := range env {
			if strings.Contains(value, legiontest.ControllerBrokerToken) {
				t.Errorf("%s carries the broker's access token", name)
			}
		}
	}

	if _, err := os.Stat(filepath.Join(c.defaultDir, "secrets", "dispatch-token")); !os.IsNotExist(err) {
		t.Errorf("a Dispatch token file exists (%v); the session's credential is never written down", err)
	}
	if _, err := os.Stat(filepath.Join(c.defaultDir, "dispatch-token.log")); !os.IsNotExist(err) {
		t.Errorf("a Dispatch token renewal log exists (%v); this process renews nothing", err)
	}
	if err := filepath.WalkDir(c.defaultDir, func(path string, entry fs.DirEntry, err error) error {
		if err != nil || entry.IsDir() {
			return err
		}
		body, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		if strings.Contains(string(body), legiontest.ControllerBrokerToken) {
			t.Errorf("%s holds the broker's access token", path)
		}
		return nil
	}); err != nil {
		t.Fatalf("walk the state directory: %v", err)
	}
	if trades := broker.Trades.Load(); trades != 1 {
		t.Errorf("the start made %d trades, want the one that proves this machine can hold a credential", trades)
	}
	asked := broker.TradedSessions()
	if len(asked) != 1 || !strings.HasPrefix(asked[0], "legion-controller-start-") || asked[0] == "legion-demo-controller" {
		t.Errorf("the check traded under %q, want one name of its own beginning legion-controller-start-", asked)
	}
	if declined := broker.TradedLauncherCredential(); len(declined) != 1 || declined[0] != "false" {
		t.Errorf("the check's trade sent launcher_credential %q, want one trade sending \"false\"", declined)
	}
}

//nolint:paralleltest // it sets environment variables of the whole process (operatorMachine.provesAnIdentity); it sets the package variable stdinIsTerminal (newControllerStart).
func TestAnEntryThatFixesASessionRefusesTheControllerStart(t *testing.T) {
	d := legiontest.NewControllerDaemon(t)
	c := newControllerStart(t, d, controllerOptions{dispatchBroker: true})
	c.provesAnIdentity(legiontest.NewStubBrokerFixingASession(t, "", "legion-demo-controller"))

	c.refused("tokens name the session legion-demo-controller")
	c.wantNoSecretRequest()
	if c.launched() {
		t.Error("Oh My Pi was launched for a controller whose every Dispatch write the broker refuses")
	}
}

//nolint:paralleltest // it sets environment variables of the whole process (operatorMachine.provesAnIdentity); it sets the package variable stdinIsTerminal (newControllerStart).
func TestAnOperatorsWrittenTokenDoesNotShadowTheControllersBrokerRoute(t *testing.T) {
	d := legiontest.NewControllerDaemon(t)
	c := newControllerStart(t, d, controllerOptions{dispatchBroker: true})
	c.provesAnIdentity(legiontest.NewStubBroker(t, ""))
	configDir := filepath.Join(c.home, ".config", "legion")
	if err := os.MkdirAll(configDir, 0o700); err != nil {
		t.Fatal(err)
	}
	written := `{"dispatch":{"serverUrl":"https://dispatch.test","token":"a-person-s-dispatch-token"}}` + "\n"
	if err := os.WriteFile(filepath.Join(configDir, "envoy.json"), []byte(written), 0o600); err != nil {
		t.Fatal(err)
	}

	code, _, errb := c.run()
	if code != 0 {
		t.Fatalf("legion controller start = %d, stderr %q", code, errb)
	}
	for _, env := range []map[string]string{c.env(), c.probeEnv()} {
		if got := env["HOME"]; got != c.home {
			t.Errorf("HOME = %q, want the operator's %q", got, c.home)
		}
		if got := env["DISPATCH_TOKEN_BROKER"]; got != "1" {
			t.Errorf("DISPATCH_TOKEN_BROKER = %q, want 1: without it the envoy.json in %s writes Dispatch as the operator", got, configDir)
		}
		for _, name := range []string{"DISPATCH_TOKEN_FILE", "DISPATCH_TOKEN"} {
			if value, set := env[name]; set {
				t.Errorf("%s = %q; this session trades for its own credential", name, value)
			}
		}
	}
}

//nolint:paralleltest // it sets environment variables of the whole process (operatorMachine.provesAnIdentity); it sets the package variable stdinIsTerminal (newControllerStart).
func TestABrokerThatRefusesThisMachineRefusesTheStartBeforeTheMint(t *testing.T) {
	d := legiontest.NewControllerDaemon(t)
	c := newControllerStart(t, d, controllerOptions{dispatchBroker: true})
	c.provesAnIdentity(legiontest.NewStubBroker(t, "the fleet is listed with no session of its own, so the request names one"))

	c.refused("is listed with no session of its own")
	c.wantNoSecretRequest()
	if c.launched() {
		t.Error("Oh My Pi was launched for a controller that can write nothing to Dispatch")
	}
}

func TestControllerStartPrintsNoPartOfTheBrokerURLCredential(t *testing.T) {
	const user, password, query, fragment = "demouser7q", "demopass9z-not-a-secret", "demoquery4m", "demofrag8w"
	withUser := func(base string) string {
		return strings.Replace(base, "://", "://"+user+":"+password+"@", 1)
	}
	withQuery := func(base string) string { return base + "/?sig=" + query + "#" + fragment }
	for _, row := range []struct {
		name       string
		address    func(stub string) string
		refusal    string
		code       int
		named      string
		trades     int64
		wordsPrint bool
	}{
		{"a user name and password, the broker mints", withUser, "", 0, "is this machine's own: ", 1, false},
		{"a query and a fragment, the broker mints", withQuery, "", 0, "is this machine's own: ", 1, false},
		{"all four, the broker refuses", func(stub string) string { return withQuery(withUser(stub)) },
			"the fleet is listed with no session of its own", 1, "cannot be minted at ", 1, false},
		{"none, the broker refuses", func(stub string) string { return stub },
			"the fleet is listed with no session of its own", 1, "cannot be minted at ", 1, true},
		{"all four, no broker answers", func(string) string { return withQuery(withUser("http://127.0.0.1:1")) },
			"", 1, "cannot be minted at ", 0, false},
		{"none, the broker mints", func(stub string) string { return stub }, "", 0, "is this machine's own: ", 1, false},
	} {
		t.Run(row.name, func(t *testing.T) {
			d := legiontest.NewControllerDaemon(t)
			c := newControllerStart(t, d, controllerOptions{dispatchBroker: true})
			broker := legiontest.NewStubBroker(t, row.refusal)
			c.provesAnIdentity(broker)
			address := row.address(broker.URL)
			t.Setenv("AGENT_SECRETS_URL", address)

			code, out, errb := c.run()
			if code != row.code {
				t.Fatalf("legion controller start = %d, want %d; stderr %q", code, row.code, errb)
			}
			if got := broker.Trades.Load(); got != row.trades {
				t.Errorf("the stub broker saw %d trades, want %d: the trade goes to the address as configured", got, row.trades)
			}
			shown := cipheraddr.New(address).String()
			if address == broker.URL && shown != address {
				t.Fatalf("cipheraddr prints the clean address %q as %q", address, shown)
			}
			if !strings.Contains(errb, row.named+shown) {
				t.Errorf("stderr %q does not name the broker as %q", errb, row.named+shown)
			}
			switch {
			case row.refusal == "":
			case row.wordsPrint && !strings.Contains(errb, row.refusal):
				t.Errorf("stderr %q does not carry the broker's own words %q, which a clean address prints whole", errb, row.refusal)
			case !row.wordsPrint && strings.Contains(errb, row.refusal):
				t.Errorf("stderr %q carries the broker's own words %q beside an address that holds a credential", errb, row.refusal)
			}
			for _, part := range []string{user, password, query, fragment} {
				if strings.Contains(out, part) || strings.Contains(errb, part) {
					t.Errorf("legion controller start printed %q of AGENT_SECRETS_URL: stdout %q, stderr %q", part, out, errb)
				}
			}
		})
	}
}

func TestControllerStartsBrokerTradeRecordsATLSHandshakeTimeout(t *testing.T) {
	host := tlstimeouttest.Silent(t)
	broker := "https://" + host
	const subjectToken = "projected.service.account.token"
	projected := filepath.Join(t.TempDir(), "projected-token")
	if err := os.WriteFile(projected, []byte(subjectToken+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("AGENT_SECRETS_URL", broker)
	t.Setenv("AGENT_SECRETS_MACHINE_IDENTITY", "kubernetes")
	t.Setenv("AGENT_SECRETS_MACHINE_TOKEN_FILE", projected)
	t.Setenv("AGENT_SECRETS_SESSION", "legion-demo-controller")
	stamps, bound := clicmd.TLSTimeoutStampDir, clicmd.TLSTimeoutBound
	clicmd.TLSTimeoutStampDir, clicmd.TLSTimeoutBound = filepath.Join(t.TempDir(), "stamps"), time.Second
	t.Cleanup(func() { clicmd.TLSTimeoutStampDir, clicmd.TLSTimeoutBound = stamps, bound })
	t.Cleanup(func() { cipherclient.SetTransport(nil) })
	handshake := defaultTransport.TLSHandshakeTimeout
	defaultTransport.TLSHandshakeTimeout = 100 * time.Millisecond
	t.Cleanup(func() { defaultTransport.TLSHandshakeTimeout = handshake })

	var stderr bytes.Buffer
	err := controllerDispatchBroker(context.Background(), &stderr)
	shown := cipheraddr.New(broker).String()
	if err == nil || !strings.Contains(err.Error(), "the controller's Dispatch credential cannot be minted at "+shown) || !tlstimeout.IsTimeout(err) {
		t.Errorf("controllerDispatchBroker = %v, want the start refused naming the broker %s for net/http's TLS handshake timeout", err, shown)
	}
	written := stderr.String()
	if strings.Count(written, "\n") != 1 || !strings.HasPrefix(written, "legion: tls handshake timeout recorded: host="+host+" event=handshake_timeout ") {
		t.Errorf("the start wrote %q, want one record line naming legion, host=%s and event=handshake_timeout", written, host)
	}
	for _, word := range []string{subjectToken, "DPoP", "/v1", "oauth"} {
		if strings.Contains(written, word) {
			t.Errorf("the record holds %q of the trade: %q", word, written)
		}
	}
}

func TestABrokerRouteWithNoBrokerRefusesTheStart(t *testing.T) {
	d := legiontest.NewControllerDaemon(t)
	c := newControllerStart(t, d, controllerOptions{dispatchBroker: true})
	c.provesAnIdentity(legiontest.NewStubBroker(t, ""))
	t.Setenv("AGENT_SECRETS_URL", "")

	c.refused("must name the secrets broker it proves it to")
	c.wantNoSecretRequest()
}

func TestABrokerRouteOnAMachineThatProvesNothingRefusesTheStart(t *testing.T) {
	d := legiontest.NewControllerDaemon(t)
	c := newControllerStart(t, d, controllerOptions{dispatchBroker: true})
	t.Setenv("AGENT_SECRETS_MACHINE_IDENTITY", "")

	c.refused("dispatch_token_broker is set, so the controller's Dispatch credential is this machine's own identity, and AGENT_SECRETS_MACHINE_IDENTITY names none")
	c.wantNoSecretRequest()
}

//nolint:paralleltest // it sets environment variables of the whole process (newControllerStart); it sets the package variable stdinIsTerminal (newControllerStart).
func TestADispatchURLWithNoCredentialRefusesTheStart(t *testing.T) {
	d := legiontest.NewControllerDaemon(t)
	c := newControllerStart(t, d, controllerOptions{lines: []string{
		"project: " + legiontest.ControllerProject, "daemon_url: " + d.URL, "operator_token_file: ./operator-token",
		"envoy_url: http://envoy.test:9020", "nats_urls: [nats://a:4222]",
		"dispatch_url: https://dispatch.test",
	}})

	c.refused("dispatch_url is configured with no Dispatch credential: set dispatch_token_file to the bearer's file, or dispatch_token_broker: true where this machine proves an identity of its own and the controller's session trades it at the secrets broker")
	c.wantNoSecretRequest()
}
