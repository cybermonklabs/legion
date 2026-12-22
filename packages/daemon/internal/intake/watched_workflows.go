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

// failedConclusions are the conclusions of a completed run of a watched workflow that make it a
// failed run. A cancelled run is one of them: GitHub ends a run cancelled when a job runs past its
// timeout, as it ends one a newer run replaced, and watchedRunNote tells the two apart.
var failedConclusions = []string{"failure", "timed_out", "startup_failure", "cancelled"}

// replacedReadBound bounds the read of whether a newer run replaced a cancelled one
// (ConsumerSpec.WatchedRunReplaced), so a GitHub that does not answer delays the alert no longer.
const replacedReadBound = 20 * time.Second

// replacedErrorRunes is how much of the read's error a cancelled run's alert keeps.
const replacedErrorRunes = 300

// foldWindow is how long after the first failed run of a watched workflow's alert the workflow's
// later failed runs share that alert (watchedFolds). One outage, such as hosted runners that cannot
// reach GitHub, fails every run of a workflow while it lasts; folded, it is one alert for each
// window rather than one for each run, and a workflow that keeps failing alerts again once a
// window has passed.
const foldWindow = 15 * time.Minute

// foldKept is how long before a run's end a watched workflow's alerts and successful runs are kept
// (watchedFolds), so a run delivered again or late keeps the alert it belongs to: a day, longer
// than the intake delivers a failing message again before it gives it up (defaultGiveUpAfter). A
// run delivered later than that opens an alert of its own, and the alert sink posts a key again on
// a later UTC day anyway.
const foldKept = 24 * time.Hour

// watchedTopic is one event of one entry of the project's `watched_workflows`.
type watchedTopic struct {
	workflow config.WatchedWorkflow
	event    string
}

// watchedRuns is the project's watched workflows as the GitHub consumer hears them: subjects is
// the default-branch subject of each event of each entry (watchedRunSubject), in the file's order
// and each once, topics is the entries and events of each subject, and folds is each workflow's
// alerts (watchedFolds), nil where the project watches none. Two entries whose names differ only
// where a subject writes `_` for a dot have one subject.
type watchedRuns struct {
	subjects []string
	topics   map[string][]watchedTopic
	folds    *watchedFolds
}

// newWatchedRuns is workflows as the GitHub consumer hears them (watchedRuns).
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

// watchedRunSubject is the subject on which Envoy publishes a completed run of the workflow file
// of repo that event started, when the run is of the repository's default branch: Envoy publishes
// it there only when the run's head branch is the repository's default branch and its head
// repository is the repository itself. It is the contracts' githubDefaultBranchWorkflowSubject
// (packages/contracts/src/subject.ts), with each dot of the file written `_`, as its
// sanitizeSubjectSegment writes it: a file and an event of `watched_workflows` hold no other
// character that function replaces (config's workflowFilePattern and gitHubTriggerEvents).
func watchedRunSubject(repo ghrepo.Repository, file, event string) string {
	return GitHubRepositoryPrefix(repo) + ".default_branch.workflow." + strings.ReplaceAll(file, ".", "_") + ".completed." + event
}

// filters is the GitHub consumer's filter for each watched subject of a repository that
// repositories does not hold. The filter of a repository in repositories takes each of that
// repository's subjects already (githubFilters), and JetStream refuses a consumer with two filters
// that overlap.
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

// workflow is the run's workflow as its alert names it, `<owner>/<repo>/<file>`: one name for each
// workflow, since the configuration refuses one workflow named in two entries.
func (r WatchedRun) workflow() string {
	return r.Workflow.Repository.String() + "/" + r.Workflow.File
}

func (r WatchedRun) ended(now func() time.Time) time.Time {
	if r.EndedAt.IsZero() {
		return now()
	}
	return r.EndedAt
}

