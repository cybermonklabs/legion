package capacity

//ci:reads .github/scripts/*.sh scriptFacts follows the scripts named by workflow run steps and every local shell file they source

import (
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"

	"gopkg.in/yaml.v3"

	"mvdan.cc/sh/v3/expand"
	"mvdan.cc/sh/v3/syntax"
)

// The wait and cancellation inventories run against production classification: WaitDecisionOf
// (waitDecisionOf) and the cancellation policy's act definitions (cancellationDecisionOf).
var (
	inventoryWaitDecision       = waitDecisionOf
	inventoryCancellationPolicy = cancellationDecisionOf
)

type scriptSite struct {
	Script      string
	Function    string
	Line        int
	Argument    string
	SourceChain []string
}

type stepMember struct {
	Workflow string
	Job      string
	Step     string
	Run      string
}

func (m stepMember) name() string { return m.Workflow + "#" + m.Job + "#" + m.Step }

type waitMember struct {
	Step stepMember
	Site scriptSite
}

type waitDecision struct {
	Kind                string // state_dependent, api_budget, intrinsic
	Rule                string
	ControlledBy        string
	BudgetAccounting    bool
	AddsTimeBelowBudget bool
}

// The plan's two queue/job-state waits and the shared reader's reset wait are
// expected data. Merely sourcing gh-read.sh never classifies a caller's own sleep.
var plannedStateWaits = map[string]string{
	".github/workflows/ci.yaml#ci-ok":             "queue_front_or_group_gone_or_age_limit",
	".github/workflows/large-pr-lanes.yaml#ci-ok": "approval_verdict_at_poll_or_job_timeout",
}

func TestEveryWaitingStepHasAWaitDecision(t *testing.T) {
	t.Run("shell-syntax-regression", testShellInventoryCommandPositions)
	count := 0
	for _, step := range inventorySteps(t) {
		for _, script := range namedRunScripts(t, step) {
			facts := scriptFacts(t, script, nil)
			for _, site := range facts.waits {
				count++
				member := waitMember{Step: step, Site: site}
				t.Run(fmt.Sprintf("%s/%s:%d", step.name(), site.Script, site.Line), func(t *testing.T) {
					if inventoryWaitDecision == nil {
						t.Errorf("%s -> %s:%d (%s), sourced through %v: no wait decision", step.name(), site.Script, site.Line, site.Function, site.SourceChain)
						return
					}
					got, err := inventoryWaitDecision(member)
					if err != nil {
						t.Errorf("unclassified wait %s:%d: %v", site.Script, site.Line, err)
						return
					}
					if got.Rule == "" || !slices.Contains([]string{"state_dependent", "api_budget", "intrinsic"}, got.Kind) {
						t.Errorf("wait has no explicit rule: %+v", got)
					}
					key := step.Workflow + "#" + step.Job
					ownHold := filepath.Base(site.Script) == "ci-ok-hold.sh" || filepath.Base(site.Script) == "large-pr-lanes.sh" && strings.Contains(step.Run, " hold")
					if rule, ok := plannedStateWaits[key]; ok && ownHold {
						if got.Kind != "state_dependent" || got.Rule != rule || got.ControlledBy == "" {
							t.Errorf("own hold must follow simulated state under %s, not a recorded duration: %+v", rule, got)
						}
					}
					if filepath.Base(site.Script) == "gh-read.sh" && site.Function == "gh_wait_reset" {
						if got.Kind != "api_budget" || !got.BudgetAccounting || got.AddsTimeBelowBudget {
							t.Errorf("rate-reset wait needs budget accounting and no delay below the limit: %+v", got)
						}
					}
					if got.Kind == "state_dependent" && got.ControlledBy == "" {
						t.Error("state-dependent wait has no controlling queue/job state")
					}
				})
			}
		}
	}
	if count == 0 {
		t.Error("no waiting script step was inventoried")
	}
}

