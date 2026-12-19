package intake

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/alertline"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/ghrepo"
	"github.com/sjawhar/legion/daemon/internal/platform/pg"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/store/storetext"
)

// WorkflowRunFailed is the kind of the alert a failed run of a watched workflow is
// (alertline.Alert.Kind).
const WorkflowRunFailed = "workflow-run-failed"

// failedConclusions are the conclusions of a completed run of a watched workflow that make it a
// failed run. A cancelled run is one of them: GitHub ends a run cancelled when a job runs past its
// timeout, as it ends one a newer run replaced, and watchedRunAlert tells the two apart.
var failedConclusions = []string{"failure", "timed_out", "startup_failure", "cancelled"}

// replacedReadBound bounds the read of whether a newer run replaced a cancelled one
// (ConsumerSpec.WatchedRunReplaced), so a GitHub that does not answer delays the alert no longer.
const replacedReadBound = 20 * time.Second

// replacedErrorRunes is how much of the read's error a cancelled run's alert keeps.
const replacedErrorRunes = 300

// watchedTopic is one event of one entry of the project's `watched_workflows`.
type watchedTopic struct {
	workflow config.WatchedWorkflow
	event    string
}

// watchedRuns is the project's watched workflows as the GitHub consumer hears them: subjects is
// the default-branch subject of each event of each entry (watchedRunSubject), in the file's order
// and each once, and topics is the entries and events of each subject. Two entries whose names
// differ only where a subject writes `_` for a dot have one subject.
type watchedRuns struct {
	subjects []string
	topics   map[string][]watchedTopic
}

