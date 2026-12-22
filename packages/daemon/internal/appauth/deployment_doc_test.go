package appauth

import (
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"gopkg.in/yaml.v3"
)

// deploymentDoc is the runbook that gives each role's token_command and the profiles those
// commands name (docs/deployment.md, "The `legion-implementer` and `legion-reviewer` Apps").
var deploymentDoc = filepath.Join("..", "..", "..", "..", "docs", "deployment.md")

// fencedBlock is the body of the first fence of lang in the deployment doc whose body opens with
// opening.
func fencedBlock(t *testing.T, lang, opening string) string {
	t.Helper()
	doc, err := os.ReadFile(deploymentDoc)
	if err != nil {
		t.Fatal(err)
	}
	for rest := string(doc); ; {
		_, after, found := strings.Cut(rest, "\n```"+lang+"\n")
		if !found {
			t.Fatalf("%s holds no ```%s block that opens with %q", deploymentDoc, lang, opening)
		}
		body, next, closed := strings.Cut(after, "\n```\n")
		if !closed {
			t.Fatalf("%s: a ```%s block is not closed", deploymentDoc, lang)
		}
		if strings.HasPrefix(body, opening) {
			return body
		}
		rest = next
	}
}

// deploymentDocTokenCommands is the token_command of each role in the doc's github_apps block.
func deploymentDocTokenCommands(t *testing.T) map[AppRole]string {
	t.Helper()
	var block struct {
		GitHubApps map[AppRole]struct {
			TokenCommand string `yaml:"token_command"`
		} `yaml:"github_apps"`
	}
	if err := yaml.Unmarshal([]byte(fencedBlock(t, "yaml", "github_apps:")), &block); err != nil {
		t.Fatalf("the github_apps block of %s: %v", deploymentDoc, err)
	}
	commands := map[AppRole]string{}
	for role, app := range block.GitHubApps {
		commands[role] = app.TokenCommand
	}
	if !slices.Equal(slices.Sorted(maps.Keys(commands)), []AppRole{Implement, Review}) {
		t.Fatalf("the github_apps block of %s names the roles %v, want implement and review", deploymentDoc, slices.Sorted(maps.Keys(commands)))
	}
	return commands
}

// stubAgentSecrets puts an `agent-secrets` first on PATH that answers as the secrets broker
// answers a profile of `"value": "installations"`: it appends its arguments to the file it returns,
// and runs the command after `--` with the profile it was asked for (its first argument) set to the
// release of every account of accounts, or of the one account each `--target` names, as ACCOUNT
// or ACCOUNT/REPOSITORY, each token naming its account and the profile. A target outside
// accounts is refused as the broker refuses a target outside the profile (TARGET_REFUSED), and
// targets of two accounts as `agent-secrets` refuses them, each with exit 1 and nothing run.
func stubAgentSecrets(t *testing.T, accounts []string, expires time.Time) string {
	t.Helper()
	dir := t.TempDir()
	calls := filepath.Join(dir, "calls")
	script := fmt.Sprintf(`#!/bin/sh
printf '%%s\n' "$*" >>%q
name=$1
shift
target=
while [ "$1" != -- ]; do
  if [ "$1" = --target ]; then
    account=$(printf %%s "${2%%%%/*}" | tr A-Z a-z)
    [ -z "$target" ] || [ "$target" = "$account" ] || { echo "agent-secrets: --target names two accounts, $target and $account" >&2; exit 1; }
    target=$account
    shift
  fi
  shift
done
shift
profile=$(printf %%s "$name" | tr A-Z a-z)
release=
for account in %s; do
  [ -z "$target" ] || [ "$account" = "$target" ] || continue
  release="${release:+$release,}\"$account\":{\"installation_id\":1,\"token\":\"ghs_${account}_$profile\",\"expires_at\":\"%s\"}"
done
[ -n "$release" ] || [ -z "$target" ] || { echo "agent-secrets: the target $target is outside the profile $name (TARGET_REFUSED)" >&2; exit 1; }
export "$name={\"installations\":{$release}}"
exec "$@"
`, calls, strings.Join(accounts, " "), expires.Format(time.RFC3339))
	if err := os.WriteFile(filepath.Join(dir, "agent-secrets"), []byte(script), 0o700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", dir+string(os.PathListSeparator)+os.Getenv("PATH"))
	return calls
}
