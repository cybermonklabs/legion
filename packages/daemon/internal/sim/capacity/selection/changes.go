package selection

import (
	"encoding/json"
	"errors"
	"fmt"
	"strings"
)

// Changes is what ci.yaml's changes job reads that its workflow does not hold: the event's changed
// paths (with whether git read them), the filter base, and the selection-input entry that answers
// it. A recorded run's base is the one its changes-job log names (RecordedBase); a simulated
// run's is what its workflow's generator step names, where the base step's
// edited-migrations-base.sh answers MergeBase, the merge base of the head with the base branch as
// that step reads it at its own time. The evaluator runs none of the job's steps: it models each
// by what it runs.
type Changes struct {
	Paths        []string
	PathsRead    bool
	PathsGap     string
	RecordedBase *string
	MergeBase    func() (string, error)
	Resolve      func(base string) (*Entry, error)
}

// changesJob says whether a job is a changes job, one whose step `filter` runs the paths filter.
func changesJob(job *Job) bool {
	for _, step := range job.Steps {
		if step.ID == "filter" && strings.HasPrefix(step.Uses, "dorny/paths-filter@") {
			return true
		}
	}
	return false
}

func flagText(on bool) string {
	if on {
		return "true"
	}
	return ""
}

func fieldText(fields []Field, key string) (Field, bool) {
	for _, f := range fields {
		if f.Key == key {
			return f, true
		}
	}
	return Field{}, false
}

// modelSteps is the steps context of a changes job: each step with an id, in order, with its
// outputs as the step would write them, or empty where its `if:` skips it. It models the steps by
// what they run: the ref step (is_main), the scope step (every_job and two_builds_alone: a
// dispatch of main, of a tag or with every-job, and a schedule, select every job), the base step
// (the merge base edited-migrations-base.sh answers), the generator step (the $GITHUB_OUTPUT lines
// of the run that answers the filter base its CI_FILTERS_BASE names) and the paths filter (each
// filter of that run's <out> over the event's paths, and the list of those that matched). Any
// other step's outputs are a value the record does not hold.
func (wk *walk) modelSteps(job *Job, base *Scope) Strict {
	changes := wk.req.Changes
	steps := Strict{}
	contexts := map[string]any{}
	for name, value := range base.Contexts {
		contexts[name] = value
	}
	contexts["steps"] = steps
	scope := &Scope{Contexts: contexts, Status: Status{NeedsSucceeded: true}}
	resolved := false
	resolve := func(filterBase string) {
		if resolved {
			return
		}
		resolved = true
		if changes == nil || changes.Resolve == nil {
			wk.entryErr = errors.New("no selection input answers this event's filters")
			return
		}
		wk.entry, wk.entryErr = changes.Resolve(filterBase)
		if wk.entry != nil && wk.entryErr == nil {
			record, err := wk.entry.Record()
			if err != nil {
				wk.entry, wk.entryErr = nil, err
				return
			}
			wk.sel.Filters = &FilterUse{Directory: wk.entry.Directory, Label: record.PrecisionLabel, Base: filterBase}
		}
	}
	for _, step := range job.Steps {
		if step.ID == "" {
			continue
		}
		run, err := Condition(step.If, scope, false)
		if err != nil {
			steps[step.ID] = map[string]any{"outputs": Unheld{What: err.Error()}}
			continue
		}
		if !run {
			steps[step.ID] = map[string]any{"outputs": map[string]any{}}
			continue
		}
		var outputs any
		switch {
		case strings.Contains(step.Run, "is_main="):
			ref, err := Text("${{ github.ref }}", scope)
			if err != nil {
				outputs = Unheld{What: err.Error()}
				break
			}
			outputs = map[string]any{"is_main": fmt.Sprint(ref == "refs/heads/main")}
		case strings.Contains(step.Run, "every_job="):
			outputs = scopeStep(step, scope)
		case strings.Contains(step.Run, "edited-migrations-base.sh"):
			if changes == nil || changes.MergeBase == nil {
				outputs = map[string]any{"sha": Unheld{What: "the merge base the base step answers at the job's start"}}
				break
			}
			outputs = map[string]any{"sha": Memo(func() (any, error) { return changes.MergeBase() })}
		case strings.Contains(step.Run, "ci-filters-generate.sh"):
			filterBase := ""
			if changes != nil && changes.RecordedBase != nil {
				filterBase = *changes.RecordedBase
			} else if f, held := fieldText(step.Env, "CI_FILTERS_BASE"); held {
				filterBase, err = Text(f.Text, scope)
				if err != nil {
					wk.baseErr = err
					outputs = Unheld{What: "the filter base: " + err.Error()}
					break
				}
			}
			wk.base = filterBase
			resolve(filterBase)
			outputs = generatorOutputs(wk.entry, wk.entryErr)
		case strings.HasPrefix(step.Uses, "dorny/paths-filter@"):
			if wk.baseErr != nil {
				outputs = Unheld{What: "the filter base: " + wk.baseErr.Error()}
				break
			}
			resolve(wk.base)
			outputs = filterOutputs(wk.entry, wk.entryErr, step, changes)
		default:
			outputs = Unheld{What: "the outputs of the step " + step.ID + ", which a selection does not model"}
		}
		steps[step.ID] = map[string]any{"outputs": outputs}
	}
	return steps
}

