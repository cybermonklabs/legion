package main

import (
	"errors"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/mergebot"
	"gopkg.in/yaml.v3"
)

// The merge bot keeps the newest run of each check name, and GitHub reads a required check by its
// name alone, so a second job that can post a required check's name can post a pass that stands for
// the carrier's failure. This test holds each name of the required-check list in force to the jobs
// pinned here, in every workflow that runs on more than workflow_call; a workflow that only another
// calls posts its jobs' checks under the caller job's name.

// workflowsDir is the repository's .github/workflows from this package's directory, the checkout's
// under go test and the runfiles' under Bazel, which hold //:github_workflows.
var workflowsDir = filepath.Join("..", "..", "..", "..", ".github", "workflows")

// checkNames is the list of checks this test pins: the required set it is given (required-set
// holds ruleset 12331919 to cutoverChecks), the verdict the bot reads wherever the ruleset requires
// it (mergebot.CIOKCheck), and private-names, whose one poster this test holds whatever the
// required set holds: the merge bot reads it (mergebot.PrivateNamesCheck), so a pass from another
// job would read as the term-list scan's pass.
func checkNames(required map[string]int64) []string {
	names := []string{mergebot.CIOKCheck, mergebot.PrivateNamesCheck}
	for name := range required {
		names = append(names, name)
	}
	slices.Sort(names)
	return slices.Compact(names)
}

// carrier is a job that posts a required check: its workflow file, its job id, and its name: and
// if: as written, empty where it has none. GitHub evaluates a job's name only where its if: lets it
// run, and posts a skipped job's check as a pass, so the two together say where the check is posted.
// judgeNeeds, where set, is the NEEDS: of the job's step that runs judge: the judge finds a failed
// job only in the NEEDS it is handed, so an empty or narrower one passes a run whose job failed.
type carrier struct{ file, job, name, cond, judgeNeeds string }

// judge is the verdict step's script, which reads every job's result from its NEEDS.
const judge = ".github/scripts/ci-ok-judge.sh"

// carriers pins every job that may post a required check. A name with no carrier here is posted by
// an App, and no job may carry it. pr-title.yaml posts pr-title on the edited event, on which
// ci.yaml does not run; private-names.yaml posts private-names from the term-list scan on
// pull_request_target, and ci.yaml's job posts it from the public scan on a merge group and the
// merge bot's staging push.
var carriers = map[string][]carrier{
	"ci-ok": {{
		file:       "ci.yaml",
		job:        "ci-ok",
		name:       "${{ github.event_name == 'pull_request' && (needs.gate.outputs.check || 'ci-ok (not decided: the gate gave no decision)') || github.event_name == 'workflow_dispatch' && github.ref != 'refs/heads/main' && 'ci-ok (dispatch)' || 'ci-ok' }}",
		cond:       "${{ (github.event_name == 'merge_group' && always() || !cancelled()) && (github.event_name != 'workflow_dispatch' || (github.ref == 'refs/heads/main' && inputs.job == '' && inputs.two-builds-previous == '') || (startsWith(github.ref, 'refs/heads/force-march/') && inputs.job == '' && inputs.two-builds-previous == '' && (github.actor == 'sjawhar' || github.actor == 'sjawhar-agent[bot]'))) }}",
		judgeNeeds: "${{ toJSON(needs) }}",
	}},
	"pr-title": {{
		file: "ci.yaml",
		job:  "pr-title",
		name: "${{ github.event_name == 'workflow_dispatch' && 'pr-title (dispatch)' || github.event_name == 'schedule' && 'pr-title (schedule)' || 'pr-title' }}",
		cond: "github.event_name != 'workflow_dispatch' && github.event_name != 'push'",
	}, {
		file: "pr-title.yaml",
		job:  "pr-title",
		name: "${{ (github.event.changes.title || github.event.changes.body) && 'pr-title' || 'pr-title (no text edit)' }}",
		cond: "(github.event.changes.title || github.event.changes.body)",
	}},
	"private-names": {{
		file: "ci.yaml",
		job:  "private-names",
		name: "${{ (github.event_name == 'merge_group' || github.event_name == 'push' && github.run_attempt == '1') && 'private-names' || github.event_name == 'schedule' && 'private-names (schedule)' || 'private-names (not run)' }}",
		cond: "((github.event_name == 'merge_group' || github.event_name == 'push' && github.run_attempt == '1')) || github.event_name == 'schedule'",
	}, {
		file: "private-names.yaml",
		job:  "private-names",
		name: "${{ github.event.pull_request.head.repo.id == github.event.pull_request.base.repo.id && (github.event.action != 'edited' || github.event.changes.title || github.event.changes.body || github.event.changes.base) && 'private-names' || 'private-names (not run)' }}",
		cond: "github.event.pull_request.head.repo.id == github.event.pull_request.base.repo.id && (github.event.action != 'edited' || github.event.changes.title || github.event.changes.body || github.event.changes.base)",
	}},
}

