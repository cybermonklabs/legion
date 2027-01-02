package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"math/big"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sjawhar/envoy/dispatchlog"
	"github.com/sjawhar/envoy/envoybus/envoybustest"
	"github.com/sjawhar/envoy/internal/cmdtest"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/githubtest"
	"github.com/sjawhar/envoy/internal/logging"
	"github.com/sjawhar/envoy/internal/logtest"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

func buildTesterFile(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	job := filepath.Join(dir, "native.json")
	if err := os.WriteFile(job, []byte(`{"spec":{}}`), 0o644); err != nil {
		t.Fatal(err)
	}
	data, _ := json.Marshal(map[string]any{
		"namespace": "builds", "token_label": "example.invalid/run-token", "bucket": "bucket", "prefix": "out/legion/",
		"native_job_file": job, "manager": map[string]any{"server": "https://manager.example.invalid"},
		"workers": map[string]any{
			"dispatch":            map[string]any{"server": "https://worker.example.invalid"},
			"theorem-us-central1": map[string]any{"server": "https://second-worker.example.invalid"},
		},
	})
	path := filepath.Join(dir, "tester.json")
	if err := os.WriteFile(path, data, 0o644); err != nil {
		t.Fatal(err)
	}
	return path
}

func mapWithout(base map[string]string, keys ...string) map[string]string {
	out := make(map[string]string, len(base))
	for k, v := range base {
		out[k] = v
	}
	for _, k := range keys {
		delete(out, k)
	}
	return out
}

func azureEmbedWithoutKey(overrides map[string]string) map[string]string {
	return withOverrides(mapWithout(azureEmbedEnvironment(nil), "DISPATCH_AZURE_EMBED_KEY"), overrides)
}

type fileSettingCase struct {
	inMode                  func(overrides map[string]string) map[string]string
	outOfMode               func(overrides map[string]string) map[string]string
	outOfModeMissingRefusal string
	alwaysRead              bool
	validFileValue          string
	validBareValue          string
	checkFileWins           func(t *testing.T, boot bootConfig)
	checkNeitherSet         func(t *testing.T, boot bootConfig, err error)
}

var taggedFileSettingCases = map[string]fileSettingCase{}

