package main

import (
	"bytes"
	"context"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"

	"github.com/sjawhar/envoy/internal/cmdtest"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/githubtest"
	"github.com/sjawhar/envoy/internal/logtest"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

// mapWithout returns a copy of base with keys deleted.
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

// azureEmbedWithoutKey is an Azure embedder boot environment with neither credential form set,
// plus overrides.
func azureEmbedWithoutKey(overrides map[string]string) map[string]string {
	return withOverrides(mapWithout(azureEmbedEnvironment(nil), "DISPATCH_AZURE_EMBED_KEY"), overrides)
}

// Each File: true row and each *_FILE row in settings follows the one blank rule: any of them
// (including the bare names of File: true rows) set in the environment to nothing but whitespace
// stops startup with "<NAME> is set but empty", before any mode branch and without opening any
// file; in-mode File: true rows read the file ahead of the bare value and refuse unreadable or
// empty files naming both variables and fileerr.Class, never the path or content.
func TestEachFileSettingRefusesABlankValueAtStart(t *testing.T) {
	t.Parallel()
	seedA, _ := testnats.User(t)
	seedB, _ := testnats.User(t)

	type fileSettingCase struct {
		inMode                  func(overrides map[string]string) map[string]string
		outOfMode               func(overrides map[string]string) map[string]string
		outOfModeMissingRefusal string // empty means resolveBootConfig must succeed
		validFileValue          string
		validBareValue          string
		checkFileWins           func(t *testing.T, boot bootConfig)
		checkNeitherSet         func(t *testing.T, boot bootConfig, err error)
	}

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
		"DISPATCH_REWRITE_DEFINE_MODEL_KEY_FILE": {
			inMode: func(o map[string]string) map[string]string {
				return signInEnvironment(withOverrides(mapWithout(anthropicGroup(rewriteDefineModel, nil), rewriteDefineModel+"KEY_FILE"), o))
			},
			outOfMode:               signInEnvironment,
			outOfModeMissingRefusal: "DISPATCH_REWRITE_DEFINE_MODEL_KEY_FILE set, but",
		},
		"DISPATCH_TEST_MODELS_ANTHROPIC_KEY_FILE": {
			inMode: func(o map[string]string) map[string]string {
				return signInEnvironment(withOverrides(mapWithout(testModelsEnv(nil), "DISPATCH_TEST_MODELS_ANTHROPIC_KEY_FILE"), o))
			},
			outOfMode:               signInEnvironment,
			outOfModeMissingRefusal: "DISPATCH_TEST_MODELS_ANTHROPIC_KEY_FILE set, but DISPATCH_TEST_MODELS names no anthropic model",
		},
		"DISPATCH_TEST_GOING_FROZEN_SEARCH_FILE": {
			inMode: func(o map[string]string) map[string]string {
				return signInEnvironment(withOverrides(map[string]string{"DISPATCH_TEST_HOOKS": "1"}, o))
			},
			outOfMode:               signInEnvironment,
			outOfModeMissingRefusal: "DISPATCH_TEST_HOOKS=1 required with DISPATCH_TEST_GOING_FROZEN_SEARCH_FILE",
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

	// Inventory over the settings table: every File: true or *_FILE row must have a case, and
	// every case must be such a row.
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
			// In-mode: blank and whitespace-only fileVar refused with "<NAME> is set but empty".
			for _, blank := range []string{"", " \t"} {
				_, err := resolveBootConfig(envGetter(tc.inMode(map[string]string{fileVar: blank})))
				want := fileVar + " is set but empty"
				if err == nil || !strings.Contains(err.Error(), want) {
					t.Errorf("in-mode %s=%q: err = %v, want %q", fileVar, blank, err, want)
				}
			}

			// Out-of-mode: blank and whitespace-only fileVar refused even though the mode does not read it,
			// both in resolveBootConfig and at the start of redeliver-webhooks.
			for _, blank := range []string{"", " "} {
				_, err := resolveBootConfig(envGetter(tc.outOfMode(map[string]string{fileVar: blank})))
				want := fileVar + " is set but empty"
				if err == nil || !strings.Contains(err.Error(), want) {
					t.Errorf("out-of-mode %s=%q: err = %v, want %q", fileVar, blank, err, want)
				}
				var stdout, stderr bytes.Buffer
				if code := runSubcommand(context.Background(), []string{"redeliver-webhooks", "--since", "1h"}, envGetter(map[string]string{fileVar: blank}), &stdout, &stderr); code == 0 || !strings.Contains(stdout.String(), want) {
					t.Errorf("redeliver-webhooks %s=%q: exit %d, stdout %q; want non-zero exit and %q", fileVar, blank, code, stdout.String(), want)
				}
			}
			// Out-of-mode: pointer to a missing file must not open the file.
			missing := filepath.Join(t.TempDir(), "missing-out-of-mode")
			_, err := resolveBootConfig(envGetter(tc.outOfMode(map[string]string{fileVar: missing})))
			if tc.outOfModeMissingRefusal == "" {
				if err != nil {
					t.Errorf("out-of-mode %s=<missing>: err = %v, want nil (must not open file out-of-mode)", fileVar, err)
				}
			} else {
				if err == nil || !strings.Contains(err.Error(), tc.outOfModeMissingRefusal) {
					t.Errorf("out-of-mode %s=<missing>: err = %v, want refusal %q", fileVar, err, tc.outOfModeMissingRefusal)
				} else if strings.Contains(err.Error(), "cannot be read") || strings.Contains(err.Error(), "does not exist") || strings.Contains(err.Error(), missing) {
					t.Errorf("out-of-mode %s=<missing>: err = %v, opened the file out-of-mode", fileVar, err)
				}
			}

			if !row.File {
				return
			}

			// Bare variable set but blank: refused both in-mode, out-of-mode, and in redeliver-webhooks.
			for _, blank := range []string{"", " "} {
				want := row.Name + " is set but empty"
				if _, err := resolveBootConfig(envGetter(tc.inMode(map[string]string{row.Name: blank}))); err == nil || !strings.Contains(err.Error(), want) {
					t.Errorf("in-mode %s=%q: err = %v, want %q", row.Name, blank, err, want)
				}
				if _, err := resolveBootConfig(envGetter(tc.outOfMode(map[string]string{row.Name: blank}))); err == nil || !strings.Contains(err.Error(), want) {
					t.Errorf("out-of-mode %s=%q: err = %v, want %q", row.Name, blank, err, want)
				}
				var stdout, stderr bytes.Buffer
				if code := runSubcommand(context.Background(), []string{"redeliver-webhooks", "--since", "1h"}, envGetter(map[string]string{row.Name: blank}), &stdout, &stderr); code == 0 || !strings.Contains(stdout.String(), want) {
					t.Errorf("redeliver-webhooks %s=%q: exit %d, stdout %q; want non-zero exit and %q", row.Name, blank, code, stdout.String(), want)
				}
			}

			// File: true in-mode file read refusals: missing file, directory, empty file, whitespace-only file.
			// Never print path or bare content; never fall back to bare variable.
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
					// With bare unset and with bare valid: identical refusal, no path, no bare secret.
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

			// Pointer set to valid file + bare valid -> file wins.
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

			// Neither set -> unset.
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

// redeliver-webhooks reads NATS_NKEY_SEED_FILE once through Dispatch's settings table and hands
// the seed to the bus: an empty file produces Dispatch's refusal with no path in anything the
// subcommand writes, its log lines included, and a FIFO written once and closed connects as that
// user without blocking on a second read.
func TestRedeliverWebhooksHandsTheBusTheSeedItRead(t *testing.T) {
	// Not parallel: the empty seed file case reads the subcommand's log lines through the
	// process's default logger, which it replaces.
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
		fifoPath := filepath.Join(t.TempDir(), "seed.fifo")
		if err := syscall.Mkfifo(fifoPath, 0o600); err != nil {
			t.Fatalf("mkfifo: %v", err)
		}
		writeErr := make(chan error, 1)
		go func() {
			f, err := os.OpenFile(fifoPath, os.O_WRONLY, 0)
			if err != nil {
				writeErr <- err
				return
			}
			_, err = f.WriteString(seed + "\n")
			closeErr := f.Close()
			if err == nil {
				err = closeErr
			}
			writeErr <- err
		}()
		t.Cleanup(func() {
			// Unblock the writer goroutine if redeliver-webhooks returned before opening the FIFO.
			if r, err := os.OpenFile(fifoPath, os.O_RDONLY|syscall.O_NONBLOCK, 0); err == nil {
				_ = r.Close()
			}
		})

		type result struct {
			code   int
			stdout string
			stderr string
		}
		done := make(chan result, 1)
		go func() {
			var stdout, stderr bytes.Buffer
			code := runSubcommand(context.Background(), []string{"redeliver-webhooks", "--since", "1h"}, baseEnv(fifoPath), &stdout, &stderr)
			done <- result{code: code, stdout: stdout.String(), stderr: stderr.String()}
		}()
		res := testwait.Receive(t, "redeliver-webhooks to read the FIFO once and finish the sweep", done)
		if err := testwait.Receive(t, "FIFO writer to finish", writeErr); err != nil {
			t.Fatalf("write seed to FIFO: %v", err)
		}
		if res.code != 0 {
			t.Fatalf("redeliver-webhooks over FIFO: exit %d, stdout %q, stderr %q; want 0", res.code, res.stdout, res.stderr)
		}
	})
}
