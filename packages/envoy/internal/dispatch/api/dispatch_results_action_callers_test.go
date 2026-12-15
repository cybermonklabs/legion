package api

import (
	"encoding/json"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"reflect"
	"regexp"
	"slices"
	"strings"
	"testing"

	"gopkg.in/yaml.v3"

	"github.com/sjawhar/envoy/internal/dispatch/checkrunjob"
	"github.com/sjawhar/envoy/internal/dispatch/specgraph"
)

// resultsActionSpecDir is the repository's .dispatch/spec, and resultsActionConfigurations its
// .github/ci/configurations.json, from this package's directory.
var (
	resultsActionSpecDir        = filepath.Join("..", "..", "..", "..", "..", ".dispatch", "spec")
	resultsActionConfigurations = filepath.Join("..", "..", "..", "..", "..", ".github", "ci", "configurations.json")
)

// Each job of ci.yaml that reaches a step of the action in the file it calls passes that file
// DISPATCH_RESULTS as dispatch_results (R5), which the file declares and the step reads as its
// config. A job of a file that two jobs of ci.yaml call runs for the one whose input job its
// `if:` names (ci.md, "Two jobs that call one file"). No job of ci.yaml passes any other
// secret but the remote cache's, or a secret to a file it reaches no step of the action in.
// R4: each step of the action in a called file runs with if: ${{ !cancelled() }}, so a failed
// test still has its results written, and continue-on-error: true, so a failed write fails no
// job, and it is the step just before its job's ci-ok report step, which stays last (rule 16 of
// .github/scripts/check-workflow-files.sh), or its job's last step where the job has none.
// Each such step has a timeout-minutes of its own, at least a one-check job's minutes
// (resultsActionStepMinutes), and a job that checks name more of them (resultsActionCheckJobs): a
// job that reaches its own limit fails whatever continue-on-error says, so only the step's limit
// keeps a stalled step from failing its job (the action's README.md derives the value).
//
// Each check of .dispatch/spec that a program runs, whose runner is go or models, names as its
// job one that writes its result (resultsActionCheckJobs).
func resultsActionCallerWorkflows(t *testing.T) {
	type workflowFile struct {
		On struct {
			WorkflowCall *struct {
				Secrets map[string]struct {
					Required *bool `yaml:"required"`
				} `yaml:"secrets"`
			} `yaml:"workflow_call"`
		} `yaml:"on"`
		Jobs map[string]struct {
			Name     string         `yaml:"name"`
			If       string         `yaml:"if"`
			Uses     string         `yaml:"uses"`
			With     map[string]any `yaml:"with"`
			Secrets  any            `yaml:"secrets"`
			Strategy struct {
				Matrix any `yaml:"matrix"`
			} `yaml:"strategy"`
			Steps []resultsActionWorkflowStep `yaml:"steps"`
		} `yaml:"jobs"`
		text []byte
	}
	inputJob := regexp.MustCompile(`^inputs\.job == '([^']+)'$`)
	read := func(t *testing.T, name string) workflowFile {
		t.Helper()
		text, err := os.ReadFile(filepath.Join(resultsActionWorkflows, name))
		if err != nil {
			t.Fatal(err)
		}
		var file workflowFile
		if err := yaml.Unmarshal(text, &file); err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		file.text = text
		return file
	}
	const passed = "${{ secrets.DISPATCH_RESULTS }}"
	// The seven secrets of the Bazel remote cache, S3's three and R2's four, which a job of ci.yaml
	// passes by name to a called file whose jobs use the cache
	// (.github/ci-notes/ci-caches.md#the-remote-cache), are that rule's; this one holds what a job
	// passes beside them.
	cacheSecrets := map[string]bool{
		"LEGION_CACHE_BUCKET": true, "LEGION_CACHE_REGION": true, "LEGION_CACHE_WRITER_ROLE": true,
		"LEGION_CACHE_R2_ENDPOINT": true, "LEGION_CACHE_R2_BUCKET": true, "LEGION_CACHE_R2_ACCESS_KEY_ID": true, "LEGION_CACHE_R2_SECRET_ACCESS_KEY": true,
	}
	ci := read(t, "ci.yaml")
	// resultsSecrets is what a job's secrets: holds beside the cache's seven: a mapping less
	// those keys, nil where none is left, and any other value (`inherit`) as it is.
	resultsSecrets := func(secrets any) any {
		named, ok := secrets.(map[string]any)
		if !ok {
			return secrets
		}
		rest := map[string]any{}
		for name, value := range named {
			if !cacheSecrets[name] {
				rest[name] = value
			}
		}
		if len(rest) == 0 {
			return nil
		}
		return rest
	}
	const resultsStep, ciOkStep = "./.github/actions/dispatch-results", "./.github/actions/ci-ok-report"
	// place holds each step of the action in the called file to R4's if:, continue-on-error,
	// place and timeout-minutes, once for each file (placed) whichever jobs of ci.yaml call it.
	placed := map[string]bool{}
	place := func(called string, file workflowFile) {
		if placed[called] {
			return
		}
		placed[called] = true
		for _, id := range slices.Sorted(maps.Keys(file.Jobs)) {
			steps := file.Jobs[id].Steps
			want := len(steps) - 1
			if ciOk := slices.IndexFunc(steps, func(step resultsActionWorkflowStep) bool { return step.Uses == ciOkStep }); ciOk >= 0 {
				want = ciOk - 1
			}
			for i, step := range steps {
				if step.Uses != resultsStep {
					continue
				}
				if strings.TrimSpace(step.If) != "${{ !cancelled() }}" {
					t.Errorf("%s's job %s runs its step of the action under the if: %q, want ${{ !cancelled() }}", called, id, step.If)
				}
				if step.ContinueOnError != true {
					t.Errorf("%s's job %s runs its step of the action with continue-on-error: %v, want true", called, id, step.ContinueOnError)
				}
				if minutes, ok := step.TimeoutMinutes.(int); !ok || minutes < resultsActionStepMinutes(0) {
					t.Errorf("%s's job %s runs its step of the action with timeout-minutes: %v, want at least %d, the whole minutes .github/actions/dispatch-results/README.md derives: a job that reaches its own limit fails whatever continue-on-error says, so a stalled step without a limit of its own fails its job", called, id, step.TimeoutMinutes, resultsActionStepMinutes(0))
				}
				if i != want {
					t.Errorf("%s's job %s runs the action as its step %d of %d, want the step just before its ci-ok report step, or its last where it has none (step %d)", called, id, i+1, len(steps), want+1)
				}
			}
		}
	}
	// named holds each job name that checkrunjob.JobOf maps a check run of a called job to, and
	// callers each called file by the name of ci.yaml's job that calls it, for a refusal's words.
	named := map[string][]resultsActionCalledJob{}
	type caller struct {
		file string
		jobs checkrunjob.Jobs
	}
	callers := map[string]caller{}
	// aRunOf is a name GitHub can give a check run of the called job id named name, after the
	// calling job's name: each expression of the name read as 1, and a matrix job named plainly
	// with the leg (1) after its name.
	expression := regexp.MustCompile(`\$\{\{.*?\}\}`)
	aRunOf := func(id, name string, matrix any) string {
		if name == "" {
			name = id
		}
		if matrix != nil && !strings.Contains(name, "${{") {
			return name + " (1)"
		}
		return expression.ReplaceAllString(name, "1")
	}
	reporters := 0
	for id, job := range ci.Jobs {
		called, ok := strings.CutPrefix(job.Uses, "./.github/workflows/")
		if !ok {
			if job.Secrets != nil {
				t.Errorf("ci.yaml's job %s passes the secrets %v, and calls no workflow file", id, job.Secrets)
			}
			continue
		}
		file := read(t, called)
		place(called, file)
		ciName := job.Name
		if ciName == "" {
			ciName = id
		}
		jobs := checkrunjob.ReadJobs(file.text)
		callers[ciName] = caller{file: called, jobs: jobs}
		reports := false
		for calledID, callee := range file.Jobs {
			if only := inputJob.FindStringSubmatch(strings.TrimSpace(callee.If)); only != nil && job.With["job"] != only[1] {
				continue
			}
			hasStep := false
			for _, step := range callee.Steps {
				if step.Uses != resultsStep {
					continue
				}
				hasStep = true
				if step.With["config"] != "${{ secrets.dispatch_results }}" {
					t.Errorf("%s's step of the action takes the config %q, want ${{ secrets.dispatch_results }}", called, step.With["config"])
				}
			}
			reports = reports || hasStep
			if name, err := checkrunjob.JobOf(ciName+checkrunjob.CalledJobSeparator+aRunOf(calledID, callee.Name, callee.Strategy.Matrix), jobs); err == nil {
				named[name] = append(named[name], resultsActionCalledJob{ci: id, file: called, id: calledID, reports: hasStep, steps: callee.Steps})
			}
		}
		if !reports {
			if rest := resultsSecrets(job.Secrets); rest != nil {
				t.Errorf("ci.yaml's job %s passes the secrets %v to %s, which holds no step of the action", id, rest, called)
			}
			continue
		}
		reporters++
		if want := map[string]any{"dispatch_results": passed}; !reflect.DeepEqual(resultsSecrets(job.Secrets), want) {
			t.Errorf("ci.yaml's job %s passes the secrets %v to %s, which holds a step of the action, want %v beside the cache's", id, job.Secrets, called, want)
		}
		if file.On.WorkflowCall == nil || file.On.WorkflowCall.Secrets["dispatch_results"].Required == nil {
			t.Errorf("%s declares no secret dispatch_results for workflow_call", called)
		}
	}
	if reporters == 0 {
		t.Errorf("no job of ci.yaml calls a file with a step of the action")
	}

	var catalog struct {
		Configurations []resultsActionConfiguration `json:"configurations"`
	}
	text, err := os.ReadFile(resultsActionConfigurations)
	if err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(text, &catalog); err != nil {
		t.Fatalf("%s: %v", resultsActionConfigurations, err)
	}
	entries, err := os.ReadDir(resultsActionSpecDir)
	if err != nil {
		t.Fatal(err)
	}
	files := map[string][]byte{}
	for _, entry := range entries {
		path := filepath.Join(resultsActionSpecDir, entry.Name())
		if info, err := os.Stat(path); err != nil || !info.Mode().IsRegular() || !strings.HasSuffix(entry.Name(), specgraph.FileSuffix) {
			continue
		}
		if files[entry.Name()], err = os.ReadFile(path); err != nil {
			t.Fatal(err)
		}
	}
	tree, problems := specgraph.Judge(files, specgraph.Options{})
	if len(problems) > 0 {
		t.Fatalf("specgraph refuses the spec files of %s: %+v", resultsActionSpecDir, problems)
	}
	// noJob says why no called job is the job name: no job of ci.yaml of the name before its
	// first " / " calls a file, or what JobOf reads it as, as a check run's name of that file.
	noJob := func(name string) string {
		ciName, _, _ := strings.Cut(name, checkrunjob.CalledJobSeparator)
		file, ok := callers[ciName]
		if !ok {
			return fmt.Sprintf("and no job of ci.yaml named %q calls a workflow file", ciName)
		}
		mapped, err := checkrunjob.JobOf(name, file.jobs)
		if err != nil {
			return fmt.Sprintf("and checkrunjob.JobOf maps the check runs of no job of %s to it: read as a check run's name, it is refused (%v)", file.file, err)
		}
		return fmt.Sprintf("and checkrunjob.JobOf maps the check runs of no job of %s to it: read as a check run's name, it maps to %q", file.file, mapped)
	}
	held, refusals := resultsActionCheckJobs(tree.Checks, named, catalog.Configurations, noJob)
	for _, refusal := range refusals {
		t.Error(refusal)
	}
	if held == 0 {
		t.Errorf("read no check that a program runs in %s (%d spec files), so no check's job was held to the action", resultsActionSpecDir, len(files))
	}
}