func TestEachFileSettingRefusesABlankValueAtStart(t *testing.T) {
	t.Parallel()
	seedA, _ := testnats.User(t)
	seedB, _ := testnats.User(t)
	brokerCA := writeTestAuthority(t, t.TempDir())

	cases := map[string]fileSettingCase{
		"NATS_NKEY_SEED": {
			inMode: signInEnvironment,
			outOfMode: func(o map[string]string) map[string]string {
				return signInEnvironment(withOverrides(map[string]string{"DISPATCH_NATS_DISABLED": "1"}, o))
			},
			validFileValue: seedA,
			validBareValue: seedB,
			checkNeitherSet: func(t *testing.T, _ bootConfig, err error) {
				t.Helper()
				if err != nil {
					t.Fatalf("neither NATS_NKEY_SEED_FILE nor NATS_NKEY_SEED set: err = %v, want nil", err)
				}
			},
		},
		"ENVOY_MESSAGE_ID_KEY_FILE": {
			inMode: signInEnvironment,
			outOfMode: func(o map[string]string) map[string]string {
				return signInEnvironment(withOverrides(map[string]string{"DISPATCH_NATS_DISABLED": "1"}, o))
			},
			alwaysRead: true,
		},
		"NATS_SERVICE_TOKEN_FILE": {
			inMode: signInEnvironment,
			outOfMode: func(o map[string]string) map[string]string {
				return signInEnvironment(withOverrides(map[string]string{"DISPATCH_NATS_DISABLED": "1"}, o))
			},
		},
		"ENVOY_ACCOUNT_TOKEN_FILE": {
			inMode: signInEnvironment,
			outOfMode: func(o map[string]string) map[string]string {
				return signInEnvironment(withOverrides(map[string]string{"ENVOY_ACCOUNT_GOOGLE_AUDIENCE": "envoy-listener"}, o))
			},
			outOfModeMissingRefusal: "ENVOY_ACCOUNT_TOKEN_FILE and ENVOY_ACCOUNT_GOOGLE_AUDIENCE",
		},
		"DISPATCH_AGENT_SECRETS_ACCOUNT_TOKEN_FILE": {
			inMode: func(o map[string]string) map[string]string {
				return signInEnvironment(withOverrides(map[string]string{"DISPATCH_AGENT_SECRETS_URL": "https://broker.example"}, o))
			},
			outOfMode: signInEnvironment,
		},
		"DISPATCH_DECISION_MODEL_TOKEN_FILE": {
			inMode: func(o map[string]string) map[string]string {
				return signInEnvironment(withOverrides(map[string]string{"DISPATCH_DECISION_MODEL_ENDPOINT": "https://decide.example"}, o))
			},
			outOfMode:               signInEnvironment,
			outOfModeMissingRefusal: "DISPATCH_DECISION_MODEL_ENDPOINT is required when DISPATCH_DECISION_MODEL_TOKEN_FILE is set",
		},
		"DISPATCH_WEB_SEARCH_KEY_FILE": {inMode: signInEnvironment, outOfMode: signInEnvironment},
		"DISPATCH_AZURE_EMBED_KEY": {
			inMode:                  azureEmbedWithoutKey,
			outOfMode:               signInEnvironment,
			outOfModeMissingRefusal: "DISPATCH_AZURE_EMBED_KEY_FILE set, but DISPATCH_EMBEDDER is unset",
			validFileValue:          "file-azure-embed-key",
			validBareValue:          "bare-azure-embed-key",
			checkFileWins: func(t *testing.T, boot bootConfig) {
				t.Helper()
				if boot.Embedder.AzureKey != "file-azure-embed-key" {
					t.Fatalf("Embedder.AzureKey = %q, want file value to win over bare", boot.Embedder.AzureKey)
				}
			},
			checkNeitherSet: func(t *testing.T, _ bootConfig, err error) {
				t.Helper()
				if err == nil || !strings.Contains(err.Error(), "DISPATCH_EMBEDDER=azure needs a credential") {
					t.Fatalf("neither DISPATCH_AZURE_EMBED_KEY_FILE nor DISPATCH_AZURE_EMBED_KEY set: err = %v, want missing credential refusal", err)
				}
			},
		},
		"DISPATCH_AZURE_FEDERATED_TOKEN_FILE": {
			inMode: func(o map[string]string) map[string]string {
				base := mapWithout(azureKeylessEnvironment(nil), "DISPATCH_AZURE_FEDERATED_TOKEN_FILE")
				return withOverrides(base, o)
			},
			outOfMode:               signInEnvironment,
			outOfModeMissingRefusal: "DISPATCH_AZURE_FEDERATED_TOKEN_FILE set, but DISPATCH_EMBEDDER is not azure",
		},
		"DISPATCH_BROKER_CA_FILE": {
			inMode: func(o map[string]string) map[string]string {
				return signInEnvironment(withOverrides(map[string]string{
					"DISPATCH_BROKER_URL":       "https://secrets.internal.example",
					"DISPATCH_BROKER_PROXY_URL": "http://secrets.internal.example:3128",
				}, o))
			},
			outOfMode:               signInEnvironment,
			outOfModeMissingRefusal: "DISPATCH_BROKER_URL and DISPATCH_BROKER_PROXY_URL are unset",
		},
		"DISPATCH_BROKER_AWS_TOKEN_FILE": {
			inMode: func(o map[string]string) map[string]string {
				return signInEnvironment(withOverrides(map[string]string{
					"DISPATCH_BROKER_URL":       "https://secrets.internal.example",
					"DISPATCH_BROKER_PROXY_URL": "http://secrets.internal.example:3128",
					"DISPATCH_BROKER_CA_FILE":   brokerCA,
				}, o))
			},
			outOfMode: signInEnvironment,
		},
		"DISPATCH_COMMAND_BAR_MODEL_KEY_FILE": {
			inMode: func(o map[string]string) map[string]string {
				return signInEnvironment(withOverrides(mapWithout(anthropicGroup(commandBarModel, nil), commandBarModel+"KEY_FILE"), o))
			},
			outOfMode:               signInEnvironment,
			outOfModeMissingRefusal: "DISPATCH_COMMAND_BAR_MODEL_KEY_FILE set, but",
		},
		"DISPATCH_ASK_COMPARE_MODEL_KEY_FILE": {
			inMode: func(o map[string]string) map[string]string {
				return signInEnvironment(withOverrides(mapWithout(anthropicGroup(askCompareModel, nil), askCompareModel+"KEY_FILE"), o))
			},
			outOfMode:               signInEnvironment,
			outOfModeMissingRefusal: "DISPATCH_ASK_COMPARE_MODEL_KEY_FILE set, but",
		},
		"DISPATCH_REWRITE_DEFINE_MODEL_KEY_FILE": {
			inMode: func(o map[string]string) map[string]string {
				return signInEnvironment(withOverrides(mapWithout(anthropicGroup(rewriteDefineModel, nil), rewriteDefineModel+"KEY_FILE"), o))
			},
			outOfMode:               signInEnvironment,
			outOfModeMissingRefusal: "DISPATCH_REWRITE_DEFINE_MODEL_KEY_FILE set, but",
		},
		pushVAPIDSetting: {
			inMode:         signInEnvironment,
			outOfMode:      signInEnvironment,
			alwaysRead:     true,
			validFileValue: "AQEBAQEBAQEBAQEBAQEBAQEBAQEBAQEBAQEBAQEBAQE",
			validBareValue: "AgICAgICAgICAgICAgICAgICAgICAgICAgICAgICAgI",
			checkFileWins: func(t *testing.T, boot bootConfig) {
				t.Helper()
				if boot.Push.key == nil || boot.Push.key.D.Cmp(big.NewInt(0).SetBytes(bytes.Repeat([]byte{1}, 32))) != 0 {
					t.Fatalf("Push.key = %v, want the file's key to win over the bare one", boot.Push.key)
				}
			},
		},
		"DISPATCH_MERGE_BOT_BUILD_TESTER_FILE": {
			inMode: func(o map[string]string) map[string]string {
				return signInEnvironment(withOverrides(map[string]string{"DISPATCH_MERGE_BOT_NEW_STAGING_TESTER": "build"}, o))
			},
			outOfMode:  signInEnvironment,
			alwaysRead: true,
		},
		"DISPATCH_CLICKHOUSE_SCHEMA_PASSWORD": {
			inMode: func(o map[string]string) map[string]string {
				return signInEnvironment(withOverrides(clickHouseSettings, o))
			},
			outOfMode:      signInEnvironment,
			validFileValue: "file-clickhouse-password",
			validBareValue: "bare-clickhouse-password",
			checkFileWins: func(t *testing.T, boot bootConfig) {
				t.Helper()
				if boot.ClickHouse.Schema.Password != "file-clickhouse-password" {
					t.Fatalf("ClickHouse.Schema.Password = %q, want file value to win over bare", boot.ClickHouse.Schema.Password)
				}
			},
		},
		"DISPATCH_CLICKHOUSE_READ_USER": {
			inMode: func(o map[string]string) map[string]string {
				return signInEnvironment(withOverrides(clickHouseSettings, o))
			},
			outOfMode:               signInEnvironment,
			outOfModeMissingRefusal: "DISPATCH_CLICKHOUSE_READ_USER is read only beside DISPATCH_CLICKHOUSE_URL",
			validFileValue:          "file-clickhouse-reader",
			validBareValue:          "bare-clickhouse-reader",
			checkFileWins: func(t *testing.T, boot bootConfig) {
				t.Helper()
				if boot.ClickHouse.Read.User != "file-clickhouse-reader" {
					t.Fatalf("ClickHouse.Read.User = %q, want file value to win over bare", boot.ClickHouse.Read.User)
				}
			},
		},
		"DISPATCH_CLICKHOUSE_READ_PASSWORD": {
			inMode: func(o map[string]string) map[string]string {
				return signInEnvironment(withOverrides(withOverrides(clickHouseSettings, map[string]string{"DISPATCH_CLICKHOUSE_READ_USER": "legion_read"}), o))
			},
			outOfMode:      signInEnvironment,
			validFileValue: "file-clickhouse-read-password",
			validBareValue: "bare-clickhouse-read-password",
			checkFileWins: func(t *testing.T, boot bootConfig) {
				t.Helper()
				if boot.ClickHouse.Read.Password != "file-clickhouse-read-password" {
					t.Fatalf("ClickHouse.Read.Password = %q, want file value to win over bare", boot.ClickHouse.Read.Password)
				}
			},
		},
	}

	for name, tagged := range taggedFileSettingCases {
		if _, found := cases[name]; found {
			t.Fatalf("duplicate file setting case for %s", name)
		}
		cases[name] = tagged
	}

	var rows []setting
	for _, row := range settings() {
		isFileRow := row.File || strings.HasSuffix(row.Name, "_FILE")
		if isFileRow {
			rows = append(rows, row)
			if _, ok := cases[row.Name]; !ok {
				t.Errorf("%s is a file setting in settings.go but has no case here", row.Name)
			}
		} else if _, ok := cases[row.Name]; ok {
			t.Errorf("%s has a case here but is neither File: true nor *_FILE in settings.go", row.Name)
		}
	}
	for name := range cases {
		found := false
		for _, row := range rows {
			if row.Name == name {
				found = true
				break
			}
		}
		if !found {
			t.Errorf("case %s is not a file setting in settings.go", name)
		}
	}

	for _, row := range rows {
		tc, ok := cases[row.Name]
		if !ok {
			continue
		}
		fileVar := row.Name
		if row.File {
			fileVar = row.fileVariable()
		}
		t.Run(row.Name, func(t *testing.T) {
			t.Parallel()
			var validFile string
			switch row.Name {
			case "DISPATCH_BROKER_CA_FILE":
				validFile = brokerCA
			case "ENVOY_MESSAGE_ID_KEY_FILE":
				validFile = writeFile(t, "message-id-key", strings.Repeat("a", 64))
			case "DISPATCH_MERGE_BOT_BUILD_TESTER_FILE":
				validFile = buildTesterFile(t)
			default:
				value := tc.validFileValue
				if value == "" {
					value = "file-fixture"
				}
				validFile = writeFile(t, "valid-secret", "  "+value+"\n")
			}
			checkBlankFileSetting(t, fileVar, tc.inMode(map[string]string{fileVar: validFile}), []string{"", " \t"})
			checkBlankFileSetting(t, fileVar, tc.outOfMode(nil), []string{"", " "})
			checkRedeliveryBlankFileSetting(t, fileVar)
			missing := filepath.Join(t.TempDir(), "missing-out-of-mode")
			_, err := resolveBootConfig(envGetter(tc.outOfMode(map[string]string{fileVar: missing})))
			switch {
			case row.Name == dispatchAWSTokenSetting:
				if err == nil || strings.Contains(err.Error(), missing) {
					t.Fatalf("an AWS token path without an Airlock must refuse boot without exposing the path: %v", err)
				}
				boot, err := resolveBootConfig(envGetter(tc.inMode(map[string]string{fileVar: missing})))
				if err != nil || boot.MergeBotBroker.AWSTokenFile != missing {
					t.Fatalf("the same path with an Airlock must configure the token reader before the file exists: %v", err)
				}
			case tc.alwaysRead:
			case tc.outOfModeMissingRefusal == "":
				if err != nil {
					t.Errorf("out-of-mode %s=<missing>: err = %v, want nil (must not open file out-of-mode)", fileVar, err)
				}
			default:
				if err == nil || !strings.Contains(err.Error(), tc.outOfModeMissingRefusal) {
					t.Errorf("out-of-mode %s=<missing>: err = %v, want refusal %q", fileVar, err, tc.outOfModeMissingRefusal)
				} else if strings.Contains(err.Error(), "cannot be read") || strings.Contains(err.Error(), "does not exist") || strings.Contains(err.Error(), missing) {
					t.Errorf("out-of-mode %s=<missing>: err = %v, opened the file out-of-mode", fileVar, err)
				}
			}

			if !row.File {
				return
			}

			checkBlankFileSetting(t, row.Name, tc.inMode(map[string]string{row.Name: tc.validBareValue}), []string{"", " "})
			checkBlankFileSetting(t, row.Name, tc.outOfMode(nil), []string{"", " "})
			checkRedeliveryBlankFileSetting(t, row.Name)

			dirPath := t.TempDir()
			missingInMode := filepath.Join(t.TempDir(), "missing-secret")
			emptyFile := writeFile(t, "empty-secret", "")
			whitespaceFile := writeFile(t, "whitespace-secret", " \t\n")
			for _, bad := range []struct {
				label string
				path  string
				want  string
			}{
				{"missing file", missingInMode, fileVar + " names a file that cannot be read (it does not exist), and " + row.Name + " is not read in its place"},
				{"directory", dirPath, fileVar + " names a file that cannot be read (it is a directory), and " + row.Name + " is not read in its place"},
				{"empty file", emptyFile, fileVar + " names a file that is empty, and " + row.Name + " is not read in its place"},
				{"whitespace-only file", whitespaceFile, fileVar + " names a file that is empty, and " + row.Name + " is not read in its place"},
			} {
				t.Run(bad.label, func(t *testing.T) {
					for _, overrides := range []map[string]string{
						{fileVar: bad.path},
						{fileVar: bad.path, row.Name: tc.validBareValue},
					} {
						_, err := resolveBootConfig(envGetter(tc.inMode(overrides)))
						if err == nil || !strings.Contains(err.Error(), bad.want) {
							t.Errorf("%v: err = %v, want %q", overrides, err, bad.want)
							continue
						}
						if strings.Contains(err.Error(), bad.path) {
							t.Errorf("%v: err = %v prints the file path %q", overrides, err, bad.path)
						}
						if strings.Contains(err.Error(), tc.validBareValue) {
							t.Errorf("%v: err = %v prints the bare value", overrides, err)
						}
					}
				})
			}

			boot, err := resolveBootConfig(envGetter(tc.inMode(map[string]string{
				fileVar:  validFile,
				row.Name: tc.validBareValue,
			})))
			if err != nil {
				t.Errorf("valid file beside valid bare: err = %v, want nil", err)
			} else if tc.checkFileWins != nil {
				tc.checkFileWins(t, boot)
			}

			boot, err = resolveBootConfig(envGetter(tc.inMode(nil)))
			if tc.checkNeitherSet != nil {
				tc.checkNeitherSet(t, boot, err)
			}
		})
	}
}