type cancellationMember struct {
	Kind             string // script, concurrency, service
	Step             stepMember
	Site             scriptSite
	Workflow         string
	Job              string
	Group            *yaml.Node
	CancelInProgress *yaml.Node
	Service          string
}

type cancellationDecision struct {
	Rule                   string
	Trigger                string
	Actor                  string
	RequestTimeSource      string
	EffectiveStopSource    string
	APICallSource          string
	ReleaseAtEffectiveStop bool
}

var plannedCancellationRules = map[string]string{
	".github/workflows/ci.yaml#cancel-started":                        "started_act",
	".github/workflows/merge-group-removed.yaml#cancel-removed-group": "removal_act",
	"concurrency": "github_concurrency",
	"service":     "dispatch_webhook_canceller",
}

func TestEveryCancellingStepHasACancellationPolicy(t *testing.T) {
	var members []cancellationMember
	for _, step := range inventorySteps(t) {
		for _, script := range namedRunScripts(t, step) {
			for _, site := range scriptFacts(t, script, nil).cancels {
				members = append(members, cancellationMember{Kind: "script", Step: step, Site: site, Workflow: step.Workflow, Job: step.Job})
			}
		}
	}
	for _, workflow := range readInventoryWorkflows(t) {
		add := func(job string, node *yaml.Node) {
			if node.Kind == 0 {
				return
			}
			cancel := nodeField(node, "cancel-in-progress")
			if cancel != nil {
				members = append(members, cancellationMember{Kind: "concurrency", Workflow: workflow.Path, Job: job, Group: nodeField(node, "group"), CancelInProgress: cancel})
			}
		}
		add("", &workflow.Concurrency)
		for _, key := range sortedJobKeys(workflow.Jobs) {
			job := workflow.Jobs[key]
			add(key, &job.Concurrency)
		}
	}
	// A service has no workflow to discover. Keep its explicit row beside the
	// discovered acts, including unknown timing/bounded calls when records lack it.
	members = append(members, cancellationMember{Kind: "service", Service: "Dispatch merge-group webhook canceller"})
	for _, member := range members {
		name := member.Workflow + "#" + member.Job + "/" + member.Kind
		if member.Kind == "script" {
			name = fmt.Sprintf("%s/%s:%d", member.Step.name(), member.Site.Script, member.Site.Line)
		}
		if member.Kind == "service" {
			name = member.Service
		}
		t.Run(name, func(t *testing.T) {
			if inventoryCancellationPolicy == nil {
				t.Errorf("%s: no cancellation policy (trigger, actor, request/effective-stop timing and API calls)", name)
				return
			}
			got, err := inventoryCancellationPolicy(member)
			if err != nil {
				t.Errorf("%s: no cancellation policy: %v", name, err)
				return
			}
			key := member.Workflow + "#" + member.Job
			if member.Kind != "script" {
				key = member.Kind
			}
			if want := plannedCancellationRules[key]; want != "" && got.Rule != want {
				t.Errorf("policy = %q, want %q", got.Rule, want)
			}
			if got.Rule == "" || got.Trigger == "" || got.Actor == "" || got.RequestTimeSource == "" || got.EffectiveStopSource == "" || got.APICallSource == "" || !got.ReleaseAtEffectiveStop {
				t.Errorf("incomplete cancellation policy or premature runner release: %+v", got)
			}
		})
	}
}

func inventorySteps(t *testing.T) []stepMember {
	t.Helper()
	var steps []stepMember
	for _, workflow := range readInventoryWorkflows(t) {
		for _, key := range sortedJobKeys(workflow.Jobs) {
			for index, step := range workflow.Jobs[key].Steps {
				if step.Run == "" {
					continue
				}
				name := step.Name
				if name == "" {
					name = step.ID
				}
				if name == "" {
					name = fmt.Sprintf("step-%d", index+1)
				}
				steps = append(steps, stepMember{workflow.Path, key, name, step.Run})
			}
		}
	}
	return steps
}