// newWatchedRuns is workflows as the GitHub consumer hears them (watchedRuns).
func newWatchedRuns(workflows []config.WatchedWorkflow) watchedRuns {
	if len(workflows) == 0 {
		return watchedRuns{}
	}
	runs := watchedRuns{topics: map[string][]watchedTopic{}}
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

// WatchedRun is a completed run of a watched workflow on its repository's default branch that
// failed (failedConclusions): the entry and the event it is a run of, its conclusion, its number
// and attempt (0 where the event gives none), the branch it ran on, its end (zero where the event
// gives none), and the id of the envelope that carried it.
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

// failedRun is the failed run a delivery of data on subject is. There is one when subject is a
// watched subject, the envelope is GitHub's, its payload is a completed run of that subject's
// repository, workflow file and event, and the run's conclusion is one of failedConclusions. Any
// other delivery is none: a run that succeeded, a run of another workflow, repository or event, a
// run on another branch (which Envoy publishes on no default-branch subject), and a payload that
// does not read. It reads only what the alert checks or keys on, so no text that the author of a
// workflow writes (its name, a commit message, a branch name) reaches the alert.
func (w watchedRuns) failedRun(subject string, data []byte) (WatchedRun, bool) {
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
	if kind != "workflow" || action != "completed" || !slices.Contains(failedConclusions, conclusion) {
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

// alert is the run's alert of project: the entry, the event, the conclusion and the run's link,
// built from the repository and the run's number, then note where there is one. It is keyed by
// the run's number and attempt, so another attempt of the same run alerts again, or, for a run the
// event gives no number of, by its envelope.
func (r WatchedRun) alert(project, note string) alertline.Alert {
	repository := r.Workflow.Repository.String()
	detail := repository + "/" + r.Workflow.File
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

// watchedRunAlert is the alert run is, and whether it alerts at all. A cancelled run is quiet when
// spec.WatchedRunReplaced answers that a newer run of the same workflow on the default branch, of
// an event the entry names, started before it ended: that newer run's own completion decides. A
// cancelled run alerts where that read fails or cannot be made, naming why, so no failed run is
// lost to the read. Any other failed run alerts with no read.
func watchedRunAlert(ctx context.Context, spec ConsumerSpec, run WatchedRun) (alertline.Alert, bool) {
	if run.Conclusion != "cancelled" {
		return run.alert(spec.Project, ""), true
	}
	const unread = "whether a newer run replaced it was not read: "
	switch {
	case spec.WatchedRunReplaced == nil:
		return run.alert(spec.Project, unread+"this daemon reads no newer run"), true
	case run.RunID == 0 || run.EndedAt.IsZero() || run.Branch == "":
		return run.alert(spec.Project, unread+"the event gives no run number, branch or end"), true
	}
	read, cancel := context.WithTimeout(ctx, replacedReadBound)
	defer cancel()
	replaced, err := spec.WatchedRunReplaced(read, run)
	if err != nil {
		return run.alert(spec.Project, unread+cutRunes(err.Error(), replacedErrorRunes)), true
	}
	if replaced {
		spec.Logger.Info("intake: a cancelled run of a watched workflow was replaced by a newer run, whose own completion decides; it alerts nothing",
			"repo", run.Workflow.Repository.String(), "workflow", run.Workflow.File, "event", run.Event, "run_id", run.RunID)
		return alertline.Alert{}, false
	}
	return run.alert(spec.Project, ""), true
}

// watchedRunAlertID is the processed_events id of the alert of a failed watched run that the
// delivery whose fact id is factID (envoyEnvelope.factID) carried: GitHub's delivery, under the
// daemon's own project, since the daemons of one database share the table and each sends its own
// project's alert.
func watchedRunAlertID(project, factID string) string {
	return "watched-run-alert:" + project + ":" + factID
}

// alertWatchedRun sends the alert of failed, the failed watched run decoded carried
// (watchedRunAlert), once for each delivery of GitHub's. A copy of the delivery the stream stores
// again, by a pull with its reply on the run's own subject or by GitHub's redelivery past the
// stream's duplicate window, comes after the alert sink's claim of the key for its day may have
// ended, so the alert is marked sent in processed_events, as a fact is, once the route took it, and
// a delivery processed_events holds sent is sent again by nothing, not even the read of a newer
// run. A failed read of that mark, and a failed delivery, are answered for the message to be
// delivered again; a route with no topic (alertline.ErrNoTopic) marks nothing, since the alert
// reached no one. A mark that fails after the route took the alert is logged at WARN: the alert
// reached its person, and only a copy stored again would send it again.
func (r consumerRun) alertWatchedRun(ctx context.Context, decoded decodedMessage, failed WatchedRun) error {
	ctx = pg.Worker(ctx, pg.ClassSupervise)
	id := watchedRunAlertID(r.spec.Project, decoded.EventID)
	sent, err := Applied(ctx, r.pool, decoded.Source, []string{id})
	if err != nil {
		return fmt.Errorf("read whether the alert of the failed watched run was sent: %w", err)
	}
	if sent[id] {
		r.spec.Logger.Info("intake: the alert of a failed watched run was sent for this delivery already; this copy of the delivery sends none",
			"repo", failed.Workflow.Repository.String(), "workflow", failed.Workflow.File, "run_id", failed.RunID, "event_id", decoded.EventID)
		return nil
	}
	alert, alerts := watchedRunAlert(ctx, r.spec, failed)
	if !alerts {
		return nil
	}
	if err := r.spec.Alerts.Deliver(ctx, alert); err != nil {
		return err
	}
	if err := store.Transact(ctx, r.pool, func(ctx context.Context, tx pgx.Tx) error {
		_, err := record.NewStore().MarkProcessed(ctx, tx, storetext.Text(decoded.Source), storetext.Text(id))
		return err
	}); err != nil {
		r.spec.Logger.Warn("intake: the alert of a failed watched run was sent and not marked sent; a copy of the delivery the stream stores again would send it again",
			"key", alert.Key, "event_id", decoded.EventID, "error", err)
	}
	return nil
}

// cutRunes is text cut to at most limit runes.
func cutRunes(text string, limit int) string {
	if utf8.RuneCountInString(text) <= limit {
		return text
	}
	return string([]rune(text)[:limit]) + "…"
}
