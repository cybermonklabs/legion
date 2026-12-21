package api

import (
	"bufio"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"
)

// resultsActionStep is one step of a composite action, as this test reads it.
type resultsActionStep struct {
	ID              string            `yaml:"id"`
	Name            string            `yaml:"name"`
	If              string            `yaml:"if"`
	Uses            string            `yaml:"uses"`
	ContinueOnError bool              `yaml:"continue-on-error"`
	With            map[string]string `yaml:"with"`
	Env             map[string]string `yaml:"env"`
	Run             string            `yaml:"run"`
}

// resultsAction is the part of the action file this test reads.
type resultsAction struct {
	Inputs map[string]struct {
		Default string `yaml:"default"`
	} `yaml:"inputs"`
	Runs struct {
		Using string              `yaml:"using"`
		Steps []resultsActionStep `yaml:"steps"`
	} `yaml:"runs"`
}

// resultsActionJoin is the if: of the step report, which runs only for a job with something to
// write, after a failed step too; resultsActionSpecDue the if: of Bun's setup and the workspace's
// install, which run only for a job some spec check names; and resultsActionTailnetDue the if: of
// the join, which runs only for a run whose event has a tailnet identity, after a failed step too.
const (
	resultsActionJoin       = "${{ steps.plan.outputs.join == 'true' && !cancelled() }}"
	resultsActionSpecDue    = "steps.plan.outputs.spec == 'true'"
	resultsActionTailnetDue = "${{ steps.plan.outputs.tailnet == 'true' && !cancelled() }}"
)

// resultsActionPlanIf reads an if: of the action's steps as the output of the step plan it names:
// `steps.plan.outputs.<name> == 'true'` (submatch 1), which a failed step before it skips, as the
// runner's implied success() does, or `${{ steps.plan.outputs.<name> == 'true' && !cancelled() }}`
// (submatch 2), which runs after one too.
var resultsActionPlanIf = regexp.MustCompile(`^steps\.plan\.outputs\.([a-z-]+) == 'true'$|^\$\{\{ steps\.plan\.outputs\.([a-z-]+) == 'true' && !cancelled\(\) \}\}$`)

// resultsActionTailnet is the tailnet action, at whichever commit action.yml pins it to:
// .github/scripts/check-action-pins.sh holds the pin.
const resultsActionTailnet = "tailscale/github-action"

// resultsActionSetupBun is this repository's Bun setup, which the action runs only for a job some
// check names.
const resultsActionSetupBun = "./.github/actions/setup-bun"

// resultsActionFakeGo stands in for go on PATH. `go env GOMODCACHE` and `go env GOCACHE` print the
// job's stores under RESULTS_ACTION_GO_STORES. `go build -buildvcs=false -o <directory>/
// ./cmd/<name>` of spec-check or ci-report, run as .github/scripts/build-envoy-command.sh runs it,
// outside the root workspace (GOWORK=off) and with the job's stores, copies the binary this test
// built, RESULTS_ACTION_SPEC_CHECK or RESULTS_ACTION_CI_REPORT, to <directory>/<name>, and logs
// <name> in RESULTS_ACTION_GO_LOG; any other go command exits 97.
const resultsActionFakeGo = `#!/bin/sh
case $* in
"env GOMODCACHE") echo "$RESULTS_ACTION_GO_STORES/mod"; exit 0 ;;
"env GOCACHE") echo "$RESULTS_ACTION_GO_STORES/build"; exit 0 ;;
esac
built=
if [ $# -eq 5 ] && [ "$1" = build ] && [ "$2" = -buildvcs=false ] && [ "$3" = -o ] && [ "$GOWORK" = off ] &&
  [ "$GOMODCACHE" = "$RESULTS_ACTION_GO_STORES/mod" ] && [ "$GOCACHE" = "$RESULTS_ACTION_GO_STORES/build" ]; then
  case $5 in
  ./cmd/spec-check) built=$RESULTS_ACTION_SPEC_CHECK ;;
  ./cmd/ci-report) built=$RESULTS_ACTION_CI_REPORT ;;
  esac
fi
if [ -z "$built" ]; then
  echo "fake go: not a go build of spec-check or ci-report in packages/envoy alone, with the job's stores: $*" >&2
  exit 97
fi
echo "${5##*/}" >> "$RESULTS_ACTION_GO_LOG"
exec cp "$built" "$4${5##*/}"
`

