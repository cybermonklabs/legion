package intake

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/sjawhar/legion/daemon/internal/alertline"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/ghrepo"
)

// WorkflowRunFailed is the kind of the alert a failed run of a watched workflow is
// (alertline.Alert.Kind).
const WorkflowRunFailed = "workflow-run-failed"

var failedConclusions = []string{"failure", "timed_out", "startup_failure", "cancelled"}

const replacedReadBound = 20 * time.Second

const replacedErrorRunes = 300

const foldWindow = 15 * time.Minute

const foldKept = 24 * time.Hour

type watchedTopic struct {
	workflow config.WatchedWorkflow
	event    string
}

type watchedRuns struct {
	subjects []string
	topics   map[string][]watchedTopic
	folds    *watchedFolds
}

func newWatchedRuns(workflows []config.WatchedWorkflow) watchedRuns {
	if len(workflows) == 0 {
		return watchedRuns{}
	}
	runs := watchedRuns{topics: map[string][]watchedTopic{}, folds: &watchedFolds{workflows: map[string]*workflowFolds{}}}
	for _, workflow := range workflows {
		for _, event := range workflow.Events {
			subject := watchedRunSubject(workflow.Repository, workflow.File, event)
			if _, named := runs.topics[subject]; !named {
				runs.subjects = append(runs.subjects, subject)
			}
			runs.topics[subject] = append(runs.topics[subject], watchedTopic{workflow: workflow, event: event})
		}
	}
	return runs
}

func watchedRunSubject(repo ghrepo.Repository, file, event string) string {
	return GitHubRepositoryPrefix(repo) + ".default_branch.workflow." + strings.ReplaceAll(file, ".", "_") + ".completed." + event
}

func (w watchedRuns) filters(repositories []ghrepo.Repository) []string {
	if len(w.subjects) == 0 {
		return nil
	}
	heard := make(map[string]bool, len(repositories))
	for _, repo := range repositories {
		heard[GitHubRepositoryPrefix(repo)] = true
	}
	var filters []string
	for _, subject := range w.subjects {
		if !heard[GitHubRepositoryPrefix(w.topics[subject][0].workflow.Repository)] {
			filters = append(filters, subject)
		}
	}
	return filters
}

// WatchedRun is a completed run of a watched workflow on its repository's default branch: the
// entry and the event it is a run of, its conclusion, its number and attempt (0 where the event
// gives none), the branch it ran on, its end (zero where the event gives none), and the id of the
// envelope that carried it.
type WatchedRun struct {
	Workflow   config.WatchedWorkflow
	Event      string
	Conclusion string
	RunID      int
	Attempt    int
	Branch     string
	EndedAt    time.Time
	EventID    string
}

func (r WatchedRun) failed() bool {
	return slices.Contains(failedConclusions, r.Conclusion)
}

func (r WatchedRun) workflow() string {
	return r.Workflow.Repository.String() + "/" + r.Workflow.File
}

func (r WatchedRun) ended(now func() time.Time) time.Time {
	if r.EndedAt.IsZero() {
		return now()
	}
	return r.EndedAt
}

func (w watchedRuns) completedRun(subject string, data []byte) (WatchedRun, bool) {
	topics := w.topics[subject]
	if len(topics) == 0 {
		return WatchedRun{}, false
	}
	var envelope envoyEnvelope
	if err := json.Unmarshal(data, &envelope); err != nil || envelope.Source != "github" {
		return WatchedRun{}, false
	}
	var raw map[string]json.RawMessage
	if err := json.Unmarshal([]byte(envelope.Payload), &raw); err != nil || raw == nil {
		return WatchedRun{}, false
	}
	kind, _ := rawString(raw, "kind")
	action, _ := rawString(raw, "action")
	conclusion, _ := rawString(raw, "conclusion")
	if kind != "workflow" || action != "completed" {
		return WatchedRun{}, false
	}
	repo, _ := rawString(raw, "repo")
	path, _ := rawString(raw, "path")
	event, _ := rawString(raw, "event")
	at := slices.IndexFunc(topics, func(topic watchedTopic) bool {
		return strings.EqualFold(topic.workflow.Repository.String(), repo) &&
			path == ".github/workflows/"+topic.workflow.File && event == topic.event
	})
	if at < 0 {
		return WatchedRun{}, false
	}
	run := WatchedRun{Workflow: topics[at].workflow, Event: topics[at].event, Conclusion: conclusion, EventID: envelope.EventID}
	if id, ok := rawNumber(raw, "run_id"); ok && id > 0 {
		run.RunID = id
		run.Attempt = 1
		if attempt, ok := rawNumber(raw, "run_attempt"); ok && attempt > 0 {
			run.Attempt = attempt
		}
	}
	run.Branch, _ = rawString(raw, "head_branch")
	if ended, ok := rawString(raw, "updated_at"); ok {
		run.EndedAt, _ = time.Parse(time.RFC3339, ended)
	}
	return run, true
}