var scriptReference = regexp.MustCompile(`\.github/scripts/[A-Za-z0-9_.*?/-]+\.sh`)
var workflowShellExpression = regexp.MustCompile(`(?s)\$\{\{.*?\}\}`)
var cancellingRoute = regexp.MustCompile(`actions/runs/[^\s"']+/(force-cancel|cancel)(\b|$)`)

func namedRunScripts(t *testing.T, step stepMember) []string {
	t.Helper()
	var scripts []string
	err := walkShellCommands(step.Run, step.name(), true, func(command shellCommand) {
		args := executableShellArgs(command)
		if len(args) == 0 {
			return
		}
		word := args[0]
		name := shellWordText(word, command.Source)
		switch filepath.Base(name) {
		case "bash", "sh", "source", ".":
			args = args[1:]
			for len(args) > 0 && strings.HasPrefix(shellWordText(args[0], command.Source), "-") {
				option := shellWordText(args[0], command.Source)
				args = args[1:]
				if option == "-c" {
					return
				} // This operand is shell code, not a script filename.
				if option == "-o" && len(args) > 0 {
					args = args[1:]
				}
			}
			if len(args) == 0 {
				return
			}
			word = args[0]
			name = shellWordText(word, command.Source)
		}
		if !strings.Contains(name, ".github/scripts/") {
			return
		}
		_, literal := literalShellWord(word, command.Source)
		if !literal {
			for _, prefix := range []string{"$GITHUB_WORKSPACE/", "${GITHUB_WORKSPACE}/"} {
				if relative, known := strings.CutPrefix(name, prefix); known && !strings.ContainsAny(relative, "$`") {
					name, literal = relative, true
					break
				}
			}
		}
		// This inventory covers shell scripts, not Python or other executable
		// inputs. A known workspace root does not make the filename dynamic.
		if literal && filepath.Ext(name) != ".sh" {
			return
		}
		references := scriptReference.FindAllString(name, -1)
		if !literal || len(references) == 0 {
			t.Errorf("%s:%d: unresolved dynamic shell script invocation %q", step.name(), command.Line, name)
			return
		}
		for _, named := range references {
			matches, err := filepath.Glob(filepath.Join(inventoryRoot(), filepath.FromSlash(named)))
			if err != nil || len(matches) == 0 {
				t.Errorf("%s: script reference %q has no readable member: %v", step.name(), named, err)
				continue
			}
			for _, match := range matches {
				rel, err := filepath.Rel(inventoryRoot(), match)
				if err != nil {
					t.Fatal(err)
				}
				scripts = append(scripts, filepath.ToSlash(rel))
			}
		}
	})
	if err != nil {
		t.Errorf("%s: cannot inventory workflow shell commands: %v", step.name(), err)
	}
	slices.Sort(scripts)
	return slices.Compact(scripts)
}

type shellFacts struct{ waits, cancels []scriptSite }

func scriptFacts(t *testing.T, script string, chain []string) shellFacts {
	t.Helper()
	if slices.Contains(chain, script) {
		t.Errorf("source cycle: %v -> %s", chain, script)
		return shellFacts{}
	}
	chain = append(append([]string(nil), chain...), script)
	path := filepath.FromSlash(script)
	if !filepath.IsAbs(path) {
		path = filepath.Join(inventoryRoot(), path)
	}
	data, err := os.ReadFile(path)
	if err != nil {
		t.Errorf("cannot inventory %s, sourced through %v: %v", script, chain, err)
		return shellFacts{}
	}
	return readShellFacts(t, script, string(data), chain)
}