// resultsActionWorkflowStep is one step of a job of a workflow file, as the caller check reads it.
type resultsActionWorkflowStep struct {
	Name            string            `yaml:"name"`
	If              string            `yaml:"if"`
	Uses            string            `yaml:"uses"`
	Run             string            `yaml:"run"`
	ContinueOnError any               `yaml:"continue-on-error"`
	TimeoutMinutes  any               `yaml:"timeout-minutes"`
	With            map[string]string `yaml:"with"`
}

// resultsActionCalledJob is one job of a file that a job of ci.yaml calls, as a check's test.job
// names it: the calling job's id, the file, the job's id, whether it has a step of the action,
// and its steps.
type resultsActionCalledJob struct {
	ci, file, id string
	reports      bool
	steps        []resultsActionWorkflowStep
}

// resultsActionPatternSet is one pattern set of a configuration, by the job of ci.yaml it is from.
type resultsActionPatternSet struct {
	From string `json:"from"`
}

// resultsActionConfiguration is one configuration of .github/ci/configurations.json, as the
// caller check reads it.
type resultsActionConfiguration struct {
	Name      string   `json:"name"`
	Execution string   `json:"execution"`
	Flags     []string `json:"flags"`
	Executor  struct {
		Workflow string `json:"workflow"`
		Job      string `json:"job"`
	} `json:"executor"`
	PatternSets []resultsActionPatternSet `json:"pattern_sets"`
}

