package main

import (
	"bytes"
	"math/big"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/testnats"
)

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

// Each File: true row and each *_FILE row in settings follows the one blank rule: any of them
// (including the bare names of File: true rows) set in the environment to nothing but whitespace
// stops startup with "<NAME> is set but empty", before any mode branch and without opening any
// file; in-mode File: true rows read the file ahead of the bare value and refuse unreadable or
// empty files naming both variables and fileerr.Class, never the path or content.
func TestEachFileSettingRefusesABlankValueAtStart(t *testing.T) {
	t.Parallel()
	seedA, _ := testnats.User(t)
	seedB, _ := testnats.User(t)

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
			for _, blank := range []string{"", " \t"} {
				_, err := resolveBootConfig(envGetter(tc.inMode(map[string]string{fileVar: blank})))
				want := fileVar + " is set but empty"
				if err == nil || !strings.Contains(err.Error(), want) {
					t.Errorf("in-mode %s=%q: err = %v, want %q", fileVar, blank, err, want)
				}
			}

			for _, blank := range []string{"", " "} {
				_, err := resolveBootConfig(envGetter(tc.outOfMode(map[string]string{fileVar: blank})))
				want := fileVar + " is set but empty"
				if err == nil || !strings.Contains(err.Error(), want) {
					t.Errorf("out-of-mode %s=%q: err = %v, want %q", fileVar, blank, err, want)
				}
			}
			missing := filepath.Join(t.TempDir(), "missing-out-of-mode")
			_, err := resolveBootConfig(envGetter(tc.outOfMode(map[string]string{fileVar: missing})))
			switch {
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

			for _, blank := range []string{"", " "} {
				want := row.Name + " is set but empty"
				if _, err := resolveBootConfig(envGetter(tc.inMode(map[string]string{row.Name: blank}))); err == nil || !strings.Contains(err.Error(), want) {
					t.Errorf("in-mode %s=%q: err = %v, want %q", row.Name, blank, err, want)
				}
				if _, err := resolveBootConfig(envGetter(tc.outOfMode(map[string]string{row.Name: blank}))); err == nil || !strings.Contains(err.Error(), want) {
					t.Errorf("out-of-mode %s=%q: err = %v, want %q", row.Name, blank, err, want)
				}
			}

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

			validFile := writeFile(t, "valid-secret", "  "+tc.validFileValue+"\n")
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
