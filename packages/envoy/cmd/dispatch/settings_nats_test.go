package main

import (
	"bytes"
	"context"
	"encoding/base64"
	"errors"
	"fmt"
	"log/slog"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/bus/bustest"
	"github.com/sjawhar/envoy/internal/dispatch/auth"
	"github.com/sjawhar/envoy/internal/dispatch/githubapp/githubapptest"
	"github.com/sjawhar/envoy/internal/dispatch/routes"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/jsapitap"
	"github.com/sjawhar/envoy/internal/logtest"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testport"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/testnatsstream"
)

var _ = declareSettingReaderCases(map[string]func(t *testing.T){
	// ENVOY_MACHINE_ID is required under DISPATCH_CI_LOOPS=intake and held to the listener's rule
	// wherever it is set, and it reaches the coverage view, whose replies come on its family.
	"ENVOY_MACHINE_ID": func(t *testing.T) {
		if boot := resolveWith(t, map[string]string{}); boot.NATSMachineID != "" {
			t.Errorf("ENVOY_MACHINE_ID unset in dispatch mode: NATSMachineID = %q, want empty", boot.NATSMachineID)
		}
		refusedWith(t, map[string]string{"DISPATCH_CI_LOOPS": "intake"}, "ENVOY_MACHINE_ID is required with DISPATCH_CI_LOOPS=intake")
		for _, loops := range []string{"intake", ""} {
			for _, invalid := range []string{"bad id", "a*b", "a>b", "a%2Eb"} {
				refusedWith(t, map[string]string{"DISPATCH_CI_LOOPS": loops, "ENVOY_MACHINE_ID": invalid}, fmt.Sprintf("ENVOY_MACHINE_ID %q", invalid))
			}
		}
		boot := resolveWith(t, map[string]string{"DISPATCH_CI_LOOPS": "intake", "ENVOY_MACHINE_ID": " dispatch.example.internal "})
		if boot.NATSMachineID != "dispatch.example.internal" {
			t.Fatalf("ENVOY_MACHINE_ID: NATSMachineID = %q, want dispatch.example.internal", boot.NATSMachineID)
		}
		if view := coverageAsks(&bus.Client{}, boot.NATSMachineID); view.replyPrefix != bus.IntakeCoverageReplyPrefix("dispatch.example.internal") || view.askSubject != bus.IntakeCoverageAskSubject {
			t.Errorf("the coverage view asks on %q with replies under %q, want %q and %q", view.askSubject, view.replyPrefix, bus.IntakeCoverageAskSubject, bus.IntakeCoverageReplyPrefix("dispatch.example.internal"))
		}
	},
	"NATS_URLS": func(t *testing.T) {
		if cfg, err := envoyJSON(t, map[string]string{"NATS_URLS": "nats://one:4222, nats://two:4222"}); err != nil || !slices.Equal(cfg.Envoy.NatsURLs, []string{"nats://one:4222", "nats://two:4222"}) {
			t.Errorf("set: %+v, %v; want the variable over envoy.json", cfg, err)
		}
		if cfg, err := envoyJSON(t, nil); err != nil || !slices.Equal(cfg.Envoy.NatsURLs, []string{"nats://from-envoy-json:4222"}) {
			t.Errorf("unset: %+v, %v; want envoy.json's envoy.natsUrls", cfg, err)
		}
		if _, err := envoyJSON(t, map[string]string{"NATS_URLS": ""}); err == nil || !strings.Contains(err.Error(), "NATS_URLS") {
			t.Errorf("set but empty: err = %v, want a refusal naming NATS_URLS", err)
		}
	},
	"ENVOY_ALLOW_REMOTE_NATS": func(t *testing.T) {
		const remote = "nats://nats.example:4222"
		if err := natsConnect(nil, remote); !errors.Is(err, bus.ErrRemoteNATS) {
			t.Errorf("unset: connect %s = %v, want a refusal", remote, err)
		}
		// Allowed, the connect goes on to the credential, which here fails before any dial.
		if err := natsConnect(map[string]string{"ENVOY_ALLOW_REMOTE_NATS": "1", "NATS_NKEY_SEED": "not a seed"}, remote); err == nil || errors.Is(err, bus.ErrRemoteNATS) || !strings.Contains(err.Error(), "NATS_NKEY_SEED") {
			t.Errorf("ENVOY_ALLOW_REMOTE_NATS=1: connect %s = %v, want it past the refusal", remote, err)
		}
		if _, err := resolveBootConfig(devSignInEnvironment(map[string]string{"ENVOY_ALLOW_REMOTE_NATS": "1"})); err == nil || !strings.Contains(err.Error(), "ENVOY_ALLOW_REMOTE_NATS") {
			t.Errorf("dev sign-in with ENVOY_ALLOW_REMOTE_NATS=1: err = %v, want a refusal naming it", err)
		}
	},
	"ENVOY_NATS_SOCKS5_PROXY": func(t *testing.T) {
		// With the reach opted in, the refusal is the address check's: a URL is not host:port.
		// The connect through a proxy the setting names is TestTheNATSSOCKS5ProxyCarriesTheConnect,
		// whose ten seconds of the bus's tries run beside the package's other tests.
		if err := natsConnect(map[string]string{"ENVOY_ALLOW_REMOTE_NATS": "1", "ENVOY_NATS_SOCKS5_PROXY": "socks5://127.0.0.1:1055"}, localNATS); err == nil || errors.Is(err, bus.ErrRemoteNATS) || !strings.Contains(err.Error(), "ENVOY_NATS_SOCKS5_PROXY") || !strings.Contains(err.Error(), "is a URL") {
			t.Errorf("ENVOY_NATS_SOCKS5_PROXY=socks5://127.0.0.1:1055: err = %v, want the address refused as a URL, naming the setting", err)
		}
	},
	"ENVOY_NATS_REPLICAS": func(t *testing.T) {
		if boot := resolveWith(t, nil); boot.NATSReplicas != 1 {
			t.Errorf("unset: NATSReplicas = %d, want 1", boot.NATSReplicas)
		}
		if boot := resolveWith(t, map[string]string{"ENVOY_NATS_REPLICAS": " 3 "}); boot.NATSReplicas != 3 {
			t.Errorf("NATSReplicas = %d, want 3", boot.NATSReplicas)
		}
		for _, value := range []string{"0", "-1", "6", "x"} {
			refusedWith(t, map[string]string{"ENVOY_NATS_REPLICAS": value}, fmt.Sprintf("invalid ENVOY_NATS_REPLICAS %q", value))
		}
		// The sweep and redeliver-webhooks both open the bucket. One server refuses more
		// than one copy; stream_replicas_test.go holds the equivalent raise on a cluster.
		_, url := testnats.Start(t)
		three := map[string]string{"ENVOY_NATS_REPLICAS": "3"}
		client := connectSettingsBus(t, url)
		key, pemText := githubapptest.Key(t)
		app := &auth.AppConfig{ClientID: replicasTestClientID, PEM: pemText}
		// The sweep's App client and redeliver-webhooks both read the GitHub rate limits
		// every process shares, so each needs the database that holds them.
		database := storetest.Open(t)
		sweeper, err := webhookSweeper(client, database, app, "", resolveWith(t, three).NATSReplicas)
		if err != nil {
			t.Fatalf("build the webhook sweeper: %v", err)
		}
		if _, err := sweeper.Open(t.Context()); err == nil || !strings.Contains(err.Error(), "ENVOY_NATS_REPLICAS=3: ") {
			t.Errorf("the redelivery bucket at ENVOY_NATS_REPLICAS=3 on one server: err = %v, want the server's refusal naming the setting", err)
		}
		github := githubapptest.NewWebhook(t, &key.PublicKey, replicasTestClientID, nil)
		for value, want := range map[string]string{"3": "ENVOY_NATS_REPLICAS=3: ", "6": `invalid ENVOY_NATS_REPLICAS "6"`} {
			var stdout logtest.Buffer
			var stderr bytes.Buffer
			code := runSubcommand(context.Background(), []string{"redeliver-webhooks", "--since", "1h", "--dry-run"}, envGetter(map[string]string{
				"NATS_URLS":                url,
				"DATABASE_URL":             database.Pool.Config().ConnString(),
				"XDG_CONFIG_HOME":          t.TempDir(),
				"DISPATCH_APP_CLIENT_ID":   replicasTestClientID,
				"DISPATCH_APP_PEM_B64":     pemText,
				"DISPATCH_GITHUB_API_BASE": github.URL(),
				"ENVOY_NATS_REPLICAS":      value,
			}), &stdout, &stderr)
			if code != 1 || !strings.Contains(stdout.String(), want) {
				t.Errorf("redeliver-webhooks with ENVOY_NATS_REPLICAS=%s on one server: exit %d, stdout %q; want 1 and %q", value, code, stdout.String(), want)
			}
		}
	},
	"ENVOY_STREAM_MAX_BYTES": func(t *testing.T) {
		log := &logtest.Recorder{}
		logtest.SetDefault(t, log)
		resolveWith(t, nil)
		if got := log.Records(); len(got) != 0 {
			t.Fatalf("an unset retired setting logged %v", got)
		}
		resolveWith(t, map[string]string{"ENVOY_STREAM_MAX_BYTES": "no longer a byte count"})
		got := log.Records()
		const want = "ENVOY_STREAM_MAX_BYTES is no longer read by Dispatch: the stream's byte limit is the listener's setting"
		if len(got) != 1 || got[0].Level != slog.LevelWarn || got[0].Message != want {
			t.Errorf("boot logged %v, want one warning: %s", got, want)
		}
	},
	"NATS_NKEY_SEED": func(t *testing.T) {
		if err := natsConnect(map[string]string{"NATS_NKEY_SEED": "not a seed"}, localNATS); err == nil || !strings.Contains(err.Error(), "NATS_NKEY_SEED does not hold a valid nkey seed") {
			t.Errorf("NATS_NKEY_SEED: err = %v, want the seed refused", err)
		}
		file := writeFile(t, "seed", "  not a seed either\n")
		if err := natsConnect(map[string]string{"NATS_NKEY_SEED_FILE": file, "NATS_NKEY_SEED": "not a seed"}, localNATS); err == nil || !strings.Contains(err.Error(), "NATS_NKEY_SEED_FILE ("+file+")") {
			t.Errorf("both set: err = %v, want the file to win", err)
		}
		if err := natsConnect(map[string]string{"NATS_NKEY_SEED_FILE": ""}, localNATS); err == nil || !strings.Contains(err.Error(), "NATS_NKEY_SEED_FILE is set but empty") {
			t.Errorf("NATS_NKEY_SEED_FILE set but empty: err = %v, want it refused", err)
		}
	},
	"NATS_SERVICE_TOKEN_FILE": func(t *testing.T) {
		// A token file that could not be read is named by the variable and the system's reason,
		// never its path: the path is where a person who pasted the token itself put it.
		missing := filepath.Join(t.TempDir(), "missing")
		err := natsConnect(map[string]string{"NATS_SERVICE_TOKEN_FILE": missing}, localNATS)
		if err == nil || !strings.Contains(err.Error(), "NATS_SERVICE_TOKEN_FILE names a service token file that could not be read: open: no such file or directory") || strings.Contains(err.Error(), missing) {
			t.Errorf("NATS_SERVICE_TOKEN_FILE: err = %v, want the missing token file refused by its variable and reason, not its path", err)
		}
		token := writeFile(t, "token", "a.b.c\n")
		if err := natsConnect(map[string]string{"NATS_SERVICE_TOKEN_FILE": token, "NATS_NKEY_SEED": "not a seed"}, localNATS); err == nil || !strings.Contains(err.Error(), "NATS_SERVICE_TOKEN_FILE and NATS_NKEY_SEED are both set") {
			t.Errorf("beside a seed: err = %v, want both named", err)
		}
	},
	"NATS_SERVICE_GOOGLE_AUDIENCE": func(t *testing.T) {
		if err := natsConnect(map[string]string{"NATS_SERVICE_GOOGLE_AUDIENCE": " "}, localNATS); err == nil || !strings.Contains(err.Error(), "NATS_SERVICE_GOOGLE_AUDIENCE is set but empty") {
			t.Errorf("NATS_SERVICE_GOOGLE_AUDIENCE: err = %v, want the empty audience refused", err)
		}
	},
	"DISPATCH_NATS_DISABLED": func(t *testing.T) {
		boot := resolveWith(t, map[string]string{"DISPATCH_NATS_DISABLED": "1"})
		if !boot.NATSDisabled {
			t.Error("DISPATCH_NATS_DISABLED=1: NATS on")
		}
		// No outbox runs without NATS, so no mention's send waits on events nothing will send.
		if options := appContextOptions(boot, routes.AppContextOptions{}); options.OutboxPublishes {
			t.Error("DISPATCH_NATS_DISABLED=1: the router is handed OutboxPublishes = true, want false")
		}
		boot = resolveWith(t, map[string]string{"DISPATCH_NATS_DISABLED": "true"})
		if boot.NATSDisabled {
			t.Error("DISPATCH_NATS_DISABLED=true: NATS off, want only 1 to turn it off")
		}
		if options := appContextOptions(boot, routes.AppContextOptions{}); !options.OutboxPublishes {
			t.Error("NATS on: the router is handed OutboxPublishes = false, want true: the outbox publishes, and a mention's send keeps its order behind the events it still owes")
		}
	},
	"DISPATCH_NATS_INBOX_PREFIX": func(t *testing.T) {
		// Its readers: the server's NATS clients, whose publisher's connect this is
		// (dispatchPublisherOptions, as main makes it), and redeliver-webhooks' client. Each names its
		// request replies under the prefix, so the one recorder of $JS.API.> holds its requests
		// there; unset, a client keeps NATS's _INBOX.
		_, url := testnats.Start(t)
		const server, sweep = "_INBOX_settings_server", "_INBOX_settings_sweep"
		recorder := testnats.RecordJSAPI(t, url, server, sweep, "_INBOX")
		readStreamAsPublisher(t, url, map[string]string{"DISPATCH_NATS_INBOX_PREFIX": server})
		key, pemText := githubapptest.Key(t)
		github := githubapptest.NewWebhook(t, &key.PublicKey, replicasTestClientID, nil)
		var stdout logtest.Buffer
		var stderr bytes.Buffer
		if code := runSubcommand(context.Background(), []string{"redeliver-webhooks", "--since", "1h", "--dry-run"}, envGetter(map[string]string{
			"NATS_URLS":                  url,
			"DATABASE_URL":               storetest.Open(t).Pool.Config().ConnString(),
			"XDG_CONFIG_HOME":            t.TempDir(),
			"DISPATCH_APP_CLIENT_ID":     replicasTestClientID,
			"DISPATCH_APP_PEM_B64":       base64.StdEncoding.EncodeToString([]byte(pemText)),
			"DISPATCH_GITHUB_API_BASE":   github.URL(),
			"DISPATCH_NATS_INBOX_PREFIX": sweep,
		}), &stdout, &stderr); code != 0 {
			t.Fatalf("redeliver-webhooks --dry-run with DISPATCH_NATS_INBOX_PREFIX=%s: exit %d\n%s%s", sweep, code, &stdout, &stderr)
		}
		if err := recorder.Flush(testwait.Context(t)); err != nil {
			t.Fatal(err)
		}
		if counts := recorder.Counts(); counts[server] == 0 || counts[sweep] == 0 || counts["_INBOX"] != 0 || counts[jsapitap.Unattributed] != 0 {
			t.Errorf("JetStream API requests by inbox prefix: %v; want the publisher's under %s and redeliver-webhooks' under %s, and none under another", counts, server, sweep)
		}
		readStreamAsPublisher(t, url, nil)
		if err := recorder.Flush(testwait.Context(t)); err != nil {
			t.Fatal(err)
		}
		if counts := recorder.Counts(); counts["_INBOX"] == 0 {
			t.Errorf("unset: JetStream API requests by inbox prefix: %v; want the publisher's under _INBOX", counts)
		}
	},
	"ENVOY_METRICS_ADDR": func(t *testing.T) {
		// Its reader is redeliver-webhooks, which binds the address its bank's /metrics is served on
		// (metrics.Serve) before it opens the database or connects: an address another socket holds
		// refuses the run naming the setting, and unset, empty or an address it binds, the run goes
		// on to the database, which nothing serves here. The serving itself is
		// TestTheRedeliverySweepCountsEveryJetStreamAPIRequestTheServerSaw's.
		taken, err := testport.ListenLoopback()
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = taken.Close() })
		run := func(values map[string]string) (int, string) {
			values["DATABASE_URL"] = "postgres://dispatch@127.0.0.1:1/nonexistent"
			var stdout logtest.Buffer
			var stderr bytes.Buffer
			code := runSubcommand(context.Background(), []string{"redeliver-webhooks", "--since", "1h"}, envGetter(values), &stdout, &stderr)
			return code, stdout.String() + stderr.String()
		}
		if code, out := run(map[string]string{"ENVOY_METRICS_ADDR": taken.Addr().String()}); code != 1 || !strings.Contains(out, "bind ENVOY_METRICS_ADDR") {
			t.Errorf("ENVOY_METRICS_ADDR=%s, an address another socket holds: exit %d, output %q; want 1 and a refusal naming the setting", taken.Addr(), code, out)
		}
		for _, values := range []map[string]string{{}, {"ENVOY_METRICS_ADDR": ""}, {"ENVOY_METRICS_ADDR": "127.0.0.1:0"}} {
			if code, out := run(values); code != 1 || !strings.Contains(out, "open database") || strings.Contains(out, "ENVOY_METRICS_ADDR") {
				t.Errorf("%v: exit %d, output %q; want 1 at the database the run opens next", values, code, out)
			}
		}
	},
})

func connectSettingsBus(t *testing.T, url string) *bus.Client {
	t.Helper()
	urls := []string{url}
	env := bootEnvironment(nil)
	bustest.ProvisionStream(t, urls, testnatsstream.Settings{Environment: env.lookup})
	client, err := bus.Connect(urls, bus.WithEnvironment(env.lookup))
	if err != nil {
		t.Fatalf("connect to the provisioned test bus: %v", err)
	}
	t.Cleanup(client.Close)
	return client
}

// readStreamAsPublisher connects as the server's publisher does (dispatchPublisherOptions), with
// the settings values over the boot environment, and makes the publisher's start read of the stream
// (checkStreamAtStart), one JetStream API request.
func readStreamAsPublisher(t *testing.T, url string, values map[string]string) {
	t.Helper()
	client, err := bus.Connect([]string{url}, dispatchPublisherOptions(bootEnvironment(values))...)
	if err != nil {
		t.Fatalf("connect as the publisher: %v", err)
	}
	defer client.Close()
	if !client.AwaitConnected(testwait.Context(t)) {
		t.Fatal("the publisher's client never connected")
	}
	if _, err := client.StreamExists(testwait.Context(t)); err != nil {
		t.Fatalf("the publisher's read of the stream: %v", err)
	}
}