func checkBlankFileSetting(t *testing.T, name string, repaired map[string]string, blanks []string) {
	t.Helper()
	for _, blank := range blanks {
		env := withOverrides(repaired, map[string]string{name: blank})
		boot, err := resolveBootConfig(envGetter(env))
		var problem *settingFileError
		if !errors.As(err, &problem) || problem.name != name || problem.class != "empty" || boot.DatabaseURL != "" {
			t.Errorf("%s=%q did not stop boot on the empty setting: %v", name, blank, err)
		}
	}
	boot, err := resolveBootConfig(envGetter(repaired))
	if err != nil || boot.DatabaseURL != repaired["DATABASE_URL"] {
		t.Fatalf("repairing %s did not resolve the boot configuration: %v", name, err)
	}
}

func checkRedeliveryBlankFileSetting(t *testing.T, name string) {
	t.Helper()
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer listener.Close()
	var connections atomic.Int32
	go func() {
		for {
			conn, err := listener.Accept()
			if err != nil {
				return
			}
			connections.Add(1)
			conn.Close()
		}
	}()
	env := map[string]string{"DATABASE_URL": "postgres://fixture@" + listener.Addr().String() + "/dispatch?sslmode=disable"}
	run := func() int {
		ctx, cancel := context.WithTimeout(t.Context(), 3*time.Second)
		defer cancel()
		var stdout, stderr bytes.Buffer
		return runSubcommand(ctx, []string{"redeliver-webhooks", "--since", "1h"}, envGetter(env), &stdout, &stderr)
	}
	for _, blank := range []string{"", " "} {
		env[name] = blank
		if code := run(); code != 2 || connections.Load() != 0 {
			t.Errorf("redeliver-webhooks with %s=%q exited %d after %d database connections, want a usage refusal before connecting",
				name, blank, code, connections.Load())
		}
	}
	delete(env, name)
	if code := run(); code != 1 || connections.Load() == 0 {
		t.Fatalf("redeliver-webhooks with %s unset exited %d after %d database connections, want the database error from the test socket",
			name, code, connections.Load())
	}
}

