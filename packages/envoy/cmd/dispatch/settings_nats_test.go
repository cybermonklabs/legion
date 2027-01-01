package main

import (
	"errors"
	"fmt"
	"log/slog"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/envoybus/envoybustest"
	"github.com/sjawhar/envoy/internal/dispatch/auth"
	"github.com/sjawhar/envoy/internal/dispatch/config"
	"github.com/sjawhar/envoy/internal/dispatch/redeliver"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/githubtest"
	"github.com/sjawhar/envoy/internal/logtest"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/natscred"
	"github.com/sjawhar/envoy/natsurl"
	"github.com/sjawhar/envoy/testnatsstream"
)

var _ = declareSettingReaderCases(map[string]func(t *testing.T){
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
	config.NativeNATSURLsVariable: func(t *testing.T) {
		boot, err := resolveBootConfig(bootEnvironment(map[string]string{config.NativeNATSURLsVariable: "nats://one:4222, nats://two:4222"}))
		if err != nil || !slices.Equal(boot.NativeNATSURLs, []string{"nats://one:4222", "nats://two:4222"}) {
			t.Errorf("set: %v, %v; want both servers", boot.NativeNATSURLs, err)
		}
		if boot, err := resolveBootConfig(bootEnvironment(nil)); err != nil || boot.NativeNATSURLs != nil {
			t.Errorf("unset: %v, %v; want no second set", boot.NativeNATSURLs, err)
		}
	},
	"ENVOY_ALLOW_REMOTE_NATS": func(t *testing.T) {
		const remote = "nats://nats.example:4222"
		if err := natsConnect(t, nil, remote); !errors.Is(err, natsurl.ErrRemoteNATS) {
			t.Errorf("unset: connect %s = %v, want a refusal", remote, err)
		}
		if err := natsConnect(t, map[string]string{"ENVOY_ALLOW_REMOTE_NATS": "1", "NATS_NKEY_SEED": "not a seed"}, remote); err == nil || errors.Is(err, natsurl.ErrRemoteNATS) || !strings.Contains(err.Error(), "NATS_NKEY_SEED") {
			t.Errorf("ENVOY_ALLOW_REMOTE_NATS=1: connect %s = %v, want it past the refusal", remote, err)
		}
		if _, err := resolveBootConfig(devSignInEnvironment(map[string]string{"ENVOY_ALLOW_REMOTE_NATS": "1"})); err == nil || !strings.Contains(err.Error(), "ENVOY_ALLOW_REMOTE_NATS") {
			t.Errorf("dev sign-in with ENVOY_ALLOW_REMOTE_NATS=1: err = %v, want a refusal naming it", err)
		}
	},
	"ENVOY_NATS_SOCKS5_PROXY": func(t *testing.T) {
		if err := natsConnect(t, map[string]string{"ENVOY_ALLOW_REMOTE_NATS": "1", "ENVOY_NATS_SOCKS5_PROXY": "socks5://127.0.0.1:1055"}, localNATS); err == nil || errors.Is(err, natsurl.ErrRemoteNATS) || !strings.Contains(err.Error(), "ENVOY_NATS_SOCKS5_PROXY") || !strings.Contains(err.Error(), "is a URL") {
			t.Errorf("ENVOY_NATS_SOCKS5_PROXY=socks5://127.0.0.1:1055: err = %v, want the address refused as a URL, naming the setting", err)
		}
	},
	"ENVOY_MESSAGE_ID_KEY_FILE": func(t *testing.T) {
		path := writeFile(t, "public-message-id-key", strings.Repeat("a", 64))
		key, err := envoybustest.LoadMessageIDKey(envGetter(map[string]string{"ENVOY_MESSAGE_ID_KEY_FILE": path}).lookup)
		if err != nil || key == nil {
			t.Fatalf("configured key: key present = %t, err = %v", key != nil, err)
		}
		if got := key.Fingerprint(); got != "ffe054fe7ae0" {
			t.Errorf("configured key fingerprint = %q, want the public fixture's fingerprint", got)
		}
		key, err = envoybustest.LoadMessageIDKey(envGetter(nil).lookup)
		if err != nil || key != nil {
			t.Errorf("unset: key present = %t, err = %v; want no key and no error", key != nil, err)
		}
		malformed := strings.Repeat("!", 64)
		for _, disabled := range []string{"", "1"} {
			nats := map[string]string{"DISPATCH_NATS_DISABLED": disabled}
			for _, accepted := range []map[string]string{nil, {"ENVOY_MESSAGE_ID_KEY_FILE": path}} {
				if boot := resolveWith(t, withOverrides(nats, accepted)); boot.NATSDisabled != (disabled == "1") {
					t.Errorf("DISPATCH_NATS_DISABLED=%q with a key setting %t: NATSDisabled = %t", disabled, accepted != nil, boot.NATSDisabled)
				}
			}
			for name, broken := range map[string]string{
				"empty path": "",
				"missing":    filepath.Join(t.TempDir(), "missing-key"),
				"malformed":  writeFile(t, "malformed-key", malformed),
			} {
				_, err := resolveBootConfig(bootEnvironment(withOverrides(nats, map[string]string{"ENVOY_MESSAGE_ID_KEY_FILE": broken})))
				if err == nil || !strings.Contains(err.Error(), "ENVOY_MESSAGE_ID_KEY_FILE") {
					t.Errorf("DISPATCH_NATS_DISABLED=%q, %s: boot err = %v, want a refusal naming the setting", disabled, name, err)
				} else if broken != "" && strings.Contains(err.Error(), broken) || strings.Contains(err.Error(), malformed) {
					t.Errorf("DISPATCH_NATS_DISABLED=%q, %s: the refusal holds the key path or contents", disabled, name)
				}
			}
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
			refusedWith(t, map[string]string{"ENVOY_NATS_REPLICAS": value}, fmt.Sprintf("ENVOY_NATS_REPLICAS=%q (expected a whole number of copies from 1 to 5)", value))
		}
		_, url := testnats.Start(t)
		three := map[string]string{"ENVOY_NATS_REPLICAS": "3"}
		client := connectSettingsBus(t, url)
		key, pemText := githubtest.Key(t)
		app := &auth.AppConfig{ClientID: replicasTestClientID, PEM: pemText}
		database := storetest.Open(t)
		sweeper, err := webhookSweeper(client, database, app, "", resolveWith(t, three).NATSReplicas, "", 0, nil, nil)
		if err != nil {
			t.Fatalf("build the webhook sweeper: %v", err)
		}
		if _, err := sweeper.Open(t.Context()); err == nil || !strings.Contains(err.Error(), "ENVOY_NATS_REPLICAS=3: ") {
			t.Errorf("the redelivery bucket at ENVOY_NATS_REPLICAS=3 on one server: err = %v, want the server's refusal naming the setting", err)
		}
		github := githubtest.NewWebhook(t, &key.PublicKey, replicasTestClientID, nil)
		for value, want := range map[string]string{"3": "ENVOY_NATS_REPLICAS=3: ", "6": `ENVOY_NATS_REPLICAS="6" (expected a whole number of copies from 1 to 5)`} {
			var stdout logtest.Buffer
			code := redeliverWebhooks(t.Context(), []string{"--since", "1h", "--dry-run"}, envGetter(map[string]string{
				"NATS_URLS":                url,
				"DATABASE_URL":             database.Pool.Config().ConnString(),
				"XDG_CONFIG_HOME":          t.TempDir(),
				"DISPATCH_APP_CLIENT_ID":   replicasTestClientID,
				"DISPATCH_APP_PEM_B64":     pemText,
				"DISPATCH_GITHUB_API_BASE": github.URL(),
				"ENVOY_NATS_REPLICAS":      value,
			}), &stdout, envoybustest.Logger(t))
			if code != 1 || !strings.Contains(stdout.String(), want) {
				t.Errorf("redeliver-webhooks with ENVOY_NATS_REPLICAS=%s on one server: exit %d, stdout %q; want 1 and %q", value, code, stdout.String(), want)
			}
		}
	},
	"ENVOY_STREAM_MAX_BYTES": func(t *testing.T) {
		log := &logtest.Recorder{}
		logtest.SetDefault(t, log)
		slog.Info("unrelated background record")
		resolveWith(t, nil)
		for _, record := range log.Records() {
			if strings.Contains(record.Message, "ENVOY_STREAM_MAX_BYTES") {
				t.Fatalf("an unset retired setting logged %v", record)
			}
		}
		before := len(log.Records())
		slog.Info("unrelated background record")
		resolveWith(t, map[string]string{"ENVOY_STREAM_MAX_BYTES": "no longer a byte count"})
		var got []slog.Record
		for _, record := range log.Records()[before:] {
			if strings.Contains(record.Message, "ENVOY_STREAM_MAX_BYTES") {
				got = append(got, record)
			}
		}
		const want = "ENVOY_STREAM_MAX_BYTES is no longer read by Dispatch: the stream's byte limit is the listener's setting"
		if len(got) != 1 || got[0].Level != slog.LevelWarn || got[0].Message != want {
			t.Errorf("boot logged %v, want one warning: %s", got, want)
		}
	},
	"ENVOY_STREAMS_OPERATOR_MADE": func(t *testing.T) {
		if err := natsConnect(t, map[string]string{"ENVOY_STREAMS_OPERATOR_MADE": "yes"}, localNATS); err == nil || !strings.Contains(err.Error(), `invalid ENVOY_STREAMS_OPERATOR_MADE "yes"`) {
			t.Errorf("ENVOY_STREAMS_OPERATOR_MADE=yes: connect = %v, want the value refused by name", err)
		}
		_, url := testnats.Start(t)
		writes := testnats.WatchStreamWrites(t, url)
		env := bootEnvironment(map[string]string{"ENVOY_STREAMS_OPERATOR_MADE": "1"})
		log := slog.New(&logtest.Recorder{})
		options, err := serverClient("dispatch", env.lookup, natscred.Credential{}, envoybustest.WithLogger(log))
		if err != nil {
			t.Fatal(err)
		}
		client, err := envoybustest.Connect([]string{url}, options...)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(client.Close)
		if got, _ := checkStreamAtStart(t.Context(), client, clock.Real(), log); got != streamMissing {
			t.Errorf("ENVOY_STREAMS_OPERATOR_MADE=1: the start check returned %v, want a missing stream", got)
		}
		_, err = redeliver.OpenState(t.Context(), client.Connection(), client.JS(), 1)
		var notMade *envoybustest.StoreNotMadeError
		if !errors.Is(err, envoybustest.ErrStreamNotMade) || !errors.As(err, &notMade) || notMade.Stream != "KV_"+envoybustest.WebhookRedeliveryBucket || !notMade.ProcessMakesIt || notMade.Repair() == envoybustest.RepairBucketsCreate {
			t.Errorf("ENVOY_STREAMS_OPERATOR_MADE=1: the missing redelivery bucket returned %v, want a *envoybustest.StoreNotMadeError of the bucket, which the sweep makes with the variable unset, whose repair is no copied bucket's", err)
		}
		for _, stream := range []string{testnatsstream.NotificationsStream, "KV_" + envoybustest.WebhookRedeliveryBucket} {
			if _, err := client.JS().StreamInfo(stream); !errors.Is(err, natsgo.ErrStreamNotFound) {
				t.Errorf("ENVOY_STREAMS_OPERATOR_MADE=1: %s after Dispatch's start: %v, want none made", stream, err)
			}
		}
		if got := writes.Take(t); len(got) != 0 {
			t.Errorf("ENVOY_STREAMS_OPERATOR_MADE=1: Dispatch asked for stream writes: %v", got)
		}
		fixture := connectSettingsBus(t, url)
		envoybustest.OpenTestBucket(t, fixture, natsgo.KeyValueConfig{
			Bucket: envoybustest.WebhookRedeliveryBucket, TTL: 72 * time.Hour,
			Storage: natsgo.FileStorage, Replicas: 1,
		})
		writes.Take(t)
		if _, err := redeliver.OpenState(t.Context(), client.Connection(), client.JS(), 3); err != nil {
			t.Errorf("ENVOY_STREAMS_OPERATOR_MADE=1: opening the existing one-copy bucket at replica setting 3: %v", err)
		}
		client.Close()
		if got := writes.Take(t); len(got) != 0 {
			t.Errorf("ENVOY_STREAMS_OPERATOR_MADE=1: opening the existing bucket asked for stream writes: %v", got)
		}
	},
	"NATS_NKEY_SEED": func(t *testing.T) {
		if err := natsConnect(t, map[string]string{"NATS_NKEY_SEED": "not a seed"}, localNATS); err == nil || !strings.Contains(err.Error(), "NATS_NKEY_SEED does not hold a valid nkey seed") {
			t.Errorf("NATS_NKEY_SEED: err = %v, want the seed refused", err)
		}
		file := writeFile(t, "seed", "  not a seed either\n")
		if err := natsConnect(t, map[string]string{"NATS_NKEY_SEED_FILE": file, "NATS_NKEY_SEED": "not a seed"}, localNATS); err == nil || !strings.Contains(err.Error(), "NATS_NKEY_SEED_FILE does not hold a valid nkey seed") || strings.Contains(err.Error(), file) {
			t.Errorf("both set: err = %v, want the file to win, naming the variable alone and not the path", err)
		}
		if err := natsConnect(t, map[string]string{"NATS_NKEY_SEED_FILE": ""}, localNATS); err == nil || !strings.Contains(err.Error(), "NATS_NKEY_SEED_FILE is set but empty") {
			t.Errorf("NATS_NKEY_SEED_FILE set but empty: err = %v, want it refused", err)
		}
	},
	"NATS_SERVICE_TOKEN_FILE": func(t *testing.T) {
		missing := filepath.Join(t.TempDir(), "missing")
		err := natsConnect(t, map[string]string{"NATS_SERVICE_TOKEN_FILE": missing}, localNATS)
		if err == nil || !strings.Contains(err.Error(), "NATS_SERVICE_TOKEN_FILE names a service token file that could not be read: open: no such file or directory") || strings.Contains(err.Error(), missing) {
			t.Errorf("NATS_SERVICE_TOKEN_FILE: err = %v, want the missing token file refused by its variable and reason, not its path", err)
		}
		token := writeFile(t, "token", "a.b.c\n")
		if err := natsConnect(t, map[string]string{"NATS_SERVICE_TOKEN_FILE": token, "NATS_NKEY_SEED": "not a seed"}, localNATS); err == nil || !strings.Contains(err.Error(), "NATS_SERVICE_TOKEN_FILE and NATS_NKEY_SEED are both set") {
			t.Errorf("beside a seed: err = %v, want both named", err)
		}
	},
	"NATS_SERVICE_GOOGLE_AUDIENCE": func(t *testing.T) {
		if err := natsConnect(t, map[string]string{"NATS_SERVICE_GOOGLE_AUDIENCE": " "}, localNATS); err == nil || !strings.Contains(err.Error(), "NATS_SERVICE_GOOGLE_AUDIENCE is set but empty") {
			t.Errorf("NATS_SERVICE_GOOGLE_AUDIENCE: err = %v, want the empty audience refused", err)
		}
	},
	"DISPATCH_SESSION_COPY_FORM": TestTheSessionCopyFormIsOffUnlessOn,
	"DISPATCH_NATS_DISABLED": func(t *testing.T) {
		boot := resolveWith(t, map[string]string{"DISPATCH_NATS_DISABLED": "1"})
		if !boot.NATSDisabled {
			t.Error("DISPATCH_NATS_DISABLED=1: NATS on")
		}
		boot = resolveWith(t, map[string]string{"DISPATCH_NATS_DISABLED": "true"})
		if boot.NATSDisabled {
			t.Error("DISPATCH_NATS_DISABLED=true: NATS off, want only 1 to turn it off")
		}
	},
	machineIDSetting: func(t *testing.T) {
		if boot := resolveWith(t, map[string]string{machineIDSetting: " host.example "}); boot.MachineID != "host.example" {
			t.Errorf("%s: MachineID = %q, want the trimmed id", machineIDSetting, boot.MachineID)
		}
		if boot := resolveWith(t, map[string]string{machineIDSetting: " "}); boot.MachineID != "" {
			t.Errorf("%s blank: MachineID = %q, want none", machineIDSetting, boot.MachineID)
		}
		for id, refusal := range map[string]string{
			"dispatch.*":  " holds a wildcard",
			`host"1`:      " holds a double quote",
			"host\u200b1": " holds a double quote, a character that does not print",
			"host%2e1":    " holds '%'",
			"ci-repairs":  " makes the durable name listener-ci-repairs, which the CI repair reader owns",
		} {
			refusedWith(t, map[string]string{machineIDSetting: id}, machineIDSetting+refusal)
		}
		boot := resolveWith(t, map[string]string{roleDeliverySetting: "service", machineIDSetting: " a/b "})
		if got, want := boot.RoleCaller.Subject, "envoy.roles.v1.send.dispatch.a/b"; got != want {
			t.Errorf("%s: Dispatch asks the role service on %q, want %q", machineIDSetting, got, want)
		}
	},
	roleDeliverySetting: func(t *testing.T) {
		for value, want := range map[string]string{"": deliveryListener, "listener": deliveryListener, "service": roleDeliveryService} {
			if boot := resolveWith(t, map[string]string{roleDeliverySetting: value, machineIDSetting: "dispatch"}); boot.RoleDelivery != want {
				t.Errorf("%s=%q: RoleDelivery = %q, want %q", roleDeliverySetting, value, boot.RoleDelivery, want)
			}
		}
	},
	sessionDeliverySetting: func(t *testing.T) {
		for value, want := range map[string]string{"": deliveryListener, "listener": deliveryListener, "envoy": sessionDeliveryEnvoy} {
			if boot := resolveWith(t, map[string]string{sessionDeliverySetting: value, machineIDSetting: "dispatch"}); boot.SessionDelivery != want {
				t.Errorf("%s=%q: SessionDelivery = %q, want %q", sessionDeliverySetting, value, boot.SessionDelivery, want)
			}
		}
		refusedWith(t, map[string]string{sessionDeliverySetting: "envoy", "DISPATCH_NATS_DISABLED": "1", machineIDSetting: "dispatch"}, sessionDeliverySetting+"=envoy requires NATS")
	},
	nativeFollowersSetting: func(t *testing.T) {
		for value, want := range map[string]bool{"": false, "off": false, "on": true} {
			if boot := resolveWith(t, map[string]string{nativeFollowersSetting: value, sessionDeliverySetting: "envoy", machineIDSetting: "dispatch"}); boot.NativeFollowers != want {
				t.Errorf("%s=%q: NativeFollowers = %t, want %t", nativeFollowersSetting, value, boot.NativeFollowers, want)
			}
		}
		for _, delivery := range []string{"", "listener"} {
			_, err := resolveBootConfig(bootEnvironment(map[string]string{nativeFollowersSetting: "on", sessionDeliverySetting: delivery, machineIDSetting: "dispatch"}))
			if err == nil || !strings.Contains(err.Error(), nativeFollowersSetting) || !strings.Contains(err.Error(), sessionDeliverySetting) {
				t.Errorf("%s=on beside %s=%q: err = %v, want a refusal naming both", nativeFollowersSetting, sessionDeliverySetting, delivery, err)
			}
		}
		refusedWith(t, map[string]string{nativeFollowersSetting: "true", sessionDeliverySetting: "envoy", machineIDSetting: "dispatch"}, nativeFollowersSetting+`="true"`)
	},
})

func connectSettingsBus(t *testing.T, url string) *envoybustest.Client {
	t.Helper()
	urls := []string{url}
	env := bootEnvironment(nil)
	envoybustest.ProvisionStream(t, urls, testnatsstream.Settings{Environment: env.lookup})
	client, err := envoybustest.Connect(urls, envoybustest.WithEnvironment(env.lookup), envoybustest.WithLogger(envoybustest.Logger(t)))
	if err != nil {
		t.Fatalf("connect to the provisioned test bus: %v", err)
	}
	t.Cleanup(client.Close)
	return client
}