// resultsActionCheckJobs holds each check of checks that a program runs, whose runner is go or
// models (ci-report writes both), to a job that writes its result, and answers how many such
// checks it read and why each one is not held. checkrunjob.JobOf maps the check runs of one job of
// a file that ci.yaml calls to the check's job name (named), and that job has a step of the
// action, whose timeout-minutes is at least the minutes the job's checks take
// (resultsActionStepMinutes). Its run: lines pass go test no -v and no -test.v, and none of its
// Bazel configurations (those of configurations whose executor is that job of that file, with a
// pattern set from ci.yaml's job) passes a -test.v test argument. Under either, the test binary
// runs with -test.v=true, which wins over the -test.v=test2json that -json or rules_go's wrapper
// passes first, and Go's converter reads a line a test prints, such as `--- PASS: <name>`, as a
// pass of that test. A go test whose flags a script or xargs adds is not read. noJob says why a
// job name maps to no called job.
func resultsActionCheckJobs(checks []specgraph.Check, named map[string][]resultsActionCalledJob, configurations []resultsActionConfiguration, noJob func(string) string) (held int, problems []string) {
	const bazelTestStep = "./.github/actions/bazel-test"
	// counts is how many checks name each called job that has a step of the action, by its file
	// and id, and steps that job, for the minutes its step takes.
	type jobOf struct{ file, id string }
	counts := map[jobOf]int{}
	steps := map[jobOf]resultsActionCalledJob{}
	for _, check := range checks {
		if check.Procedure != specgraph.ProcedureProgram || check.Test == nil || check.Test.Runner != "go" && check.Test.Runner != "models" {
			continue
		}
		held++
		jobs := named[check.Test.Job]
		if len(jobs) == 0 {
			problems = append(problems, fmt.Sprintf("check %s of .dispatch/spec names the job %q, %s, so no result of it is ever written: name `<ci.yaml's job> / <the called file's job>` as GitHub names that job's check run, a leg's without the leg, of a job with a step of the action", check.ID, check.Test.Job, noJob(check.Test.Job)))
			continue
		}
		for _, job := range jobs {
			where := fmt.Sprintf("check %s of .dispatch/spec names the job %q, the job %s of %s that ci.yaml's job %s calls", check.ID, check.Test.Job, job.id, job.file, job.ci)
			if !job.reports {
				problems = append(problems, fmt.Sprintf("%s, which has no step of the action, so no result of the check is ever written: add the step to that job (.github/actions/dispatch-results/README.md, How a job calls it), or name a job that has it", where))
				continue
			}
			counts[jobOf{job.file, job.id}]++
			steps[jobOf{job.file, job.id}] = job
			bazel := false
			for _, step := range job.steps {
				bazel = bazel || step.Uses == bazelTestStep
				label := step.Name
				if label == "" {
					label, _, _ = strings.Cut(strings.TrimSpace(step.Run), "\n")
				}
				for _, flag := range resultsActionRunFlags(step.Run) {
					problems = append(problems, fmt.Sprintf("%s, whose step %q runs a Go test with %s: the test binary then runs with -test.v=true, which wins over -test.v=test2json, and a line a test prints, such as --- PASS: <name>, reads as a pass of that test; remove the flag from the step, or name a job whose go test lines pass no -v and no -test.v", where, label, flag))
				}
			}
			configured := 0
			fromCaller := func(set resultsActionPatternSet) bool {
				source, _, _ := strings.Cut(set.From, "/")
				return source == job.ci
			}
			for _, configuration := range configurations {
				if configuration.Execution != "bazel" || configuration.Executor.Workflow != ".github/workflows/"+job.file ||
					configuration.Executor.Job != job.id || !slices.ContainsFunc(configuration.PatternSets, fromCaller) {
					continue
				}
				configured++
				for _, flag := range resultsActionVerbose(configuration.Flags, true) {
					problems = append(problems, fmt.Sprintf("%s, whose Bazel configuration %s in .github/ci/configurations.json passes %s: rules_go's wrapper gives the test -test.v=test2json and then the test arguments, so this -test.v wins, test.log loses its frame marks, and a line a test prints, such as --- PASS: <name>, converts to a pass of that test; remove the flag from the configuration, or name a job none of whose configurations passes one", where, configuration.Name, flag))
				}
			}
			if bazel && configured == 0 {
				problems = append(problems, fmt.Sprintf("%s, which runs %s, and no Bazel configuration of .github/ci/configurations.json has that job of that file as its executor with a pattern set from ci.yaml's job %s, so whether its Go tests run with -test.v is unknown", where, bazelTestStep, job.ci))
			}
		}
	}
	for _, key := range slices.SortedFunc(maps.Keys(counts), func(a, b jobOf) int { return strings.Compare(a.file+"\x00"+a.id, b.file+"\x00"+b.id) }) {
		want := resultsActionStepMinutes(counts[key])
		for _, step := range steps[key].steps {
			if minutes, ok := step.TimeoutMinutes.(int); step.Uses == "./.github/actions/dispatch-results" && (!ok || minutes < want) {
				problems = append(problems, fmt.Sprintf("%s's job %s runs its step of the action with timeout-minutes: %v, and %d checks name the job, whose writes take that step %d minutes (.github/actions/dispatch-results/README.md, The step's time bound): raise it to %d", key.file, key.id, step.TimeoutMinutes, counts[key], want, want))
			}
		}
	}
	return held, problems
}