// NATS_NKEY_SEED_FILE and DISPATCH_AZURE_EMBED_KEY_FILE are both File: true settings and must
// receive the exact same refusal forms for blank values and empty files, with no path printed.
func TestTheSeedFileAndTheEmbedKeyFileGetOneAnswer(t *testing.T) {
	t.Parallel()
	normalize := func(msg, base string) string {
		return strings.ReplaceAll(msg, base, "<SETTING>")
	}

	t.Run("set but empty", func(t *testing.T) {
		_, seedErr := resolveBootConfig(bootEnvironment(map[string]string{"NATS_NKEY_SEED_FILE": ""}))
		_, embedErr := resolveBootConfig(envGetter(azureEmbedWithoutKey(map[string]string{"DISPATCH_AZURE_EMBED_KEY_FILE": ""})))
		if seedErr == nil || embedErr == nil {
			t.Fatalf("seedErr = %v, embedErr = %v; want both refused", seedErr, embedErr)
		}
		gotSeed := normalize(seedErr.Error(), "NATS_NKEY_SEED")
		gotEmbed := normalize(embedErr.Error(), "DISPATCH_AZURE_EMBED_KEY")
		if gotSeed != gotEmbed || gotSeed != "<SETTING>_FILE is set but empty" {
			t.Fatalf("seedErr = %q, embedErr = %q; want identical form %q", seedErr.Error(), embedErr.Error(), "<SETTING>_FILE is set but empty")
		}
	})

	t.Run("existing empty file", func(t *testing.T) {
		emptySeed := writeFile(t, "empty-seed", "")
		emptyKey := writeFile(t, "empty-key", "")
		_, seedErr := resolveBootConfig(bootEnvironment(map[string]string{"NATS_NKEY_SEED_FILE": emptySeed}))
		_, embedErr := resolveBootConfig(envGetter(azureEmbedWithoutKey(map[string]string{"DISPATCH_AZURE_EMBED_KEY_FILE": emptyKey})))
		if seedErr == nil || embedErr == nil {
			t.Fatalf("seedErr = %v, embedErr = %v; want both refused", seedErr, embedErr)
		}
		if strings.Contains(seedErr.Error(), emptySeed) {
			t.Errorf("seedErr = %q leaks path %q", seedErr.Error(), emptySeed)
		}
		if strings.Contains(embedErr.Error(), emptyKey) {
			t.Errorf("embedErr = %q leaks path %q", embedErr.Error(), emptyKey)
		}
		gotSeed := normalize(seedErr.Error(), "NATS_NKEY_SEED")
		gotEmbed := normalize(embedErr.Error(), "DISPATCH_AZURE_EMBED_KEY")
		const want = "<SETTING>_FILE names a file that is empty, and <SETTING> is not read in its place"
		if gotSeed != gotEmbed || gotSeed != want {
			t.Fatalf("seedErr = %q, embedErr = %q; want identical form %q", seedErr.Error(), embedErr.Error(), want)
		}
	})
}