// carrierFaults names each job of the workflows in dir that can carry a required check and is not
// one of its carriers, each carrier whose name: or if: is not the one pinned, each carrier whose
// judge step is gone or hands it another NEEDS: than the one pinned, each carrier that is gone,
// and each workflow that cannot be read.
func carrierFaults(dir string, names []string) []string {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return []string{err.Error()}
	}
	var faults []string
	seen := map[carrier]bool{}
	for _, entry := range entries {
		if ext := filepath.Ext(entry.Name()); entry.IsDir() || ext != ".yaml" && ext != ".yml" {
			continue
		}
		path := ".github/workflows/" + entry.Name()
		jobs, err := workflowJobs(filepath.Join(dir, entry.Name()))
		if err != nil {
			faults = append(faults, fmt.Sprintf("%s: %v, so this test cannot read which checks its jobs post", path, err))
			continue
		}
		for _, job := range jobs {
			for _, name := range names {
				if !carries(job, name) {
					continue
				}
				allowed := carriers[name]
				i := slices.IndexFunc(allowed, func(c carrier) bool { return c.file == entry.Name() && c.job == job.id })
				switch {
				case i < 0 && len(allowed) == 0:
					faults = append(faults, fmt.Sprintf("%s job %s can carry the required check %s, which an App posts and no job may carry", path, job.id, name))
				case i < 0:
					var posters []string
					for _, c := range allowed {
						posters = append(posters, ".github/workflows/"+c.file+" job "+c.job)
					}
					faults = append(faults, fmt.Sprintf("%s job %s can carry the required check %s, but only %s may post it: a second job of that name can post a pass that stands for its carrier's failure", path, job.id, name, strings.Join(posters, " and ")))
				default:
					pinned := allowed[i]
					seen[pinned] = true
					for _, field := range [][3]string{{"name:", job.name, pinned.name}, {"if:", job.cond, pinned.cond}} {
						if field[1] != field[2] {
							faults = append(faults, fmt.Sprintf("%s job %s posts the required check %s, and its %s is now %q, not %q, the text this test pins: a carrier's name: and if: say where its check is posted, so a change to either changes the pin with it", path, job.id, name, field[0], field[1], field[2]))
						}
					}
					switch {
					case pinned.judgeNeeds == "":
					case job.judgeNeeds == nil:
						faults = append(faults, fmt.Sprintf("%s job %s posts the required check %s, and no step of it runs %s, which judges every job of the run", path, job.id, name, judge))
					case *job.judgeNeeds != pinned.judgeNeeds:
						faults = append(faults, fmt.Sprintf("%s job %s posts the required check %s, and the NEEDS: of its step that runs %s is now %q, not %q: the judge finds a failed job only in the NEEDS it is handed, so an empty or narrower one passes a run whose job failed", path, job.id, name, judge, *job.judgeNeeds, pinned.judgeNeeds))
					}
				}
			}
		}
	}
	for _, name := range names {
		for _, c := range carriers[name] {
			if !seen[c] {
				faults = append(faults, fmt.Sprintf(".github/workflows/%s job %s, a carrier of the required check %s, is gone", c.file, c.job, name))
			}
		}
	}
	return faults
}

// workflowJob is a job's id and its name: and if: as written, empty where it has none, and the
// NEEDS: of its step that runs judge, nil where no step runs it.
type workflowJob struct {
	id, name, cond string
	judgeNeeds     *string
}

