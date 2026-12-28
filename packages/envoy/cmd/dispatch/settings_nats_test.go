package main

import (
	"errors"
	"log/slog"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/bus/bustest"
	"github.com/sjawhar/envoy/internal/logtest"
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
	"ENVOY_ALLOW_REMOTE_NATS": func(t *testing.T) {
		const remote = "nats://nats.example:4222"
		if err := natsConnect(nil, remote); !errors.Is(err, bus.ErrRemoteNATS) {
			t.Errorf("unset: connect %s = %v, want a refusal", remote, err)
		}
		if err := natsConnect(map[string]string{"ENVOY_ALLOW_REMOTE_NATS": "1", "NATS_NKEY_SEED": "not a seed"}, remote); err == nil || errors.Is(err, bus.ErrRemoteNATS) || !strings.Contains(err.Error(), "NATS_NKEY_SEED") {
			t.Errorf("ENVOY_ALLOW_REMOTE_NATS=1: connect %s = %v, want it past the refusal", remote, err)
		}
		if _, err := resolveBootConfig(devSignInEnvironment(map[string]string{"ENVOY_ALLOW_REMOTE_NATS": "1"})); err == nil || !strings.Contains(err.Error(), "ENVOY_ALLOW_REMOTE_NATS") {
			t.Errorf("dev sign-in with ENVOY_ALLOW_REMOTE_NATS=1: err = %v, want a refusal naming it", err)
		}
	},
	"ENVOY_NATS_SOCKS5_PROXY": func(t *testing.T) {
		if err := natsConnect(map[string]string{"ENVOY_ALLOW_REMOTE_NATS": "1", "ENVOY_NATS_SOCKS5_PROXY": "socks5://127.0.0.1:1055"}, localNATS); err == nil || errors.Is(err, bus.ErrRemoteNATS) || !strings.Contains(err.Error(), "ENVOY_NATS_SOCKS5_PROXY") || !strings.Contains(err.Error(), "is a URL") {
			t.Errorf("ENVOY_NATS_SOCKS5_PROXY=socks5://127.0.0.1:1055: err = %v, want the address refused as a URL, naming the setting", err)
		}
	},
	"ENVOY_NATS_REPLICAS": func(t *testing.T) {
		log := &logtest.Recorder{}
		logtest.SetDefault(t, log)
		slog.Info("unrelated background record")
		resolveWith(t, nil)
		for _, record := range log.Records() {
			if strings.Contains(record.Message, "ENVOY_NATS_REPLICAS") {
				t.Fatalf("an unset retired setting logged %v", record)
			}
		}
		before := len(log.Records())
		slog.Info("unrelated background record")
		resolveWith(t, map[string]string{"ENVOY_NATS_REPLICAS": "6"})
		var got []slog.Record
		for _, record := range log.Records()[before:] {
			if strings.Contains(record.Message, "ENVOY_NATS_REPLICAS") {
				got = append(got, record)
			}
		}
		const want = "ENVOY_NATS_REPLICAS is no longer read by Dispatch: Dispatch creates and raises no bucket; the replica count is the listener's setting"
		if len(got) != 1 || got[0].Level != slog.LevelWarn || got[0].Message != want {
			t.Errorf("boot logged %v, want one warning: %s", got, want)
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
		for _, id := range []string{"dispatch.*", `host"1`, "host\u200b1"} {
			refusedWith(t, map[string]string{machineIDSetting: id}, machineIDSetting+" holds a wildcard")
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
