package main

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/cistore"
	"github.com/sjawhar/envoy/internal/cmdtest"
	"github.com/sjawhar/envoy/internal/dispatch/auth"
	"github.com/sjawhar/envoy/internal/dispatch/cireconcile"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/githubtest"
	"github.com/sjawhar/envoy/internal/logging"
	"github.com/sjawhar/envoy/internal/logtest"
	"github.com/sjawhar/envoy/internal/testnats"
)

// Each integer setting of the server and its subcommands refuses a leading plus where the boot
// reads it, with the one refusal of the one integer parser: NAME="+…" (expected …), in the words
// of its row. Most cases start the server in the mode that reads the setting;
// DISPATCH_CANCEL_APP_ID and DISPATCH_APP_ID call the reader the boot calls for them (cancelApp,
// loadAppCredentials). Each case first takes the same value without the plus, so the plus is the
// one fault. The cases are an inventory of the settings table's integer rows: an integer row with
// no case fails, and so does a case whose row has no integer kind. The one exception is the
// verdict App's former name, DISPATCH_REVIEWER_APP_ID: a value the parser refuses is logged as a
// warning and kept as it was set, which matches no App, so a deployment that still sets the former
// name starts during the upgrade.
func TestEachIntegerSettingRefusesALeadingPlus(t *testing.T) {
	// Not parallel: the DISPATCH_REVIEWER_APP_ID case replaces the process's default logger
	// (logtest.SetDefault).
	integerRows := map[string]*integerRule{}
	for _, row := range settings() {
		if row.Integer != nil {
			integerRows[row.Name] = row.Integer
		}
	}
	refusal := func(name, value string) string {
		return fmt.Sprintf("%s=%q (expected %s)", name, value, integerRows[name].Expected)
	}
	// startsThenRefusesThePlus resolves the boot of env with name set to digits, which must start,
	// and then to "+" and digits, which must be refused at start in the parser's form.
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
		"DISPATCH_MAX_LIVE_ROOMS": func(t *testing.T) {
			startsThenRefusesThePlus(t, signInEnvironment(nil), "DISPATCH_MAX_LIVE_ROOMS", "5")
		},
		"DISPATCH_MAX_DOC_CONNECTIONS": func(t *testing.T) {
			startsThenRefusesThePlus(t, signInEnvironment(nil), "DISPATCH_MAX_DOC_CONNECTIONS", "5")
		},
		"DISPATCH_TEST_COVERAGE_FILL_FAILURES": func(t *testing.T) {
			startsThenRefusesThePlus(t, signInEnvironment(map[string]string{"DISPATCH_TEST_HOOKS": "1"}), "DISPATCH_TEST_COVERAGE_FILL_FAILURES", "1")
		},
		"DISPATCH_PORT": func(t *testing.T) {
			startsThenRefusesThePlus(t, signInEnvironment(nil), "DISPATCH_PORT", "8766")
			// Beside an inherited socket the set port is read by the same parser before it is
			// compared with the socket's own.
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
			startsThenRefusesThePlus(t, signInEnvironment(nil), bus.ReplicasEnvVar, "3")
			// redeliver-webhooks reads it for itself, for the bucket it opens, and refuses the plus
			// as the server does. The run without the plus opens its one-copy bucket on this one
			// server and lists the App's deliveries.
			database := storetest.Open(t)
			_, url := testnats.Start(t)
			key, pemText := githubtest.Key(t)
			github := githubtest.NewWebhook(t, &key.PublicKey, replicasTestClientID, nil)
			redeliver := func(value string) (int, string) {
				var stdout, stderr bytes.Buffer
				code := runSubcommand(context.Background(), []string{"redeliver-webhooks", "--since", "1h", "--dry-run"}, envGetter(map[string]string{
					"NATS_URLS":                url,
					"DATABASE_URL":             database.Pool.Config().ConnString(),
					"XDG_CONFIG_HOME":          t.TempDir(),
					"DISPATCH_APP_CLIENT_ID":   replicasTestClientID,
					"DISPATCH_APP_PEM_B64":     pemText,
					"DISPATCH_GITHUB_API_BASE": github.URL(),
					bus.ReplicasEnvVar:         value,
				}), &stdout, &stderr)
				return code, stdout.String()
			}
			if code, stdout := redeliver("1"); code != 0 {
				t.Fatalf("redeliver-webhooks with %s=1: exit %d, stdout %q; want 0, so that the plus below is the one fault", bus.ReplicasEnvVar, code, stdout)
			}
			if code, stdout := redeliver("+1"); code != 1 || !strings.Contains(stdout, "redeliver-webhooks: "+refusal(bus.ReplicasEnvVar, "+1")) {
				t.Errorf("redeliver-webhooks with %s=+1: exit %d, stdout %q; want 1 and a refusal holding %s", bus.ReplicasEnvVar, code, stdout, refusal(bus.ReplicasEnvVar, "+1"))
			}
		},
		"DISPATCH_TEST_HNSW_FREEZE_THRESHOLD": func(t *testing.T) {
			startsThenRefusesThePlus(t, signInEnvironment(map[string]string{"DISPATCH_TEST_HOOKS": "1"}), "DISPATCH_TEST_HNSW_FREEZE_THRESHOLD", "150000000")
		},
		"DISPATCH_TEST_POOL_BUDGET": func(t *testing.T) {
			startsThenRefusesThePlus(t, signInEnvironment(map[string]string{"DISPATCH_TEST_HOOKS": "1"}), "DISPATCH_TEST_POOL_BUDGET", strconv.Itoa(store.MinBudget()))
		},
		"DISPATCH_MEANING_FILL_WAL_BYTES_PER_SECOND": func(t *testing.T) {
			startsThenRefusesThePlus(t, signInEnvironment(nil), "DISPATCH_MEANING_FILL_WAL_BYTES_PER_SECOND", "2097152")
		},
		"DISPATCH_REWRITE_DEFINE_MODEL_TOKENS_PER_MINUTE": func(t *testing.T) {
			startsThenRefusesThePlus(t, signInEnvironment(azureGroup(rewriteDefineModel, nil)), rewriteDefineModel+"TOKENS_PER_MINUTE", "60000")
		},
		"DISPATCH_COMMAND_BAR_MODEL_TOKENS_PER_MINUTE": func(t *testing.T) {
			startsThenRefusesThePlus(t, signInEnvironment(anthropicGroup(commandBarModel, nil)), commandBarModel+"TOKENS_PER_MINUTE", "40000")
		},
		"DISPATCH_TEST_MODELS_AZURE_TOKENS_PER_MINUTE": func(t *testing.T) {
			startsThenRefusesThePlus(t, signInEnvironment(testModelsEnv(nil)), "DISPATCH_TEST_MODELS_AZURE_TOKENS_PER_MINUTE", "60000")
		},
		"DISPATCH_TEST_MODELS_ANTHROPIC_TOKENS_PER_MINUTE": func(t *testing.T) {
			startsThenRefusesThePlus(t, signInEnvironment(testModelsEnv(nil)), "DISPATCH_TEST_MODELS_ANTHROPIC_TOKENS_PER_MINUTE", "40000")
		},
		"DISPATCH_CANCEL_APP_ID": func(t *testing.T) {
			// Read where the boot reads the cancel App, from the DISPATCH_CANCEL_APP_* rows.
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
		"DISPATCH_MERGE_WINDOW_APPROVAL_APP_ID": func(t *testing.T) {
			startsThenRefusesThePlus(t, signInEnvironment(map[string]string{
				"DISPATCH_MERGE_WINDOW_REPOS":          "acme/widgets",
				"DISPATCH_MERGE_WINDOW_WORKER_URL":     "http://merge-window.example:8780",
				"DISPATCH_MERGE_WINDOW_APPROVAL_CHECK": "dispatch-approval",
			}), "DISPATCH_MERGE_WINDOW_APPROVAL_APP_ID", "123456")
		},
		"DISPATCH_APP_ID": func(t *testing.T) {
			// Read where the boot reads the App, from the DISPATCH_APP_* rows once
			// DISPATCH_APP_CLIENT_ID names one.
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
		"DISPATCH_REVIEWER_APP_ID": func(t *testing.T) {
			var logged cmdtest.LockedBuffer
			logtest.SetDefault(t, logging.NewCloudHandler(&logged))
			if boot := resolveWith(t, map[string]string{"DISPATCH_REVIEWER_APP_ID": "5"}); boot.VerdictAppID != "5" {
				t.Errorf("DISPATCH_REVIEWER_APP_ID=5: VerdictAppID = %q, want 5", boot.VerdictAppID)
			}
			start := len(logged.String())
			// The former name starts with the value the parser refuses, and keeps it as set.
			if boot := resolveWith(t, map[string]string{"DISPATCH_REVIEWER_APP_ID": "+5"}); boot.VerdictAppID != "+5" {
				t.Errorf("DISPATCH_REVIEWER_APP_ID=+5: VerdictAppID = %q, want +5, which matches no App", boot.VerdictAppID)
			}
			var warnings []string
			for _, line := range logtest.CloudLines(t, logged.String()[start:]) {
				if !strings.Contains(logtest.MemberText(line["message"]), "DISPATCH_REVIEWER_APP_ID") {
					continue
				}
				warnings = append(warnings, logtest.MemberText(line["severity"])+" value="+logtest.MemberText(line["value"]))
			}
			if !slices.Equal(warnings, []string{"WARNING value=+5"}) {
				t.Errorf("DISPATCH_REVIEWER_APP_ID=+5: lines naming the setting %q; want one WARNING line with value +5, in %q", warnings, logged.String()[start:])
			}
			// The kept value matches no App where the pass reads it: a pass built from +5 drops
			// the `tester` check run App 5 created, which a pass built from 5 records.
			if !reconcilePassRecordsTester(t, "5") {
				t.Error("the CI reconcile pass with VerdictAppID 5 did not record App 5's tester check run")
			}
			if reconcilePassRecordsTester(t, "+5") {
				t.Error("the CI reconcile pass with VerdictAppID +5 recorded App 5's tester check run; want it dropped: +5 matches no App")
			}
		},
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

// reconcilePassRecordsTester runs one CI reconcile pass, built as main builds it (ciReconciler)
// with verdict as its VerdictAppID, over one open pull request's head whose `tester` check run
// App 5 created, and answers whether the head's record holds that run. The pass records the head's
// `build` run of another App too, which the record must hold: without it, a record missing the
// tester run would be a head the pass never read rather than the verdict rule's drop.
func reconcilePassRecordsTester(t *testing.T, verdict string) bool {
	t.Helper()
	database := storetest.Open(t)
	seedCIReconcileHead(t, database)
	_, natsURL := testnats.Start(t)
	makeCIStateBucket(t, natsURL)
	github := startCIReconcileGitHubWithTester(t, "5")
	_, pemText := githubtest.Key(t)
	requests := newCIVerifyWatch()
	reconciler, err := ciReconciler(connectSettingsBus(t, natsURL), database,
		&auth.AppConfig{ClientID: "Iv1.reviewer", PEM: pemText}, github.URL, verdict, cireconcile.Interval, &registeredInstance{}, nil, requests)
	if err != nil || reconciler == nil {
		t.Fatalf("build the CI reconcile pass with VerdictAppID %q: %+v, %v", verdict, reconciler, err)
	}
	// Before the client connectSettingsBus made closes, as the shutdown ends it.
	t.Cleanup(func() { endCIVerifyWatch(requests.End, time.Time{}) })
	reconciler.Pass(t.Context())
	key := cistore.Key(ciReconcileOwner, ciReconcileName, "7", ciReconcileHeadSHA)
	entry, err := ciStateBucket(t, natsURL).Get(key)
	if err != nil {
		t.Fatalf("after the pass with VerdictAppID %q the CI bucket holds no record of %s: %v", verdict, key, err)
	}
	var state cistore.State
	if err := json.Unmarshal(entry.Value(), &state); err != nil {
		t.Fatalf("the record of %s does not decode: %v", key, err)
	}
	if build := state.Checks["build"]; uint64(build.CheckRunID) != 11 {
		t.Fatalf("after the pass with VerdictAppID %q the record of %s holds checks %+v; want build's run 11, which shows the pass read the head", verdict, key, state.Checks)
	}
	_, recorded := state.Checks["tester"]
	return recorded
}