// workflowJobs reads a workflow's jobs, or none for a workflow that runs only when another calls it.
func workflowJobs(path string) ([]workflowJob, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	triggers, err := workflowTriggers(string(data))
	if err != nil {
		return nil, err
	}
	if len(triggers) == 1 && triggers[0] == "workflow_call" {
		return nil, nil
	}
	var doc yaml.Node
	if err := yaml.Unmarshal(data, &doc); err != nil {
		return nil, err
	}
	top, err := mappingPairs(&doc)
	if err != nil {
		return nil, err
	}
	node, found := top.values["jobs"]
	if !found {
		return nil, errors.New("it has no jobs: key")
	}
	jobs, err := mappingPairs(node)
	if err != nil {
		return nil, fmt.Errorf("its jobs: key %w", err)
	}
	out := make([]workflowJob, 0, len(jobs.keys))
	for _, key := range jobs.keys {
		fields, err := mappingPairs(jobs.values[key.Value])
		if err != nil {
			return nil, fmt.Errorf("its job %s %w", key.Value, err)
		}
		job := workflowJob{id: key.Value}
		for field, text := range map[string]*string{"name": &job.name, "if": &job.cond} {
			if value, found := fields.values[field]; found {
				if value.Kind != yaml.ScalarNode {
					return nil, fmt.Errorf("its job %s has a %s: that is not text", key.Value, field)
				}
				*text = value.Value
			}
		}
		if steps, found := fields.values["steps"]; found && steps.Kind == yaml.SequenceNode {
			for _, step := range steps.Content {
				stepFields, err := mappingPairs(step)
				if err != nil {
					return nil, fmt.Errorf("its job %s has a step this test cannot read: %w", key.Value, err)
				}
				if run, found := stepFields.values["run"]; !found || strings.TrimSpace(run.Value) != judge {
					continue
				}
				needs := ""
				if env, found := stepFields.values["env"]; found {
					envFields, err := mappingPairs(env)
					if err != nil {
						return nil, fmt.Errorf("its job %s's step that runs %s has an env: this test cannot read: %w", key.Value, judge, err)
					}
					if value, found := envFields.values["NEEDS"]; found {
						needs = value.Value
					}
				}
				job.judgeNeeds = &needs
			}
		}
		out = append(out, job)
	}
	return out, nil
}

// carries reports whether a job can post the check name: its id is the name, or its name: holds the
// name as a text outside an expression or a quoted literal inside one, whole or before " (". A name
// built another way (a format() call, a matrix value, a literal cut in two) is not read, and the
// review of a change to a workflow holds it.
func carries(job workflowJob, name string) bool {
	if job.id == name {
		return true
	}
	return slices.ContainsFunc(nameLiterals(job.name), func(literal string) bool {
		literal = strings.TrimSpace(literal)
		return literal == name || strings.HasPrefix(literal, name+" (")
	})
}

// nameLiterals is the text of a name: outside its ${{ }} expressions, and each single-quoted string
// inside one, read as GitHub reads an expression: it ends at the first }} outside a string, and a
// quote written twice in a string is one quote.
func nameLiterals(text string) []string {
	var literals []string
	for {
		start := strings.Index(text, "${{")
		if start < 0 {
			return append(literals, text)
		}
		literals = append(literals, text[:start])
		i, quoted := start+len("${{"), false
		var literal strings.Builder
	expression:
		for i < len(text) {
			switch c := text[i]; {
			case quoted && c == '\'' && strings.HasPrefix(text[i:], "''"):
				literal.WriteByte('\'')
				i += 2
			case quoted && c == '\'':
				literals = append(literals, literal.String())
				literal.Reset()
				quoted = false
				i++
			case quoted:
				literal.WriteByte(c)
				i++
			case c == '\'':
				quoted = true
				i++
			case strings.HasPrefix(text[i:], "}}"):
				i += 2
				break expression
			default:
				i++
			}
		}
		text = text[i:]
	}
}

func TestRequiredCheckCarriers(t *testing.T) {
	t.Parallel()
	if faults := carrierFaults(workflowsDir, checkNames(cutoverChecks)); len(faults) > 0 {
		t.Fatalf("the workflows of this tree:\n%s", strings.Join(faults, "\n"))
	}
}

// planted is one change to a scratch copy of the workflows: text appended to a file, a file's text
// replaced, or a file written whole or removed.
type planted struct {
	file, old, new, appended string
	remove                   bool
}

