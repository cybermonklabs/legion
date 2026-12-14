package api

import (
	"maps"
	"os"
	"path/filepath"
	"reflect"
	"regexp"
	"slices"
	"strings"
	"testing"

	"gopkg.in/yaml.v3"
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
func resultsActionCallerWorkflows(t *testing.T) {
	type workflowStep struct {
		If              string            `yaml:"if"`
		Uses            string            `yaml:"uses"`
		ContinueOnError any               `yaml:"continue-on-error"`
		With            map[string]string `yaml:"with"`
	}
	type workflowFile struct {
		On struct {
			WorkflowCall *struct {
				Secrets map[string]struct {
					Required *bool `yaml:"required"`
				} `yaml:"secrets"`
			} `yaml:"workflow_call"`
		} `yaml:"on"`
		Jobs map[string]struct {
			If      string         `yaml:"if"`
			Uses    string         `yaml:"uses"`
			With    map[string]any `yaml:"with"`
			Secrets any            `yaml:"secrets"`
			Steps   []workflowStep `yaml:"steps"`
		} `yaml:"jobs"`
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
		return file
	}
	const passed = "${{ secrets.DISPATCH_RESULTS }}"
	// The three secrets of the Bazel remote cache, which a job of ci.yaml passes by name to a
	// called file whose jobs use the cache (.github/ci-notes/ci-caches.md#the-remote-cache), are
	// that rule's; this one holds what a job passes beside them.
	cacheSecrets := map[string]bool{"LEGION_CACHE_BUCKET": true, "LEGION_CACHE_REGION": true, "LEGION_CACHE_WRITER_ROLE": true}
	ci := read(t, "ci.yaml")
	// resultsSecrets is what a job's secrets: holds beside the cache's three: a mapping less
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
	// place holds each step of the action in the called file to R4's if:, continue-on-error
	// and place, once for each file (placed) whichever jobs of ci.yaml call it.
	placed := map[string]bool{}
	place := func(called string, file workflowFile) {
		if placed[called] {
			return
		}
		placed[called] = true
		for _, id := range slices.Sorted(maps.Keys(file.Jobs)) {
			steps := file.Jobs[id].Steps
			want := len(steps) - 1
			if ciOk := slices.IndexFunc(steps, func(step workflowStep) bool { return step.Uses == ciOkStep }); ciOk >= 0 {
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
				if i != want {
					t.Errorf("%s's job %s runs the action as its step %d of %d, want the step just before its ci-ok report step, or its last where it has none (step %d)", called, id, i+1, len(steps), want+1)
				}
			}
		}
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
		reports := false
		for _, calledJob := range file.Jobs {
			if only := inputJob.FindStringSubmatch(strings.TrimSpace(calledJob.If)); only != nil && job.With["job"] != only[1] {
				continue
			}
			for _, step := range calledJob.Steps {
				if step.Uses != resultsStep {
					continue
				}
				reports = true
				if step.With["config"] != "${{ secrets.dispatch_results }}" {
					t.Errorf("%s's step of the action takes the config %q, want ${{ secrets.dispatch_results }}", called, step.With["config"])
				}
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
}
