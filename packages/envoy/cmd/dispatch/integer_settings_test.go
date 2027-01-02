package main

import (
	"bytes"
	"fmt"
	"maps"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/envoybus"
	"github.com/sjawhar/envoy/envoybus/envoybustest"
	"github.com/sjawhar/envoy/internal/dispatch/auth"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/githubtest"
	"github.com/sjawhar/envoy/internal/testnats"
)

type integerSettingCase struct {
	beside map[string]string
	digits string
}

var taggedIntegerSettingCases = map[string]integerSettingCase{}

// Each integer setting of the server and its subcommands refuses a leading plus where the boot
// reads it, with the one refusal of the one integer parser: NAME="+…" (expected …), in the words
// of its row. Most cases start the server in the mode that reads the setting;
// DISPATCH_CANCEL_APP_ID and DISPATCH_APP_ID call the reader the boot calls for them (cancelApp,
// loadAppCredentials). Each case first takes the same value without the plus, so the plus is the
// one fault. The cases are an inventory of the settings table's integer rows: an integer row with
// no case fails, and so does a case whose row has no integer kind.
func TestEachIntegerSettingRefusesALeadingPlus(t *testing.T) {
	t.Parallel()
	integerRows := map[string]*integerRule{}
	for _, row := range settings() {
		if row.Integer != nil {
			integerRows[row.Name] = row.Integer
		}
	}
	refusal := func(name, value string) string {
		return fmt.Sprintf("%s=%q (expected %s)", name, value, integerRows[name].Expected)
	}
	startsThenRefusesThePlus := func(t *testing.T, env map[string]string, name, digits string) {
		t.Helper()
		env[name] = digits
		if _, err := resolveBootConfig(envGetter(env)); err != nil {
			t.Fatalf("%s=%s: resolveBootConfig = %v; want a start, so that the plus below is the one fault", name, digits, err)
		}
		env[name] = "+" + digits
		if _, err := resolveBootConfig(envGetter(env)); err == nil || !strings.Contains(err.Error(), refusal(name, env[name])) {
			t.Errorf("%s=%s: resolveBootConfig = %v; want a refusal at start holding %s", name, env[name], err, refusal(name, env[name]))
		}
	}
	cases := map[string]func(t *testing.T){
		"DISPATCH_MAX_DOC_CONNECTIONS": func(t *testing.T) {
			startsThenRefusesThePlus(t, signInEnvironment(nil), "DISPATCH_MAX_DOC_CONNECTIONS", "5")
		},
		"DISPATCH_OPEN_DOCUMENTS_LIMIT": func(t *testing.T) {
			startsThenRefusesThePlus(t, signInEnvironment(nil), "DISPATCH_OPEN_DOCUMENTS_LIMIT", "8589934592")
		},
		"DISPATCH_CONNECTION_BUDGET": func(t *testing.T) {
			startsThenRefusesThePlus(t, signInEnvironment(map[string]string{"DISPATCH_CONNECTION_PROCESSES": "1"}), "DISPATCH_CONNECTION_BUDGET", strconv.Itoa(store.ConnectionsPerProcess))
		},
		"DISPATCH_CONNECTION_PROCESSES": func(t *testing.T) {
			startsThenRefusesThePlus(t, signInEnvironment(map[string]string{"DISPATCH_CONNECTION_BUDGET": strconv.Itoa(store.ConnectionsPerProcess)}), "DISPATCH_CONNECTION_PROCESSES", "1")
		},
		"DISPATCH_PORT": func(t *testing.T) {
			startsThenRefusesThePlus(t, signInEnvironment(nil), "DISPATCH_PORT", "8766")
			descriptor, address := listeningFD(t, "tcp4", "127.0.0.1:0")
			startsThenRefusesThePlus(t, signInEnvironment(map[string]string{"DISPATCH_LISTEN_FD": descriptor}), "DISPATCH_PORT", strconv.Itoa(address.Port))
		},
		"DISPATCH_PPROF_PORT": func(t *testing.T) {
			startsThenRefusesThePlus(t, signInEnvironment(nil), "DISPATCH_PPROF_PORT", "6060")
		},
		"DISPATCH_LISTEN_FD": func(t *testing.T) {
			descriptor, _ := listeningFD(t, "tcp4", "127.0.0.1:0")
			startsThenRefusesThePlus(t, signInEnvironment(nil), "DISPATCH_LISTEN_FD", descriptor)
		},
		"ENVOY_NATS_REPLICAS": func(t *testing.T) {
			startsThenRefusesThePlus(t, signInEnvironment(nil), envoybus.ReplicasEnvVar, "3")
			database := storetest.Open(t)
			_, url := testnats.Start(t)
			key, pemText := githubtest.Key(t)
			github := githubtest.NewWebhook(t, &key.PublicKey, replicasTestClientID, nil)
			redeliver := func(value string) (int, string) {
				var stdout bytes.Buffer
				code := redeliverWebhooks(t.Context(), []string{"--since", "1h", "--dry-run"}, envGetter(map[string]string{
					"NATS_URLS":                url,
					"DATABASE_URL":             database.Pool.Config().ConnString(),
					"XDG_CONFIG_HOME":          t.TempDir(),
					"DISPATCH_APP_CLIENT_ID":   replicasTestClientID,
					"DISPATCH_APP_PEM_B64":     pemText,
					"DISPATCH_GITHUB_API_BASE": github.URL(),
					envoybus.ReplicasEnvVar:    value,
				}), &stdout, envoybustest.Logger(t))
				return code, stdout.String()
			}
			if code, stdout := redeliver("1"); code != 0 {
				t.Fatalf("redeliver-webhooks with %s=1: exit %d, stdout %q; want 0, so that the plus below is the one fault", envoybus.ReplicasEnvVar, code, stdout)
			}
			if code, stdout := redeliver("+1"); code != 1 || !strings.Contains(stdout, "redeliver-webhooks: "+refusal(envoybus.ReplicasEnvVar, "+1")) {
				t.Errorf("redeliver-webhooks with %s=+1: exit %d, stdout %q; want 1 and a refusal holding %s", envoybus.ReplicasEnvVar, code, stdout, refusal(envoybus.ReplicasEnvVar, "+1"))
			}
		},
		"DISPATCH_MEANING_FILL_WAL_BYTES_PER_SECOND": func(t *testing.T) {
			startsThenRefusesThePlus(t, signInEnvironment(nil), "DISPATCH_MEANING_FILL_WAL_BYTES_PER_SECOND", "2097152")
		},
		"DISPATCH_TEXT_FILL_WAL_BYTES_PER_SECOND": func(t *testing.T) {
			startsThenRefusesThePlus(t, signInEnvironment(nil), "DISPATCH_TEXT_FILL_WAL_BYTES_PER_SECOND", "2097152")
		},
		"DISPATCH_SEARCH_PAGES_WARM_BYTES": func(t *testing.T) {
			startsThenRefusesThePlus(t, signInEnvironment(nil), "DISPATCH_SEARCH_PAGES_WARM_BYTES", "107374182400")
		},
		"DISPATCH_MEANING_GRAPH_BUILD_CPUS": func(t *testing.T) {
			startsThenRefusesThePlus(t, signInEnvironment(nil), "DISPATCH_MEANING_GRAPH_BUILD_CPUS", "4")
		},
		"DISPATCH_MEANING_GRAPH_BUILD_WORKERS": func(t *testing.T) {
			startsThenRefusesThePlus(t, signInEnvironment(map[string]string{"DISPATCH_MEANING_GRAPH_BUILD_CPUS": "4"}), "DISPATCH_MEANING_GRAPH_BUILD_WORKERS", "3")
		},
		"DISPATCH_MEANING_PAGES_WARM_BYTES": func(t *testing.T) {
			startsThenRefusesThePlus(t, signInEnvironment(nil), "DISPATCH_MEANING_PAGES_WARM_BYTES", "107374182400")
		},
		"DISPATCH_MEANING_PREWARM_SESSIONS": func(t *testing.T) {
			startsThenRefusesThePlus(t, signInEnvironment(nil), "DISPATCH_MEANING_PREWARM_SESSIONS", "2")
		},
		meaningSlotsSetting: func(t *testing.T) {
			startsThenRefusesThePlus(t, signInEnvironment(nil), meaningSlotsSetting, "7")
		},
		"DISPATCH_TEXT_FILL_PAUSE_BACKENDS": func(t *testing.T) {
			startsThenRefusesThePlus(t, signInEnvironment(nil), "DISPATCH_TEXT_FILL_PAUSE_BACKENDS", "2")
		},
		"DISPATCH_SEARCH_COVERAGE_ITEMS_PER_MINUTE": func(t *testing.T) {
			startsThenRefusesThePlus(t, signInEnvironment(nil), "DISPATCH_SEARCH_COVERAGE_ITEMS_PER_MINUTE", "1782")
		},
		"DISPATCH_REWRITE_DEFINE_MODEL_TOKENS_PER_MINUTE": func(t *testing.T) {
			startsThenRefusesThePlus(t, signInEnvironment(azureGroup(rewriteDefineModel, nil)), rewriteDefineModel+"TOKENS_PER_MINUTE", "60000")
		},
		"DISPATCH_ASK_COMPARE_MODEL_TOKENS_PER_MINUTE": func(t *testing.T) {
			startsThenRefusesThePlus(t, signInEnvironment(anthropicGroup(askCompareModel, nil)), askCompareModel+"TOKENS_PER_MINUTE", "40000")
		},
		"DISPATCH_COMMAND_BAR_MODEL_TOKENS_PER_MINUTE": func(t *testing.T) {
			startsThenRefusesThePlus(t, signInEnvironment(anthropicGroup(commandBarModel, nil)), commandBarModel+"TOKENS_PER_MINUTE", "40000")
		},
		"DISPATCH_CANCEL_APP_ID": func(t *testing.T) {
			_, pem := githubtest.Key(t)
			load := func(value string) (*auth.AppConfig, error) {
				var problems settingProblems
				app := cancelApp(envGetter(cancelEnvironment(pem, map[string]string{"DISPATCH_CANCEL_APP_ID": value})), nil, &problems)
				return app, problems.first()
			}
			if app, err := load("4242"); err != nil || app == nil || app.ID != 4242 {
				t.Fatalf("DISPATCH_CANCEL_APP_ID=4242: app %+v, %v; want App 4242, so that the plus below is the one fault", app, err)
			}
			if app, err := load("+4242"); err == nil || !strings.Contains(err.Error(), refusal("DISPATCH_CANCEL_APP_ID", "+4242")) {
				t.Errorf("DISPATCH_CANCEL_APP_ID=+4242: app %+v, %v; want a refusal holding %s", app, err, refusal("DISPATCH_CANCEL_APP_ID", "+4242"))
			}
		},
		"DISPATCH_AZURE_EMBED_TOKENS_PER_MINUTE": func(t *testing.T) {
			startsThenRefusesThePlus(t, azureEmbedEnvironment(nil), "DISPATCH_AZURE_EMBED_TOKENS_PER_MINUTE", "300000")
		},
		"DISPATCH_APP_ID": func(t *testing.T) {
			load := func(value string) (*auth.AppConfig, error) {
				app, _, err := loadAppCredentials(envGetter(map[string]string{"DISPATCH_APP_CLIENT_ID": "Iv1.env", "DISPATCH_APP_ID": value}), t.TempDir())
				return app, err
			}
			if app, err := load("4242"); err != nil || app == nil || app.ID != 4242 {
				t.Fatalf("DISPATCH_APP_ID=4242: app %+v, %v; want App 4242, so that the plus below is the one fault", app, err)
			}
			if app, err := load("+4242"); err == nil || !strings.Contains(err.Error(), refusal("DISPATCH_APP_ID", "+4242")) {
				t.Errorf("DISPATCH_APP_ID=+4242: app %+v, %v; want a refusal holding %s", app, err, refusal("DISPATCH_APP_ID", "+4242"))
			}
		},
		"DISPATCH_VERDICT_APP_ID": func(t *testing.T) {
			startsThenRefusesThePlus(t, signInEnvironment(nil), "DISPATCH_VERDICT_APP_ID", "5341240")
		},
		"DISPATCH_DEPLOY_RECORDER_ORIGIN": func(t *testing.T) {
			startsThenRefusesThePlus(t, signInEnvironment(nil), "DISPATCH_DEPLOY_RECORDER_ORIGIN", "917360522")
		},
		"DISPATCH_OUTBOX_LANE_WINDOW": func(t *testing.T) {
			startsThenRefusesThePlus(t, signInEnvironment(nil), "DISPATCH_OUTBOX_LANE_WINDOW", "200")
		},
	}
	for _, pool := range poolSizeFields {
		cases[pool.setting] = func(t *testing.T) {
			startsThenRefusesThePlus(t, signInEnvironment(nil), pool.setting, "81")
		}
	}
	for name, tagged := range taggedIntegerSettingCases {
		if _, found := cases[name]; found {
			t.Fatalf("duplicate integer setting case for %s", name)
		}
		cases[name] = func(t *testing.T) {
			startsThenRefusesThePlus(t, signInEnvironment(tagged.beside), name, tagged.digits)
		}
	}
	for _, name := range slices.Sorted(maps.Keys(cases)) {
		if integerRows[name] == nil {
			t.Errorf("a case for %s, whose row of the settings table has no integer kind", name)
			continue
		}
		t.Run(name, cases[name])
	}
	for _, name := range slices.Sorted(maps.Keys(integerRows)) {
		if cases[name] == nil {
			t.Errorf("%s is an integer row of the settings table with no case here: add one that sets a leading plus in the mode that reads it", name)
		}
	}
}
