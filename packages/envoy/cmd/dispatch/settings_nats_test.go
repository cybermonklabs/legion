package main

import (
	"errors"
	"log/slog"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/dispatch/routes"
	"github.com/sjawhar/envoy/internal/logtest"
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
	"ENVOY_NATS_REPLICAS":    retiredSettingCase("ENVOY_NATS_REPLICAS", "3"),
	"ENVOY_STREAM_MAX_BYTES": retiredSettingCase("ENVOY_STREAM_MAX_BYTES", "10GB"),
	"ENVOY_SESSION_MAX_AGE":  retiredSettingCase("ENVOY_SESSION_MAX_AGE", "90m"),
	"ENVOY_STREAMS_OPERATOR_MADE": func(t *testing.T) {
		retiredSettingCase("ENVOY_STREAMS_OPERATOR_MADE", "1")(t)
		// 0 asked for the owning mode, which no build runs, and any other value names no mode: both
		// refuse the start, naming the variable (bus.CheckStreamsOperatorMade).
		refusedWith(t, map[string]string{"ENVOY_STREAMS_OPERATOR_MADE": "0"}, "ENVOY_STREAMS_OPERATOR_MADE=0")
		refusedWith(t, map[string]string{"ENVOY_STREAMS_OPERATOR_MADE": "yes"}, `invalid ENVOY_STREAMS_OPERATOR_MADE "yes"`)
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
})

// retiredSettingCase is the reader case of a setting of the retired owning mode
// (bus.RetiredServingSettings): set to value, which a parser of the setting may refuse, it starts
// the server with the settings of a deployment that sets none (resolveBootConfig), and the start
// logs it exactly once as set and ignored, naming it (warnRetiredSettings).
func retiredSettingCase(name, value string) func(t *testing.T) {
	return func(t *testing.T) {
		if got, want := resolveWith(t, map[string]string{name: value}), resolveWith(t, nil); !reflect.DeepEqual(got, want) {
			t.Errorf("%s=%s: resolveBootConfig = %+v, want %+v, the settings of a deployment that sets none", name, value, got, want)
		}
		logged := &logtest.Buffer{}
		logtest.SetDefault(t, slog.NewJSONHandler(logged, nil))
		warnRetiredSettings(bootEnvironment(map[string]string{name: value}))
		if lines := strings.Count(logged.String(), name+" is set and ignored"); lines != 1 {
			t.Errorf("%s=%s: the start logged %d lines naming it as set and ignored, want 1:\n%s", name, value, lines, logged.String())
		}
		unset := &logtest.Buffer{}
		logtest.SetDefault(t, slog.NewJSONHandler(unset, nil))
		warnRetiredSettings(bootEnvironment(nil))
		if strings.Contains(unset.String(), name) {
			t.Errorf("%s unset: the start logged it:\n%s", name, unset.String())
		}
	}
}