// resultsActionStepMinutes is the timeout-minutes of the step of the action of a job that checks
// name: 192 s for the reads, the builds, Bun's install and the join, and 105 s for each check's
// write, a new token's 30 s and a call's 75 s, in whole minutes (.github/actions/dispatch-results/
// README.md, The step's time bound). A job that no check names takes a one-check job's minutes.
func resultsActionStepMinutes(checks int) int {
	return (192 + 105*max(checks, 1) + 59) / 60
}

// resultsActionVerbose is each word of flags, the flags of a go test or the words of a test
// binary's arguments, that sets -v or -test.v, whatever its value; with testArgs, only the words
// that --test_arg gives a test binary, as Bazel takes them.
func resultsActionVerbose(flags []string, testArgs bool) []string {
	var found []string
	for i, word := range flags {
		arg := word
		if testArgs {
			var ok bool
			if arg, ok = strings.CutPrefix(word, "--test_arg="); !ok {
				if word != "--test_arg" || i+1 == len(flags) {
					continue
				}
				arg, word = flags[i+1], word+" "+flags[i+1]
			}
		}
		flag, _, _ := strings.Cut(strings.TrimPrefix(strings.TrimPrefix(arg, "-"), "-"), "=")
		if strings.HasPrefix(arg, "-") && (flag == "v" || flag == "test.v") {
			found = append(found, word)
		}
	}
	return found
}