func readShellFacts(t *testing.T, script, text string, chain []string) shellFacts {
	t.Helper()
	var facts shellFacts
	err := walkShellCommands(text, script, false, func(command shellCommand) {
		args := executableShellArgs(command)
		if len(args) == 0 {
			return
		}
		name, literal := literalShellWord(args[0], command.Source)
		if !literal {
			return
		}
		site := scriptSite{Script: script, Function: command.Function, Line: command.Line, SourceChain: chain}
		if filepath.Base(name) == "sleep" {
			if len(args) > 1 {
				site.Argument = shellWordText(args[1], command.Source)
			}
			facts.waits = append(facts.waits, site)
		}
		// A URL in printf, a test assertion or quoted program text is data.
		// Only a real API client invocation contributes cancellation calls;
		// executableShellArgs recognizes the repository's gh-read wrappers.
		apiCall := filepath.Base(name) == "curl"
		if filepath.Base(name) == "gh" && len(args) > 1 {
			apiCall = shellWordText(args[1], command.Source) == "api"
		}
		if apiCall {
			for _, arg := range args[1:] {
				route := shellWordText(arg, command.Source)
				if cancellingRoute.MatchString(route) {
					site.Argument = route
					facts.cancels = append(facts.cancels, site)
				}
			}
		}
		if name == "source" || name == "." {
			if len(args) < 2 {
				t.Errorf("%s:%d: source has no file operand", script, command.Line)
				return
			}
			path := shellWordText(args[1], command.Source)
			local, err := sourcedScriptPath(script, path)
			if err != nil {
				t.Errorf("%s:%d: %v; waits/cancels cannot be classified", script, command.Line, err)
				return
			}
			sourced := scriptFacts(t, local, chain)
			facts.waits = append(facts.waits, sourced.waits...)
			facts.cancels = append(facts.cancels, sourced.cancels...)
		}
	})
	if err != nil {
		t.Errorf("cannot inventory shell commands in %s: %v", script, err)
	}
	return facts
}

func sourcedScriptPath(script, path string) (string, error) {
	base := filepath.Base(path)
	local := filepath.ToSlash(filepath.Join(filepath.Dir(script), base))
	knownDirectory := !strings.ContainsAny(path, "$`") || strings.HasPrefix(path, "$script_dir/") || strings.HasPrefix(path, "${script_dir}/") ||
		strings.HasPrefix(path, "$(dirname ") || strings.HasPrefix(path, "$(cd \"$(dirname ")
	if strings.Contains(path, ".github/scripts/") {
		local = scriptReference.FindString(path)
		knownDirectory = true
	}
	if !knownDirectory || !strings.HasSuffix(base, ".sh") || strings.ContainsAny(base, "$*?[]") || local == "" {
		return "", fmt.Errorf("unresolved source %q", path)
	}
	return local, nil
}

type shellCommand struct {
	Args     []*syntax.Word
	Source   string
	Function string
	Line     int
}

// Parse, never execute. Walk visits CallExpr nodes in actual command position,
// including substitutions in assignments, double quotes and unquoted heredocs.
// Single-quoted data and quoted heredoc bodies contain no command nodes.
func walkShellCommands(text, name string, workflow bool, visit func(shellCommand)) error {
	input := text
	if workflow {
		// Actions substitutes these before Bash parses a run step. Mask their
		// bytes without changing offsets/lines; original words remain available
		// to diagnose dynamic script names rather than resolving them as literals.
		input = workflowShellExpression.ReplaceAllStringFunc(input, func(expression string) string {
			masked := []byte(expression)
			for i, b := range masked {
				if b != '\n' && b != '\r' {
					masked[i] = '_'
				}
			}
			return string(masked)
		})
	}
	file, err := syntax.NewParser(syntax.Variant(syntax.LangBash)).Parse(strings.NewReader(input), name)
	if err != nil {
		return err
	}
	var walk func(syntax.Node, string)
	walk = func(root syntax.Node, function string) {
		syntax.Walk(root, func(node syntax.Node) bool {
			switch node := node.(type) {
			case *syntax.FuncDecl:
				walk(node.Body, node.Name.Value)
				return false
			case *syntax.CallExpr:
				if len(node.Args) > 0 {
					visit(shellCommand{Args: node.Args, Source: text, Function: function, Line: int(node.Args[0].Pos().Line())})
				}
			}
			return true
		})
	}
	walk(file, "top-level")
	return nil
}