// scopeStep models the scope step: two-builds-previous on a dispatch runs the two-build job
// alone, and fails beside main or every-job; a dispatch of main, of a ref outside refs/heads/ or
// with every-job, and a schedule, select every job.
func scopeStep(step Step, scope *Scope) any {
	env := func(name string) (string, error) {
		if f, held := fieldText(step.Env, name); held {
			return Text(f.Text, scope)
		}
		return "", nil
	}
	isMain, err := env("IS_MAIN")
	if err != nil {
		return Unheld{What: err.Error()}
	}
	everyJob, err := env("EVERY_JOB")
	if err != nil {
		return Unheld{What: err.Error()}
	}
	twoBuilds, err := env("TWO_BUILDS_PREVIOUS")
	if err != nil {
		return Unheld{What: err.Error()}
	}
	event, err := Text("${{ github.event_name }}", scope)
	if err != nil {
		return Unheld{What: err.Error()}
	}
	ref, err := Text("${{ github.ref }}", scope)
	if err != nil && event == "workflow_dispatch" {
		return Unheld{What: err.Error()}
	}
	alone := event == "workflow_dispatch" && twoBuilds != ""
	if alone && (isMain == "true" || everyJob == "true") {
		return Unheld{What: "the scope step fails: two-builds-previous beside main or every-job"}
	}
	every := !alone && event == "workflow_dispatch" && (isMain == "true" || everyJob == "true" || !strings.HasPrefix(ref, "refs/heads/"))
	if event == "schedule" {
		every = true
	}
	return map[string]any{"every_job": flagText(every), "two_builds_alone": flagText(alone)}
}

func generatorOutputs(entry *Entry, err error) any {
	if err != nil {
		return Unheld{What: err.Error()}
	}
	if entry == nil {
		return Unheld{What: "no generator run answers this event's filters"}
	}
	lines, err := ParseGitHubOutput(entry.GitHubOutput)
	if err != nil {
		return Unheld{What: entry.Directory + ": " + err.Error()}
	}
	out := map[string]any{}
	for name, value := range lines {
		out[name] = value
	}
	return out
}

// filterOutputs models dorny/paths-filter over the entry's <out>: each filter "true" where it
// matches one of the event's paths under the step's predicate-quantifier, else "false", and,
// where no filter is called changes, the JSON list of those that matched in the file's order.
func filterOutputs(entry *Entry, err error, step Step, changes *Changes) any {
	if err != nil {
		return Unheld{What: err.Error()}
	}
	if entry == nil {
		return Unheld{What: "no generator run answers this event's filters"}
	}
	if !changes.PathsRead {
		gap := changes.PathsGap
		if gap == "" {
			gap = "the event's changed paths were not read"
		}
		return Unheld{What: gap}
	}
	file, err := entry.Filters()
	if err != nil {
		return Unheld{What: entry.Directory + ": " + err.Error()}
	}
	quantifier := ""
	if f, held := fieldText(step.With, "predicate-quantifier"); held {
		quantifier = f.Text
	}
	out := map[string]any{}
	matched := []string{}
	named := false
	for _, f := range file.Filters {
		if f.Name == "changes" {
			named = true
		}
		ok, err := f.Matches(changes.Paths, quantifier)
		if err != nil {
			return Unheld{What: fmt.Sprintf("%s: filter %s: %v", entry.Directory, f.Name, err)}
		}
		out[f.Name] = fmt.Sprint(ok)
		if ok {
			matched = append(matched, f.Name)
		}
	}
	if !named {
		encoded, err := json.Marshal(matched)
		if err != nil {
			return Unheld{What: err.Error()}
		}
		out["changes"] = string(encoded)
	}
	return out
}

// FilterBase is the commit the changes job's generator step measures an event's change against,
// read from the workflow at its revision: the step's CI_FILTERS_BASE over the event and the base
// step, whose script answers mergeBase, the merge base of the head with the base branch at the
// job's start. A revision whose changes job runs no generator reads its committed filters file,
// and the base is "".
func FilterBase(w *Workflow, ev Event, mergeBase func() (string, error)) (string, error) {
	for _, job := range w.Jobs {
		if !changesJob(job) {
			continue
		}
		var base string
		seen := false
		sel := &Selection{}
		wk := &walk{req: &Request{Event: ev, Changes: &Changes{MergeBase: mergeBase, Resolve: func(b string) (*Entry, error) {
			base, seen = b, true
			return nil, errors.New("only the base was asked")
		}}}, sel: sel, github: ev.github()}
		scope := &Scope{Contexts: map[string]any{"github": wk.github, "inputs": ev.inputs(w), "needs": Strict{}, "matrix": Strict{}},
			Status: Status{NeedsSucceeded: true}}
		wk.modelSteps(job, scope)
		if wk.baseErr != nil {
			return "", wk.baseErr
		}
		if !seen {
			return "", fmt.Errorf("the changes job of %s reads no filters for this event", w.Path)
		}
		return base, nil
	}
	return "", fmt.Errorf("%s has no changes job", w.Path)
}