// resultsActionWords is the words of text before its first |, ; or & outside quotes, each
// without its quotes.
func resultsActionWords(text string) []string {
	var all []string
	var word strings.Builder
	var quote byte
	started := false
scan:
	for i := range len(text) {
		switch c := text[i]; {
		case quote != 0 && c == quote:
			quote = 0
		case quote != 0:
			word.WriteByte(c)
		case c == '\'' || c == '"':
			quote, started = c, true
		case c == '|' || c == ';' || c == '&':
			break scan
		case c == ' ' || c == '\t':
			if started {
				all, started = append(all, word.String()), false
				word.Reset()
			}
		default:
			word.WriteByte(c)
			started = true
		}
	}
	if started {
		all = append(all, word.String())
	}
	return all
}

// resultsActionGoTest finds a go test in a line of a run: script: the word go and, after it, the
// word test.
var resultsActionGoTest = regexp.MustCompile(`\bgo\b.*?\btest\b`)

// resultsActionRunFlags is each -v or -test.v that a line of script passes go test, or Bazel a
// test binary.
func resultsActionRunFlags(script string) []string {
	var found []string
	for _, line := range strings.Split(strings.ReplaceAll(script, "\\\n", " "), "\n") {
		if strings.HasPrefix(strings.TrimSpace(line), "#") {
			continue
		}
		if at := resultsActionGoTest.FindStringIndex(line); at != nil {
			found = append(found, resultsActionVerbose(resultsActionWords(line[at[1]:]), false)...)
		}
		found = append(found, resultsActionVerbose(resultsActionWords(line), true)...)
	}
	return found
}