//nolint:paralleltest // it adds a row to the package's NATS settings (natsSettings).
func TestASubcommandRefusesEachBlankNATSFileSettingInTheTable(t *testing.T) {
	const added = "NATS_EXAMPLE_FILE"
	declared := natsSettings.Settings
	t.Cleanup(func() { natsSettings.Settings = declared })
	natsSettings.Settings = append(slices.Clone(declared), setting{Name: added})
	for _, name := range []string{"NATS_NKEY_SEED_FILE", "NATS_NKEY_SEED", "NATS_SERVICE_TOKEN_FILE", added} {
		env := bootEnvironment(nil)
		env[added] = settingValue{}
		env[name] = settingValue{value: " ", set: true}
		_, err := subcommandBusCredential(env)
		if want := name + " is set but empty"; err == nil || err.Error() != want {
			t.Errorf("%s set to white space: err = %v, want %q", name, err, want)
		}
	}
}

// redeliver-webhooks reads NATS_NKEY_SEED_FILE once through Dispatch's settings table and hands
// the seed to the bus: an empty file produces Dispatch's refusal with no path in anything the
// subcommand writes, its log lines included, and a FIFO written once and closed connects as that
// user without blocking on a second read. It runs beside no other test, since the empty file's case
// replaces the process's default logger.
func TestRedeliverWebhooksHandsTheBusTheSeedItRead(t *testing.T) {
	seed, public := testnats.User(t)
	natsURL := testnats.StartNkeyAuthorized(t, public)
	database := storetest.Open(t)
	key, pemText := githubtest.Key(t)
	github := githubtest.NewWebhook(t, &key.PublicKey, "Iv1.redeliver-seed", nil)

	baseEnv := func(seedFile string) settingValues {
		return envGetter(map[string]string{
			"NATS_URLS":                natsURL,
			"DATABASE_URL":             database.Pool.Config().ConnString(),
			"XDG_CONFIG_HOME":          t.TempDir(),
			"DISPATCH_APP_CLIENT_ID":   "Iv1.redeliver-seed",
			"DISPATCH_APP_PEM_B64":     pemText,
			"DISPATCH_GITHUB_API_BASE": github.URL(),
			"NATS_NKEY_SEED_FILE":      seedFile,
		})
	}

	t.Run("empty seed file", func(t *testing.T) {
		emptyFile := writeFile(t, "empty.seed", "")
		var stdout, stderr, logged cmdtest.LockedBuffer
		logtest.SetDefault(t, slog.NewTextHandler(&logged, nil))
		code := runSubcommand(context.Background(), []string{"redeliver-webhooks", "--since", "1h"}, baseEnv(emptyFile), &stdout, &stderr)
		const want = "NATS_NKEY_SEED_FILE names a file that is empty, and NATS_NKEY_SEED is not read in its place"
		if code == 0 || !strings.Contains(stdout.String(), want) {
			t.Fatalf("redeliver-webhooks with empty seed file: exit %d, stdout %q, stderr %q; want non-zero exit and %q", code, stdout.String(), stderr.String(), want)
		}
		for name, written := range map[string]string{"stdout": stdout.String(), "stderr": stderr.String(), "log lines": logged.String()} {
			if strings.Contains(written, emptyFile) {
				t.Errorf("redeliver-webhooks wrote the seed file's path %q to its %s: %q", emptyFile, name, written)
			}
		}
	})

	t.Run("FIFO read once", func(t *testing.T) {
		fifoPath, written := fifoWrittenOnce(t, seed+"\n")
		github.Record(githubtest.Attempt{GUID: "guid-failed", Event: "check_run", Payload: []byte(`{}`)},
			"completed", 7, http.StatusServiceUnavailable, time.Now().Add(-time.Minute))
		var logged cmdtest.LockedBuffer
		logtest.SetDefault(t, logging.NewCloudHandler(&logged))

		type result struct {
			code   int
			stdout string
		}
		done := make(chan result, 1)
		natsLog := envoybustest.Logger(t)
		go func() {
			var stdout bytes.Buffer
			code := redeliverWebhooks(context.Background(), []string{"--since", "1h"}, baseEnv(fifoPath), &stdout, natsLog)
			done <- result{code: code, stdout: stdout.String()}
		}()
		res := testwait.Receive(t, "redeliver-webhooks to read the FIFO once and finish the sweep", done)
		written()
		if res.code != 0 {
			t.Fatalf("redeliver-webhooks over FIFO: exit %d, output %q; want 0", res.code, res.stdout)
		}
		const redelivered = "webhook redelivered"
		if !strings.Contains(res.stdout, "redeliver-webhooks: since=") || strings.Contains(res.stdout, redelivered) {
			t.Errorf("redeliver-webhooks' stdout is %q, want its report and no log line", res.stdout)
		}
		if !slices.ContainsFunc(dispatchlog.ServerLines(logged.String()), func(line dispatchlog.Line) bool { return line.Message == redelivered }) {
			t.Errorf("the log holds no %q line:\n%s", redelivered, logged.String())
		}
	})
}