func (r WatchedRun) alert(project, note string) alertline.Alert {
	repository := r.Workflow.Repository.String()
	detail := r.workflow()
	text := fmt.Sprintf("%s: a %s run on the repository's default branch ended %s", detail, r.Event, r.Conclusion)
	key := "event/" + r.EventID
	var runURL string
	if r.RunID > 0 {
		runURL = "https://github.com/" + repository + "/actions/runs/" + strconv.Itoa(r.RunID)
		text += ": " + runURL
		key = "run/" + repository + "/" + strconv.Itoa(r.RunID) + "/" + strconv.Itoa(r.Attempt)
	} else {
		text += "; the event gives no run number"
	}
	if note != "" {
		text += "; " + note
	}
	return alertline.Alert{Project: project, Kind: WorkflowRunFailed, Issue: project, Detail: detail, URL: runURL, Key: key, Text: text}
}

func watchedRunAlert(ctx context.Context, spec ConsumerSpec, run WatchedRun) (alertline.Alert, bool) {
	note, alerts := watchedRunNote(ctx, spec, run)
	if !alerts {
		return alertline.Alert{}, false
	}
	return spec.watched.folds.fold(run, run.alert(spec.Project, note), spec.Clock.Now), true
}

func watchedRunNote(ctx context.Context, spec ConsumerSpec, run WatchedRun) (string, bool) {
	if run.Conclusion != "cancelled" {
		return "", true
	}
	const unread = "whether a newer run replaced it was not read: "
	switch {
	case spec.WatchedRunReplaced == nil:
		return unread + "this daemon reads no newer run", true
	case run.RunID == 0 || run.EndedAt.IsZero() || run.Branch == "":
		return unread + "the event gives no run number, branch or end", true
	}
	read, cancel := context.WithTimeout(ctx, replacedReadBound)
	defer cancel()
	replaced, err := spec.WatchedRunReplaced(read, run)
	if err != nil {
		return unread + cutRunes(err.Error(), replacedErrorRunes), true
	}
	if replaced {
		spec.Logger.Info("intake: a cancelled run of a watched workflow was replaced by a newer run, whose own completion decides; it alerts nothing",
			"repo", run.Workflow.Repository.String(), "workflow", run.Workflow.File, "event", run.Event, "run_id", run.RunID)
		return "", false
	}
	return "", true
}

type watchedFold struct {
	key      string
	opened   time.Time
	runs     map[string]struct{}
	newest   alertline.Alert
	newestAt time.Time
}

type workflowFolds struct {
	alerts    []*watchedFold
	successes []time.Time
}

type watchedFolds struct {
	mu        sync.Mutex
	workflows map[string]*workflowFolds
}

func (f *watchedFolds) fold(run WatchedRun, alert alertline.Alert, now func() time.Time) alertline.Alert {
	if f == nil {
		return alert
	}
	at := run.ended(now)
	f.mu.Lock()
	defer f.mu.Unlock()
	workflow := f.kept(run, at)
	shared := workflow.alertOf(alert.Key, at)
	if shared == nil {
		shared = &watchedFold{key: alert.Key, opened: at, runs: map[string]struct{}{}}
		workflow.alerts = append(workflow.alerts, shared)
	}
	if _, counted := shared.runs[alert.Key]; !counted {
		shared.runs[alert.Key] = struct{}{}
		if len(shared.runs) == 1 || !at.Before(shared.newestAt) {
			shared.newest, shared.newestAt = alert, at
		}
	}
	folded := alert
	folded.Key, folded.URL = shared.key, shared.newest.URL
	if count := len(shared.runs); count > 1 {
		newest := "the newest " + shared.newest.URL
		switch {
		case shared.newest.Key == alert.Key:
			newest = "this run the newest"
		case shared.newest.URL == "":
			newest = "the newest one with no run number"
		}
		folded.Text += fmt.Sprintf("; %d failed runs of the workflow since %s share this alert, %s",
			count, shared.opened.UTC().Format(time.RFC3339), newest)
	}
	return folded
}

func (f *watchedFolds) end(run WatchedRun, now func() time.Time) {
	if f == nil {
		return
	}
	at := run.ended(now)
	f.mu.Lock()
	defer f.mu.Unlock()
	workflow := f.kept(run, at)
	if !slices.ContainsFunc(workflow.successes, at.Equal) {
		workflow.successes = append(workflow.successes, at)
	}
}

func (f *watchedFolds) kept(run WatchedRun, at time.Time) *workflowFolds {
	name := run.workflow()
	workflow := f.workflows[name]
	if workflow == nil {
		workflow = &workflowFolds{}
		f.workflows[name] = workflow
	}
	horizon := at.Add(-foldKept)
	workflow.alerts = slices.DeleteFunc(workflow.alerts, func(alert *watchedFold) bool { return alert.opened.Before(horizon) })
	workflow.successes = slices.DeleteFunc(workflow.successes, func(ended time.Time) bool { return ended.Before(horizon) })
	return workflow
}

func (w *workflowFolds) alertOf(key string, at time.Time) *watchedFold {
	var belongs *watchedFold
	for _, alert := range w.alerts {
		if _, counted := alert.runs[key]; counted {
			return alert
		}
		if at.Before(alert.opened) || at.Sub(alert.opened) >= foldWindow || (belongs != nil && !alert.opened.After(belongs.opened)) {
			continue
		}
		if !slices.ContainsFunc(w.successes, func(ended time.Time) bool { return !ended.Before(alert.opened) && !ended.After(at) }) {
			belongs = alert
		}
	}
	return belongs
}

func cutRunes(text string, limit int) string {
	if utf8.RuneCountInString(text) <= limit {
		return text
	}
	return string([]rune(text)[:limit]) + "…"
}