// These commands forward an executable operand. Do not search arbitrary
// arguments for command-looking words: printf 'source x.sh' is not sourcing.
func executableShellArgs(command shellCommand) []*syntax.Word {
	args := command.Args
	for len(args) > 0 {
		name, literal := literalShellWord(args[0], command.Source)
		if !literal {
			return args
		}
		name = filepath.Base(name)
		options, forwards := shellForwarders[name]
		if !forwards {
			return args
		}
		outer := args
		args = args[1:]
		for len(args) > 0 {
			option := shellWordText(args[0], command.Source)
			if !strings.HasPrefix(option, "-") {
				break
			}
			args = args[1:]
			if option == "--" {
				break
			}
			key, _, inlineValue := strings.Cut(option, "=")
			operands, known := options[key]
			// Query modes such as command -v and env --help do not execute
			// their apparent operands. Only known forwarding options unwrap.
			if !known {
				return outer
			}
			if inlineValue {
				operands = 0
			}
			if len(args) < operands {
				return outer
			}
			args = args[operands:]
		}
		if name == "env" {
			for len(args) > 0 && strings.Contains(shellWordText(args[0], command.Source), "=") {
				args = args[1:]
			}
		}
		if name == "timeout" && len(args) > 0 {
			args = args[1:]
		}
	}
	return args
}

var shellForwarders = map[string]map[string]int{
	"command":       {"-p": 0},
	"builtin":       {},
	"exec":          {"-c": 0, "-l": 0, "-a": 1},
	"nohup":         {},
	"env":           {"-i": 0, "--ignore-environment": 0, "-u": 1, "--unset": 1, "-C": 1, "--chdir": 1},
	"timeout":       {"--foreground": 0, "--preserve-status": 0, "--verbose": 0, "-k": 1, "--kill-after": 1, "-s": 1, "--signal": 1},
	"gh_read":       {"--stderr": 1},
	"gh_wait_reset": {"--stderr": 1},
}

// Literal performs quote/escape removal only after the AST proves the word has
// no runtime expansion. No environment, filesystem globber or command callback
// is supplied, so this never executes a substitution or consults CI credentials.
func literalShellWord(word *syntax.Word, source string) (string, bool) {
	if strings.Contains(shellNodeText(word, source), "${{") || strings.HasPrefix(word.Lit(), "~") {
		return "", false
	}
	literal := true
	syntax.Walk(word, func(node syntax.Node) bool {
		switch node.(type) {
		case nil, *syntax.Word, *syntax.Lit, *syntax.SglQuoted, *syntax.DblQuoted:
			return true
		default:
			literal = false
			return false
		}
	})
	if !literal {
		return "", false
	}
	fields, err := expand.Fields(&expand.Config{}, word)
	if err != nil || len(fields) != 1 {
		return "", false
	}
	return fields[0], true
}

func shellNodeText(node syntax.Node, source string) string {
	return source[node.Pos().Offset():node.End().Offset()]
}

// Preserve unresolved expansions for source-path diagnostics while removing
// quote nodes through the AST, not by reparsing strings as shell syntax.
func shellWordText(word *syntax.Word, source string) string {
	if value, literal := literalShellWord(word, source); literal {
		return value
	}
	var text strings.Builder
	var parts func([]syntax.WordPart)
	parts = func(words []syntax.WordPart) {
		for _, part := range words {
			switch part := part.(type) {
			case *syntax.DblQuoted:
				parts(part.Parts)
			case *syntax.SglQuoted:
				text.WriteString(part.Value)
			default:
				text.WriteString(shellNodeText(part, source))
			}
		}
	}
	parts(word.Parts)
	return text.String()
}