// completedRun is the completed run a delivery of data on subject is, whatever its conclusion.
// There is one when subject is a watched subject, the envelope is GitHub's, and its payload is a
// completed run of that subject's repository, workflow file and event. Any other delivery is none:
// a run of another workflow, repository or event, a run on another branch (which Envoy publishes
// on no default-branch subject), and a payload that does not read. It reads only what the alert
// checks or keys on, so no text that the author of a workflow writes (its name, a commit message,
// a branch name) reaches the alert.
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

// alert is the run's own alert of project: the entry, the event, the conclusion and the run's
// link, built from the repository and the run's number, then note where there is one. It is keyed
// by the run's number and attempt, so another attempt of the same run is another failed run of its
// workflow (watchedFolds.fold), or, for a run the event gives no number of, by its envelope.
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

// watchedRunAlert is the alert run is, as the alert of its workflow it shares (watchedFolds.fold),
// and whether it alerts at all (watchedRunNote).
func watchedRunAlert(ctx context.Context, spec ConsumerSpec, run WatchedRun) (alertline.Alert, bool) {
	note, alerts := watchedRunNote(ctx, spec, run)
	if !alerts {
		return alertline.Alert{}, false
	}
	return spec.watched.folds.fold(run, run.alert(spec.Project, note), spec.Clock.Now), true
}

// watchedRunNote is the note of run's alert, and whether it alerts at all. A cancelled run is quiet
// when spec.WatchedRunReplaced answers that a newer run of the same workflow on the default branch,
// of an event the entry names, started before it ended: that newer run's own completion decides. A
// cancelled run alerts where that read fails or cannot be made, naming why, so no failed run is
// lost to the read. Any other failed run alerts with no read and no note.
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

// watchedFold is one alert of a watched workflow: the key of its first failed run's alert, that
// run's end, the key of the alert of each failed run it counts, and the alert of the newest of
// those runs by end, with that run's end.
type watchedFold struct {
	key      string
	opened   time.Time
	runs     map[string]struct{}
	newest   alertline.Alert
	newestAt time.Time
}

// workflowFolds is one watched workflow's alerts and the ends of its successful runs.
type workflowFolds struct {
	alerts    []*watchedFold
	successes []time.Time
}

// watchedFolds is each watched workflow's alerts and successful runs of the last foldKept, by the
// workflow's name (WatchedRun.workflow). It is held in memory alone: a daemon started again opens
// a workflow's alert anew at its next failed run.
type watchedFolds struct {
	mu        sync.Mutex
	workflows map[string]*workflowFolds
}

// fold is alert, the alert of run, a failed run of a watched workflow, as the alert of its
// workflow that run belongs to (workflowFolds.alertOf), or as a new one keyed by run's own where
// it belongs to none. That alert keeps the key of its first run's alert, so the alert sink, which
// posts one line for each key and UTC day, posts its later runs on no new line. Its link is its
// newest run's; once it counts more than one run, run's own text is followed by how many failed
// runs share it, when the first of them ended and which is the newest, so each run's alert line
// still names that run. A run counts once, however often it is delivered, and a run's end is now
// where the event gives none. A nil fold, of a spec normalizedSpec did not make, answers alert as
// it is.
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

// end records run, a successful run of a watched workflow, so that the workflow's next failed run
// opens a new alert: a failed run that ends after it shares no alert whose first run ended by it,
// a success in the same second as that first run counting as after it, since whole-second ends
// cannot order the two. A failed run that ended before it, delivered late, still shares the alert
// it belongs to. A nil fold records nothing.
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

// kept is the alerts and successful runs of run's workflow, with those that began more than
// foldKept before at let go. f.mu is held.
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

// alertOf is the alert of the workflow that a failed run, whose own alert is keyed key and which
// ended at at, belongs to: the alert that counts it already, so a run delivered again keeps its
// alert; else the latest-opened alert whose first run ended at or before at and less than
// foldWindow before it, with no successful run of the workflow ending between that first run's end
// and at, both included (watchedFolds.end); else none.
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

// cutRunes is text cut to at most limit runes.
func cutRunes(text string, limit int) string {
	if utf8.RuneCountInString(text) <= limit {
		return text
	}
	return string([]rune(text)[:limit]) + "…"
}
