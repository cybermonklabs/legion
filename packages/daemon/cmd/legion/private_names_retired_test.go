package main

import (
	"crypto/sha256"
	"encoding/hex"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/daemon/internal/execfile"
	"github.com/cybermonklabs/legion/packages/daemon/internal/ghconfig"
	"github.com/cybermonklabs/legion/packages/daemon/internal/leakguard/leakguardtest"
	"github.com/cybermonklabs/legion/packages/daemon/internal/paneuser"
)

const (
	retiredRulesFileVar     = "LEGION_PRIVATE_NAME_RULES_FILE"
	retiredPrivateNamesVar  = "PRIVATE_NAMES_GITLEAKS_CONFIG"
	namedLine               = "the thimbleroot notes ship today"
	retiredPrivateNameRules = `title = "a deployment's private-name rules"

[[rules]]
id = "invented_name_rule"
description = "names the invented word"
regex = '''(?i)thimbleroot'''
`
)

const refusesAGitHubToken = "text=$(cat 2>/dev/null)\n" +
	"case \"$1\" in\n" +
	"check-public-text) case \"$text\" in *ghp_*) echo 'LEAK CHECK: refusing: github-pat'; exit 3;; esac;;\n" +
	"gh-guard) case \"$*\" in *ghp_*) echo 'LEAK CHECK: refusing: github-pat'; exit 3;; esac;;\n" +
	"esac\n" +
	"exit 0\n"

func retiredRuleFile(t *testing.T) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "private-names.toml")
	if err := os.WriteFile(path, []byte(retiredPrivateNameRules), 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}

func plantedGitHubToken() string {
	sum := sha256.Sum256([]byte("a token the retired private-name test plants"))
	return "ghp_" + hex.EncodeToString(sum[:18])
}

//nolint:paralleltest // it sets environment variables of the whole process (t.Setenv) and the package variable leakCheckStdin (leakCheck).
func TestARetiredPrivateNameRuleFileRefusesNoLeakCheck(t *testing.T) {
	const kind = "the pull request body"
	token := plantedGitHubToken()
	for _, tc := range []struct {
		name string
		run  func(t *testing.T) (int, string)
		code int
	}{
		{
			name: "a text naming the word",
			run: func(t *testing.T) (int, string) {
				return leakCheck(t, "a title\n"+namedLine+"\n", "text", kind)
			},
		},
		{
			name: "a push naming the word",
			run: func(t *testing.T) (int, string) {
				dir, url, line := aGuardedPushFixture(t, namedLine)
				t.Chdir(dir)
				return leakCheck(t, line, "pre-push", "origin", url)
			},
		},
		{
			name: "a text holding a credential, through the shared check",
			run: func(t *testing.T) (int, string) {
				return leakCheck(t, "a title\nthe token is "+token+"\n", "text", kind)
			},
			code: 3,
		},
		{
			name: "a text holding a credential, through the credential rules",
			run: func(t *testing.T) (int, string) {
				return leakCheck(t, "a title\nthe token is "+token+"\n", "credentials", kind)
			},
			code: 3,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Setenv("PUBLIC_LEAK_CHECK", leakguardtest.Write(t, t.TempDir(), refusesAGitHubToken))
			t.Setenv(retiredRulesFileVar, retiredRuleFile(t))
			t.Setenv(retiredPrivateNamesVar, filepath.Join(t.TempDir(), "absent.toml"))
			code, printed := tc.run(t)
			if strings.Contains(printed, token) {
				t.Fatalf("printed %q, which holds the planted token", printed)
			}
			if code != tc.code {
				t.Fatalf("exited %d, want %d: %s", code, tc.code, printed)
			}
			if tc.code == 0 && printed != "" {
				t.Errorf("printed %q, want nothing", printed)
			}
			if tc.code != 0 && !strings.Contains(printed, "LEAK CHECK: refusing "+kind) {
				t.Errorf("printed %q, want a refusal of %s", printed, kind)
			}
		})
	}
}

func TestLegionGhSendsAWriteThatOnlyRetiredPrivateNameRulesRefused(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	if _, err := ghconfig.WriteBundle(root, ghconfig.Bundle{Default: "cybermonklabs", Dirs: map[string]ghconfig.Rendered{
		"cybermonklabs": ghconfig.Render("fixture", "implement", time.Now().Add(time.Hour)),
	}}, paneuser.Modes{}); err != nil {
		t.Fatal(err)
	}
	help, err := filepath.Abs(filepath.Join(ghHelpWalkDir, "2.104.0"))
	if err != nil {
		t.Fatal(err)
	}
	stub := filepath.Join(t.TempDir(), "gh")
	if err := execfile.Write(stub, []byte(ghStandInPrefix(help)+"printf '%s\\n' \"$*\"\n"), 0o700); err != nil {
		t.Fatal(err)
	}
	check := ghCheckAt(t, refusesAGitHubToken)
	rules := retiredRuleFile(t)
	token := plantedGitHubToken()
	for _, tc := range []struct {
		name    string
		env     map[string]string
		args    []string
		refused bool
	}{
		{
			name: "under the deployment's rule file",
			env:  map[string]string{retiredRulesFileVar: rules},
			args: []string{"pr", "comment", "42", "-R", "cybermonklabs/widgets", "--body", namedLine},
		},
		{
			name: "to Legion under a missing private-names file",
			env:  map[string]string{retiredPrivateNamesVar: filepath.Join(t.TempDir(), "absent.toml")},
			args: []string{"pr", "comment", "42", "-R", "cybermonklabs/legion", "--body", namedLine},
		},
		{
			name: "to Legion under a private-names file that names the word",
			env:  map[string]string{retiredPrivateNamesVar: rules, retiredRulesFileVar: rules},
			args: []string{"pr", "create", "-R", "cybermonklabs/legion", "--title", namedLine, "--body", namedLine},
		},
		{
			name:    "holding a credential",
			env:     map[string]string{retiredPrivateNamesVar: rules, retiredRulesFileVar: rules},
			args:    []string{"pr", "comment", "42", "-R", "cybermonklabs/legion", "--body", "the token is " + token},
			refused: true,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			env := map[string]string{
				"LEGION_GH_PATH": stub, "GH_CONFIG_DIR": ghconfig.Dir(root, "cybermonklabs"), "LEGION_GH_OWNERS_DIR": root,
				"PUBLIC_LEAK_CHECK": check, "HOME": t.TempDir(), "XDG_CONFIG_HOME": t.TempDir(), "XDG_STATE_HOME": t.TempDir(),
			}
			for name, value := range tc.env {
				env[name] = value
			}
			code, sent, stderr := legionGhIn(t, t.TempDir(), env, "", tc.args...)
			if strings.Contains(stderr, token) {
				t.Fatalf("stderr %q holds the planted token", stderr)
			}
			if tc.refused {
				if code != 2 || sent != "" || !strings.Contains(stderr, "LEAK CHECK: refusing the gh call") {
					t.Errorf("legion gh %q = exit %d, sent %q, stderr %q; want the shared check's refusal before gh runs", tc.args, code, sent, stderr)
				}
				return
			}
			if want := strings.Join(tc.args, " ") + "\n"; code != 0 || sent != want || stderr != "" {
				t.Errorf("legion gh %q = exit %d, sent %q, stderr %q; want exit 0 and %q", tc.args, code, sent, stderr, want)
			}
		})
	}
}