// resultsActionFakeBun stands in for bun on PATH: `bun install --frozen-lockfile
// --ignore-scripts` logs install in RESULTS_ACTION_BUN_LOG and installs nothing, `bun
// packages/envoy-client/bin/dispatch.ts <args>` runs RESULTS_ACTION_DISPATCH under
// RESULTS_ACTION_BUN, this tree's dispatch command under the real bun unless the run gives a
// stand-in (resultsActionVariant), and any other bun command exits 97.
const resultsActionFakeBun = `#!/bin/sh
if [ "$*" = "install --frozen-lockfile --ignore-scripts" ]; then
  echo install >> "$RESULTS_ACTION_BUN_LOG"
  exit 0
fi
if [ "$1" != packages/envoy-client/bin/dispatch.ts ]; then
  echo "fake bun: not the dispatch command: $*" >&2
  exit 97
fi
shift
exec "$RESULTS_ACTION_BUN" "$RESULTS_ACTION_DISPATCH" "$@"
`

type resultsActionVariant struct {
	joinFails, bunFails bool
	dispatch            string
	fork, draft         bool
}

// resultsActionPatternChars are the characters bash reads as part of a pattern of the input
// report, or as the end of one: a directory whose path goes into such a pattern holds none of them.
const resultsActionPatternChars = "*?[\\\n"

// commandText is s as the action escapes a text it writes into a workflow command.
func commandText(s string) string {
	return strings.NewReplacer("%", "%25", "\r", "%0D", "\n", "%0A").Replace(s)
}

// resultsActionWriteFailed starts the error annotation the step report makes of each check whose
// call of the dispatch command stored no result.
const resultsActionWriteFailed = "::error title=Dispatch write failed::"

// resultsActionRun is what one run of the action did: each step's exit status, standard output
// and standard error by its id, the outputs of the step plan, the with: of the tailnet step where
// the run reached it, whether it reached Bun's setup, the workspace's installs, the go builds and
// how many tokens it asked GitHub for.
type resultsActionRun struct {
	codes          map[string]int
	stdout, stderr map[string]string
	outputs        map[string]string
	joined         map[string]string
	setUpBun       bool
	installed      []string
	built          []string
	tokens         int
}

// resultsActionTokenNotice starts the one notice the step plan prints of the run its token names.
const resultsActionTokenNotice = "::notice title=The run the job token names::"

// annotations is each line of the steps' standard output that starts with kind, `::notice`,
// `::warning` or `::error`, in the order of the steps, but the notice of the token's run
// (tokenNotices).
func (r resultsActionRun) annotations(kind string) []string {
	var lines []string
	for _, id := range []string{"plan", "report"} {
		for line := range strings.Lines(r.stdout[id]) {
			if strings.HasPrefix(line, kind) && !strings.HasPrefix(line, resultsActionTokenNotice) {
				lines = append(lines, strings.TrimSuffix(line, "\n"))
			}
		}
	}
	return lines
}

// tokenNotices is each line of the step plan's standard output that is the notice of the run its
// token names, with the line of the token's mask before it: the index of each such line in the
// step's output, and of the mask line, -1 where there is none.
func (r resultsActionRun) tokenNotices(token string) (notices []string, at []int, maskAt int) {
	maskAt = -1
	i := 0
	for line := range strings.Lines(r.stdout["plan"]) {
		line = strings.TrimSuffix(line, "\n")
		if line == "::add-mask::"+token {
			maskAt = i
		}
		if notice, ok := strings.CutPrefix(line, resultsActionTokenNotice); ok {
			notices, at = append(notices, notice), append(at, i)
		}
		i++
	}
	return notices, at, maskAt
}

// leadingMasks is each value the step plan masked before it printed any other line: the value of
// each of its first lines that is an `::add-mask::` command, in order.
func (r resultsActionRun) leadingMasks() []string {
	var masked []string
	for line := range strings.Lines(r.stdout["plan"]) {
		value, ok := strings.CutPrefix(strings.TrimSuffix(line, "\n"), "::add-mask::")
		if !ok {
			break
		}
		masked = append(masked, value)
	}
	return masked
}

// configStrings is every string value of config, at any depth, where it reads as JSON, and none
// where it does not: the action can mask no part of such a config, which the runner masks whole.
func configStrings(config string) []string {
	var value any
	if json.Unmarshal([]byte(config), &value) != nil {
		return nil
	}
	var values []string
	var walk func(any)
	walk = func(v any) {
		switch v := v.(type) {
		case string:
			values = append(values, v)
		case map[string]any:
			for _, inner := range v {
				walk(inner)
			}
		case []any:
			for _, inner := range v {
				walk(inner)
			}
		}
	}
	walk(value)
	return values
}