func TestRequiredCheckCarriersPlanted(t *testing.T) {
	t.Parallel()
	const job = "\n  %s:\n    name: %s\n    runs-on: ubuntu-24.04\n    steps:\n      - run: 'true'\n"
	withoutPrivateNames := maps.Clone(cutoverChecks)
	delete(withoutPrivateNames, mergebot.PrivateNamesCheck)
	// required is the required set a case reads in place of cutoverChecks.
	required := map[string]map[string]int64{
		"second private-names job with the required set read without private-names": withoutPrivateNames,
	}
	for _, tc := range []struct {
		name  string
		plant []planted
		want  []string
	}{
		{"second pr-title job in ci.yaml", []planted{{file: "ci.yaml", appended: sprintfJob(job, "title-again", "pr-title")}},
			[]string{".github/workflows/ci.yaml job title-again can carry the required check pr-title", "only .github/workflows/ci.yaml job pr-title and .github/workflows/pr-title.yaml job pr-title may post it"}},
		{"pr-title job id in a pull_request workflow", []planted{{file: "tests-closed.yaml", appended: "\n  pr-title:\n    runs-on: ubuntu-24.04\n    steps:\n      - run: 'true'\n"}},
			[]string{".github/workflows/tests-closed.yaml job pr-title can carry the required check pr-title"}},
		{"pr-title name expression in a pull_request_target workflow", []planted{{file: "private-names.yaml", appended: sprintfJob(job, "title", "${{ github.event.action == 'edited' && 'pr-title' || 'title' }}")}},
			[]string{".github/workflows/private-names.yaml job title can carry the required check pr-title"}},
		{"pr-title name with a suffix in another workflow", []planted{{file: "tests-closed.yaml", appended: sprintfJob(job, "title", "'pr-title (${{ github.event.action }})'")}},
			[]string{".github/workflows/tests-closed.yaml job title can carry the required check pr-title"}},
		{"changed pr-title name expression", []planted{{file: "ci.yaml", old: "'pr-title (schedule)'", new: "'pr-title (cron)'"}},
			[]string{".github/workflows/ci.yaml job pr-title posts the required check pr-title, and its name: is now"}},
		{"changed if: of pr-title.yaml's job", []planted{{file: "pr-title.yaml", old: "    if: (github.event.changes.title || github.event.changes.body)\n", new: "    if: github.event.action == 'edited'\n"}},
			[]string{".github/workflows/pr-title.yaml job pr-title posts the required check pr-title, and its if: is now"}},
		{"second ci-ok job in ci.yaml", []planted{{file: "ci.yaml", appended: sprintfJob(job, "verdict", "ci-ok")}},
			[]string{".github/workflows/ci.yaml job verdict can carry the required check ci-ok", "only .github/workflows/ci.yaml job ci-ok may post it"}},
		{"ci-ok's name on a dispatch", []planted{{file: "ci.yaml", old: "'ci-ok (dispatch)'", new: "'ci-ok'"}},
			[]string{".github/workflows/ci.yaml job ci-ok posts the required check ci-ok, and its name: is now"}},
		{"empty NEEDS of ci-ok's verdict step", []planted{{file: "ci.yaml", old: "NEEDS: ${{ toJSON(needs) }}", new: "NEEDS: '{}'"}},
			[]string{".github/workflows/ci.yaml job ci-ok posts the required check ci-ok, and the NEEDS: of its step that runs .github/scripts/ci-ok-judge.sh is now \"{}\""}},
		{"NEEDS of ci-ok's verdict step that holds one job", []planted{{file: "ci.yaml", old: "NEEDS: ${{ toJSON(needs) }}", new: "NEEDS: ${{ toJSON(needs.gate) }}"}},
			[]string{".github/workflows/ci.yaml job ci-ok posts the required check ci-ok, and the NEEDS: of its step that runs .github/scripts/ci-ok-judge.sh is now"}},
		{"ci-ok's verdict step gone", []planted{{file: "ci.yaml", old: "        run: .github/scripts/ci-ok-judge.sh", new: "        run: 'true'"}},
			[]string{".github/workflows/ci.yaml job ci-ok posts the required check ci-ok, and no step of it runs .github/scripts/ci-ok-judge.sh"}},
		{"second private-names job in ci.yaml", []planted{{file: "ci.yaml", appended: sprintfJob(job, "scan", "private-names")}},
			[]string{".github/workflows/ci.yaml job scan can carry the required check private-names", "only .github/workflows/ci.yaml job private-names and .github/workflows/private-names.yaml job private-names may post it"}},
		{"second private-names job with the required set read without private-names", []planted{{file: "ci.yaml", appended: sprintfJob(job, "scan", "private-names")}},
			[]string{".github/workflows/ci.yaml job scan can carry the required check private-names", "only .github/workflows/ci.yaml job private-names and .github/workflows/private-names.yaml job private-names may post it"}},
		{"private-names.yaml's carrier gone", []planted{{file: "private-names.yaml", remove: true}},
			[]string{".github/workflows/private-names.yaml job private-names, a carrier of the required check private-names, is gone"}},
		{"changed private-names name expression", []planted{{file: "private-names.yaml", old: "'private-names (not run)'", new: "'private-names'"}},
			[]string{".github/workflows/private-names.yaml job private-names posts the required check private-names, and its name: is now"}},
		{"changed if: of ci.yaml's private-names job", []planted{{file: "ci.yaml", old: "|| github.event_name == 'schedule'\n    runs-on", new: "|| github.event_name == 'pull_request'\n    runs-on"}},
			[]string{".github/workflows/ci.yaml job private-names posts the required check private-names, and its if: is now"}},
		{"job named merge-bot", []planted{{file: "tests-closed.yaml", appended: sprintfJob(job, "bot", "merge-bot")}},
			[]string{".github/workflows/tests-closed.yaml job bot can carry the required check merge-bot, which an App posts and no job may carry"}},
		{"job named Legion verification", []planted{{file: "ci.yaml", appended: sprintfJob(job, "verification", "Legion verification")}},
			[]string{".github/workflows/ci.yaml job verification can carry the required check Legion verification, which an App posts and no job may carry"}},
		{"carrier gone", []planted{{file: "pr-title.yaml", remove: true}},
			[]string{".github/workflows/pr-title.yaml job pr-title, a carrier of the required check pr-title, is gone"}},
		{"workflow that is not YAML", []planted{{file: "broken.yaml", appended: "on: [push\n"}},
			[]string{".github/workflows/broken.yaml:"}},
		{"pr-title job of a workflow only another calls", []planted{{file: "called.yaml", appended: "on: workflow_call\njobs:\n  pr-title:\n    runs-on: ubuntu-24.04\n    steps:\n      - run: 'true'\n"}}, nil},
		{"merge-bot inside a longer literal", []planted{{file: "tests-closed.yaml", appended: sprintfJob(job, "staging", "${{ startsWith(github.ref, 'refs/heads/automation/merge-bot/') && 'staging' || 'other' }}")}}, nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			set, found := required[tc.name]
			if !found {
				set = cutoverChecks
			}
			dir := scratchWorkflows(t, tc.plant)
			faults := strings.Join(carrierFaults(dir, checkNames(set)), "\n")
			if tc.want == nil && faults != "" {
				t.Fatalf("faults where the copy carries each required check once:\n%s", faults)
			}
			if tc.want != nil && faults == "" {
				t.Fatalf("no fault; want one naming %q", tc.want)
			}
			for _, want := range tc.want {
				if !strings.Contains(faults, want) {
					t.Errorf("faults do not name %q:\n%s", want, faults)
				}
			}
		})
	}
}