// TestTheResultsActionHoldsEachCheckToAJobThatWritesIt is resultsActionCheckJobs on checks and
// jobs of its own: a check that a program runs, whose runner is go or models, is held to a job
// with a step of the action, and that step's timeout-minutes to the minutes the job's checks
// take (resultsActionStepMinutes).
func TestTheResultsActionHoldsEachCheckToAJobThatWritesIt(t *testing.T) {
	t.Parallel()
	check := func(id, runner string) specgraph.Check {
		return specgraph.Check{ID: id, Procedure: specgraph.ProcedureProgram, Test: &specgraph.Test{Runner: runner, Job: "ci-x / x"}}
	}
	job := func(reports bool, minutes int) map[string][]resultsActionCalledJob {
		var steps []resultsActionWorkflowStep
		if reports {
			steps = append(steps, resultsActionWorkflowStep{Uses: "./.github/actions/dispatch-results", TimeoutMinutes: minutes})
		}
		return map[string][]resultsActionCalledJob{"ci-x / x": {{ci: "ci-x", file: "ci-job-x.yaml", id: "x", reports: reports, steps: steps}}}
	}
	noJob := func(string) string { return "and no job makes it" }
	for _, row := range []struct {
		name   string
		checks []specgraph.Check
		named  map[string][]resultsActionCalledJob
		want   string
	}{
		{"one go check of a job whose step takes 5 minutes", []specgraph.Check{check("a", "go")}, job(true, 5), ""},
		{"two go checks of a job whose step takes 5 minutes", []specgraph.Check{check("a", "go"), check("b", "go")}, job(true, 5), "timeout-minutes: 5, and 2 checks name the job"},
		{"two go checks of a job whose step takes 7 minutes", []specgraph.Check{check("a", "go"), check("b", "go")}, job(true, 7), ""},
		{"a go check and a models check of a job whose step takes 5 minutes", []specgraph.Check{check("a", "go"), check("b", "models")}, job(true, 5), "timeout-minutes: 5, and 2 checks name the job"},
		{"a models check of a job with no step of the action", []specgraph.Check{check("a", "models")}, job(false, 0), "which has no step of the action"},
		{"a models check of a job whose step takes 5 minutes", []specgraph.Check{check("a", "models")}, job(true, 5), ""},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			held, problems := resultsActionCheckJobs(row.checks, row.named, nil, noJob)
			if held != len(row.checks) {
				t.Errorf("held %d checks, want %d", held, len(row.checks))
			}
			switch {
			case row.want == "" && len(problems) > 0:
				t.Errorf("refused %q, want no refusal", problems)
			case row.want != "" && (len(problems) != 1 || !strings.Contains(problems[0], row.want)):
				t.Errorf("refused %q, want one refusal that says %q", problems, row.want)
			}
		})
	}
}