// resultsActionExpression is one ${{ ... }} of the action file.
var resultsActionExpression = regexp.MustCompile(`\$\{\{\s*([^}]*?)\s*\}\}`)

// runActionInto runs the action's steps as a runner runs them, in checkout, for a run of event
// whose token carries claims, with inputs. A run: step runs under `bash --noprofile --norc -eo
// pipefail`, in an environment written here and none of this process's but PATH and TMPDIR,
// with the runner's variables and the step's env:; GITHUB_BASE_REF, on pull_request alone, is
// the token's base_ref, as the runner sets it from the same run, and GITHUB_EVENT_PATH a
// payload that names resultsActionDefaultBranch the repository's default branch and, on a pull
// request event, pullBase the pull request's base. A step whose if: resultsActionPlanIf reads runs
// only where plan's output <name> is true, and, once a step failed, only where its if: also reads
// !cancelled(); a step with any other if: fails the test. The steps bun and tailnet are recorded
// and not run, and `${{ steps.<id>.outcome }}` is success, failure or skipped as each step ended.
// variants can make the join or Bun's setup fail, where continue-on-error decides whether a
// failure fails the run, as on a runner, or give the run a stand-in dispatch command.
func (s *resultsActionSuite) runActionInto(t *testing.T, rig *actionsResultsRig, checkout, event, pullBase string, claims []func(map[string]any), inputs map[string]string, withToken bool, variants ...resultsActionVariant) resultsActionRun {
	t.Helper()
	token := rig.actionsToken(t, actionsProbeCalledClaims, claims...)
	// planToken is the token GitHub mints for a request that names no audience, the one whose
	// claims the step plan reads; the step report writes with token, of the config's audience.
	planToken := rig.actionsToken(t, actionsProbeCalledClaims,
		append(slices.Clone(claims), func(planClaims map[string]any) { planClaims["aud"] = resultsActionGitHubAudience })...)
	minted := rig.actionsClaims(t, actionsProbeCalledClaims, claims...)
	base, _ := minted["base_ref"].(string)
	github := &resultsActionGitHub{}
	githubURL := github.serve(t, rig, map[string]string{resultsActionNoAudience: planToken, actionsAudience: token})
	runnerTemp, home := t.TempDir(), t.TempDir()
	goLog, bunLog := filepath.Join(t.TempDir(), "go.log"), filepath.Join(t.TempDir(), "bun.log")
	payload := filepath.Join(t.TempDir(), "event.json")
	eventPayload := map[string]any{"repository": map[string]any{"full_name": actionsRepository, "default_branch": resultsActionDefaultBranch}}
	pullRequestEvent := event == "pull_request"
	headRepository, draft := actionsRepository, false
	for _, variant := range variants {
		if variant.fork {
			headRepository = "example-fork/legion"
		}
		draft = draft || variant.draft
	}
	if pullRequestEvent {
		eventPayload["pull_request"] = map[string]any{
			"base":  map[string]any{"ref": pullBase},
			"head":  map[string]any{"repo": map[string]any{"full_name": headRepository}},
			"draft": draft,
		}
	}
	encoded, _ := json.Marshal(eventPayload) // a map of maps and strings always encodes
	if err := os.WriteFile(payload, encoded, 0o644); err != nil {
		t.Fatal(err)
	}
	dispatchBun, dispatchCommand, joinFails, bunFails := s.bun, s.dispatchEntry, false, false
	for _, variant := range variants {
		joinFails = joinFails || variant.joinFails
		bunFails = bunFails || variant.bunFails
		if variant.dispatch != "" {
			dispatchBun, dispatchCommand = s.sh, variant.dispatch
		}
	}
	env := []string{
		"PATH=" + s.fakes + string(os.PathListSeparator) + os.Getenv("PATH"),
		"TMPDIR=" + t.TempDir(), "HOME=" + home, "GIT_CONFIG_GLOBAL=/dev/null", "GIT_CONFIG_NOSYSTEM=1",
		"GITHUB_ACTIONS=true", "GITHUB_EVENT_NAME=" + event, "GITHUB_REPOSITORY=" + actionsRepository,
		"GITHUB_EVENT_PATH=" + payload, "GITHUB_REF=" + fmt.Sprint(minted["ref"]),
		"GITHUB_API_URL=" + githubURL, "GITHUB_WORKSPACE=" + checkout, "RUNNER_TEMP=" + runnerTemp,
		"GITHUB_ACTION_PATH=" + s.actionPath, "RESULTS_ACTION_GO_STORES=" + t.TempDir(),
		"RESULTS_ACTION_SPEC_CHECK=" + s.specCheck, "RESULTS_ACTION_CI_REPORT=" + s.ciReport,
		"RESULTS_ACTION_GO_LOG=" + goLog, "RESULTS_ACTION_BUN_LOG=" + bunLog,
		"RESULTS_ACTION_BUN=" + dispatchBun, "RESULTS_ACTION_DISPATCH=" + dispatchCommand,
		// The calling step's own timeout-minutes, which a step that passes bazel-results gives.
		"STEP_TIMEOUT_MINUTES=5",
	}
	if event == "pull_request" {
		env = append(env, "GITHUB_BASE_REF="+base)
	}
	if withToken {
		env = append(env, "ACTIONS_ID_TOKEN_REQUEST_URL="+githubURL+"/_apis/idtoken?api-version=2.0",
			"ACTIONS_ID_TOKEN_REQUEST_TOKEN="+resultsActionRequestToken)
	}
	run := resultsActionRun{codes: map[string]int{}, stdout: map[string]string{}, stderr: map[string]string{}, outputs: map[string]string{}}
	resolve := func(value string) string {
		return resultsActionExpression.ReplaceAllStringFunc(value, func(match string) string {
			name := resultsActionExpression.FindStringSubmatch(match)[1]
			if input, ok := strings.CutPrefix(name, "inputs."); ok {
				if given, ok := inputs[input]; ok {
					return given
				}
				if declared, ok := s.action.Inputs[input]; ok {
					return declared.Default
				}
			}
			if output, ok := strings.CutPrefix(name, "steps.plan.outputs."); ok {
				return run.outputs[output]
			}
			if id, ok := strings.CutSuffix(name, ".outcome"); ok && strings.HasPrefix(id, "steps.") {
				code, ran := run.codes[strings.TrimPrefix(id, "steps.")]
				switch {
				case !ran:
					return "skipped"
				case code != 0:
					return "failure"
				}
				return "success"
			}
			if name == "github.token" {
				return resultsActionGitHubToken
			}
			t.Fatalf("the action holds %s, which this test does not resolve", match)
			return ""
		})
	}
	failed := false
	for _, step := range s.action.Runs.Steps {
		if step.If != "" {
			named := resultsActionPlanIf.FindStringSubmatch(step.If)
			if named == nil {
				t.Fatalf("step %s runs under the if: %q, which this test does not read", step.ID, step.If)
			}
			output, afterFailure := named[1], false
			if named[2] != "" {
				output, afterFailure = named[2], true
			}
			if run.outputs[output] != "true" || failed && !afterFailure {
				continue
			}
		} else if failed {
			continue
		}
		if step.Uses == resultsActionSetupBun {
			run.setUpBun = true
			run.codes[step.ID] = 0
			if bunFails {
				run.codes[step.ID] = 1
				failed = failed || !step.ContinueOnError
			}
			continue
		}
		if step.Uses != "" {
			run.joined = map[string]string{}
			for name, value := range step.With {
				run.joined[name] = resolve(value)
			}
			run.codes[step.ID] = 0
			if joinFails {
				run.codes[step.ID] = 1
				failed = failed || !step.ContinueOnError
			}
			continue
		}
		script := filepath.Join(t.TempDir(), step.ID+".sh")
		if err := os.WriteFile(script, []byte(step.Run), 0o644); err != nil {
			t.Fatal(err)
		}
		output := filepath.Join(t.TempDir(), "output")
		if err := os.WriteFile(output, nil, 0o644); err != nil {
			t.Fatal(err)
		}
		cmd := exec.Command("bash", "--noprofile", "--norc", "-eo", "pipefail", script)
		cmd.Dir = checkout
		cmd.Env = append(slices.Clone(env), "GITHUB_OUTPUT="+output)
		for _, name := range slices.Sorted(maps.Keys(step.Env)) {
			cmd.Env = append(cmd.Env, name+"="+resolve(step.Env[name]))
		}
		var stdout, stderr strings.Builder
		cmd.Stdout, cmd.Stderr = &stdout, &stderr
		err := cmd.Run()
		var exitError *exec.ExitError
		if err != nil && !errors.As(err, &exitError) {
			t.Fatal(err)
		}
		run.codes[step.ID], run.stdout[step.ID], run.stderr[step.ID] = cmd.ProcessState.ExitCode(), stdout.String(), stderr.String()
		written, err := os.ReadFile(output)
		if err != nil {
			t.Fatal(err)
		}
		scanner := bufio.NewScanner(strings.NewReader(string(written)))
		for scanner.Scan() {
			name, value, ok := strings.Cut(scanner.Text(), "=")
			if !ok {
				t.Fatalf("step %s wrote %q to GITHUB_OUTPUT, which this test reads as name=value lines alone", step.ID, scanner.Text())
			}
			run.outputs[name] = value
		}
		if run.codes[step.ID] != 0 {
			failed = true
		}
	}
	if log, err := os.ReadFile(goLog); err == nil {
		run.built = strings.Fields(string(log))
	}
	if log, err := os.ReadFile(bunLog); err == nil {
		run.installed = strings.Fields(string(log))
	}
	github.mu.Lock()
	defer github.mu.Unlock()
	run.tokens = len(github.audiences)
	// Only a run Dispatch takes results of asks for a token: the step plan one that names no
	// audience, whose claims alone it reads, and the step report one of the audience the
	// config names, for the writes. The step plan masks its token before it prints any line but
	// a mask, and no line of any step but a token's mask quotes either token. A run Dispatch
	// takes results of, a pull request's only into the default branch, masks each string value
	// of a config that reads as JSON first, before any line that could print one.
	for i, audience := range github.audiences {
		want := actionsAudience
		if i == 0 {
			want = resultsActionNoAudience
		}
		if audience != want {
			t.Errorf("the action's token request %d named the audience %q, want %q", i+1, audience, want)
		}
	}
	masked := run.leadingMasks()
	staging := event == "push" && strings.HasPrefix(fmt.Sprint(minted["ref"]), "refs/heads/"+mergeBotStagingBranches)
	if (slices.Contains([]string{"pull_request", "merge_group", "schedule"}, event) || staging) && (!pullRequestEvent || pullBase == resultsActionDefaultBranch) && withToken {
		for _, value := range configStrings(inputs["config"]) {
			if value != "" && !slices.Contains(masked, value) {
				t.Errorf("step plan does not mask the config's value %q before it prints anything:\n%s", value, run.stdout["plan"])
			}
		}
	}
	if len(github.audiences) > 0 && !slices.Contains(masked, planToken) {
		t.Errorf("step plan does not mask the token it reads before it prints anything:\n%s", run.stdout["plan"])
	}
	// Each run whose step plan read its token prints, after the token's mask, one notice that
	// names the run the token names by its claims, and never the token.
	notices, at, maskAt := run.tokenNotices(planToken)
	if maskAt >= 0 {
		want := fmt.Sprintf("event_name=%v ref=%v base_ref=%v sha=%v workflow_ref=%v job_workflow_ref=%v job_workflow_sha=%v check_run_id=%v",
			minted["event_name"], minted["ref"], minted["base_ref"], minted["sha"], minted["workflow_ref"], minted["job_workflow_ref"], minted["job_workflow_sha"], minted["check_run_id"])
		if !slices.Equal(notices, []string{want}) || at[0] < maskAt {
			t.Errorf("step plan printed the notices %q of its token's run at lines %v, the token's mask at line %d; want the one %q after the mask", notices, at, maskAt, want)
		}
	} else if len(notices) != 0 {
		t.Errorf("step plan printed the notices %q of a token's run, and masked no token", notices)
	}
	for id := range run.codes {
		for _, stream := range []string{run.stdout[id], run.stderr[id]} {
			for line := range strings.Lines(stream) {
				for _, asked := range []string{planToken, token} {
					if strings.Contains(line, asked) && line != "::add-mask::"+asked+"\n" {
						t.Errorf("step %s printed a token outside its mask line: %q", id, line)
					}
				}
			}
		}
	}
	for _, read := range github.reads {
		if !strings.HasPrefix(read, actionsRepository+" ") {
			t.Errorf("the action read the check run %q, which is no check run of %s", read, actionsRepository)
		}
	}
	return run
}

// runAction is runActionInto of a pull request into the base the token's base_ref names, or
// into the default branch where it names none.
func (s *resultsActionSuite) runAction(t *testing.T, rig *actionsResultsRig, checkout, event string, claims []func(map[string]any), inputs map[string]string, withToken bool, variants ...resultsActionVariant) resultsActionRun {
	t.Helper()
	pullBase, _ := rig.actionsClaims(t, actionsProbeCalledClaims, claims...)["base_ref"].(string)
	if pullBase == "" {
		pullBase = resultsActionDefaultBranch
	}
	return s.runActionInto(t, rig, checkout, event, pullBase, claims, inputs, withToken, variants...)
}