func sprintfJob(format, id, name string) string {
	return strings.Replace(strings.Replace(format, "%s", id, 1), "%s", name, 1)
}

// scratchWorkflows copies this tree's workflow files into a directory of the test's own and
// plants each change there.
func scratchWorkflows(t *testing.T, plants []planted) string {
	t.Helper()
	dir := t.TempDir()
	entries, err := os.ReadDir(workflowsDir)
	if err != nil {
		t.Fatal(err)
	}
	for _, entry := range entries {
		data, err := os.ReadFile(filepath.Join(workflowsDir, entry.Name()))
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, entry.Name()), data, 0o644); err != nil {
			t.Fatal(err)
		}
	}
	for _, p := range plants {
		path := filepath.Join(dir, p.file)
		if p.remove {
			if err := os.Remove(path); err != nil {
				t.Fatal(err)
			}
			continue
		}
		data, err := os.ReadFile(path)
		if err != nil && !os.IsNotExist(err) {
			t.Fatal(err)
		}
		text := string(data)
		if p.old != "" {
			if !strings.Contains(text, p.old) {
				t.Fatalf("%s holds no %q to replace", p.file, p.old)
			}
			text = strings.Replace(text, p.old, p.new, 1)
		}
		if err := os.WriteFile(path, []byte(text+p.appended), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	return dir
}
