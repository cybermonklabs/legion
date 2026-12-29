package daemon

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/cybermonklabs/legion/packages/daemon/internal/api"
	"github.com/cybermonklabs/legion/packages/daemon/internal/claim"
	"github.com/cybermonklabs/legion/packages/daemon/internal/leakguard"
	"github.com/cybermonklabs/legion/packages/daemon/internal/leakguard/leakguardtest"
	"github.com/cybermonklabs/legion/packages/daemon/internal/runtime"
	"github.com/cybermonklabs/legion/packages/daemon/internal/runtime/fake"
	"github.com/cybermonklabs/legion/packages/daemon/internal/testlog"
)

var privateNameRulesNamers = []string{"private_name_rules_file", leakguard.RulesFileVar}

const namedRulesPrefix = "daemon: the deployment's private-name rules are "

func namedRulesLine(path, content string) string {
	sum := sha256.Sum256([]byte(content))
	return fmt.Sprintf(namedRulesPrefix+"%s (sha256 %s, %d rules), handed to every launch",
		path, hex.EncodeToString(sum[:]), strings.Count(content, "[[rules]]"))
}

func rulesLines(t *testing.T, log, named string) (none, anyNamed, exactly int) {
	t.Helper()
	for line := range strings.Lines(log) {
		var entry struct {
			Msg string `json:"msg"`
		}
		if err := json.Unmarshal([]byte(line), &entry); err != nil {
			t.Fatalf("a log line that is no JSON: %q: %v", line, err)
		}
		switch {
		case entry.Msg == privateNameRulesNone:
			none++
		case strings.HasPrefix(entry.Msg, namedRulesPrefix):
			anyNamed++
			if entry.Msg == named {
				exactly++
			}
		}
	}
	return none, anyNamed, exactly
}

func TestBootRefusesAPrivateNameRuleFileItCannotUse(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name    string
		content string
		want    string
	}{
		{name: "a missing file", want: "{named} names {file}, which could not be opened: no such file or directory"},
		{name: "a file one byte past the bound", content: leakguardtest.PaddedTo(leakguardtest.Rules, leakguard.MaxRulesFile+1),
			want: "{named} names {file}, which is longer than 262144 bytes"},
		{name: "a file that is no TOML", content: "title = = [\n",
			want: "{named} names {file}, which is no private-name rule file the guard can run: the rules are not TOML"},
		{name: "an [extend] section", content: leakguardtest.Rules + "\n[extend]\nuseDefault = true\n",
			want: "{named} names {file}, which is no private-name rule file the guard can run: the rules hold an [extend] section"},
		{name: "no rule", content: "title = \"no rules at all\"\n",
			want: "{named} names {file}, which is no private-name rule file the guard can run: the rules hold no rule"},
		{name: "no rule in a file at the bound", content: leakguardtest.PaddedTo("title = \"no rules at all\"\n", leakguard.MaxRulesFile),
			want: "{named} names {file}, which is no private-name rule file the guard can run: the rules hold no rule"},
	} {
		for _, named := range privateNameRulesNamers {
			t.Run(tc.name+" named by "+named, func(t *testing.T) {
				cfg := testConfig(t)
				cfg.PrivateNameRulesFile = filepath.Join(t.TempDir(), "private-names.toml")
				if tc.content != "" {
					if err := os.WriteFile(cfg.PrivateNameRulesFile, []byte(tc.content), 0o600); err != nil {
						t.Fatalf("write the rule file: %v", err)
					}
				}
				cfg.PrivateNameRulesNamedBy = named
				want := strings.NewReplacer("{named}", named, "{file}", cfg.PrivateNameRulesFile).Replace(tc.want)
				var logged testlog.Buffer
				o := bootEnviron(cfg, fakeRuntime(fake.NewRuntime(), &built{}))

				err := run(context.Background(), cfg, slog.New(slog.NewJSONHandler(&logged, nil)), o)

				if err == nil || !strings.HasPrefix(err.Error(), want) {
					t.Fatalf("run = %v, want a refusal starting %q", err, want)
				}
				if count, _ := boots(t, cfg); count != 0 {
					t.Fatalf("boots after a refused start = %d, want 0", count)
				}
				if none, anyNamed, _ := rulesLines(t, logged.String(), ""); none != 0 || anyNamed != 0 {
					t.Errorf("the refused boot logged the no-file line %d times and a file's line %d times, want neither; log:\n%s", none, anyNamed, logged.String())
				}
				if _, _, checked := CheckStart(cfg, tmuxCheckEnviron(cfg.StateDir, nil), ""); checked == nil || checked.Error() != err.Error() {
					t.Errorf("CheckStart = %v, want the boot's own refusal %q", checked, err)
				}
			})
		}
	}
}

func TestThePrivateNameRulesAreALaunchSecretWhereTheDeploymentNamesAFile(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name, named string
	}{
		{name: "named by the key", named: "private_name_rules_file"},
		{name: "named by the variable", named: leakguard.RulesFileVar},
		{name: "none named"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			cfg := testConfig(t)
			want := ""
			if tc.named != "" {
				cfg.PrivateNameRulesFile, cfg.PrivateNameRulesNamedBy = leakguardtest.WriteRules(t, t.TempDir()), tc.named
				want = leakguardtest.Rules
			}
			rt := fake.NewRuntime()
			d := startDaemon(t, cfg, fakeRuntime(rt, &built{}))

			root := lastLaunch(t, rt, d.spawn(architect()))
			worker := lastLaunch(t, rt, d.spawn(api.SpawnRequest{Tree: "LEGION-1", Issue: "LEGION-2", Role: claim.RoleImplementer, OldPrompt: "Wait."}))
			for kind, spec := range map[string]runtime.SpawnSpec{"root": root, "worker": worker} {
				got, carried := spec.Secrets[leakguard.RulesSecret]
				if carried != (want != "") || got != want {
					t.Errorf("the %s launch's %s secret is %q (carried: %t), want %q", kind, leakguard.RulesSecret, got, carried, want)
				}
			}
		})
	}
}

func TestRunLogsThePrivateNameRulesLineAtBoot(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name  string
		named bool
	}{
		{name: "no rule file"},
		{name: "the deployment's rule file", named: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			cfg := testConfig(t)
			if tc.named {
				cfg.PrivateNameRulesFile, cfg.PrivateNameRulesNamedBy = leakguardtest.WriteRules(t, t.TempDir()), "private_name_rules_file"
			}
			o := fakeRuntime(fake.NewRuntime(), &built{})
			o.listen = nil
			var logged testlog.Buffer

			if err := run(context.Background(), cfg, slog.New(slog.NewJSONHandler(&logged, nil)), bootEnviron(cfg, o)); err == nil {
				t.Fatal("run returned no error although another listener held its port")
			}

			want := namedRulesLine(cfg.PrivateNameRulesFile, leakguardtest.Rules)
			none, anyNamed, exactly := rulesLines(t, logged.String(), want)
			if tc.named && (exactly != 1 || anyNamed != 1 || none != 0) {
				t.Fatalf("the boot logged %q %d times, a file's line %d times and the no-file line %d times, want 1, 1 and 0; log:\n%s",
					want, exactly, anyNamed, none, logged.String())
			}
			if !tc.named && (none != 1 || anyNamed != 0) {
				t.Fatalf("the boot logged the no-file line %d times and a file's line %d times, want 1 and 0; log:\n%s", none, anyNamed, logged.String())
			}
		})
	}
}
