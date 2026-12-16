package intake

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"maps"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nats-io/nats.go/jetstream"
	"google.golang.org/api/option"

	"github.com/sjawhar/legion/daemon/internal/alertline"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/ghanswer/ghanswertest"
	"github.com/sjawhar/legion/daemon/internal/ghrepo"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

// watchedRunEnvelope is Envoy's envelope of a completed workflow run, as its own normalizer wrote
// one from a real sjawhar/legion release.yaml push run on main (the workflow-run-completed
// golden), with each of fields put in place of the golden's own.
func watchedRunEnvelope(t *testing.T, id string, fields map[string]any) []byte {
	t.Helper()
	data, err := os.ReadFile(filepath.Join("..", "..", "..", "contracts", "fixtures", "github-envelopes", "workflow-run-completed.json"))
	if err != nil {
		t.Fatal(err)
	}
	var golden struct {
		Payload map[string]any `json:"payload"`
	}
	if err := json.Unmarshal(data, &golden); err != nil {
		t.Fatalf("decode the workflow-run-completed golden: %v", err)
	}
	maps.Copy(golden.Payload, fields)
	payload, err := json.Marshal(golden.Payload)
	if err != nil {
		t.Fatal(err)
	}
	return envelopeJSON(t, id, "github", string(payload))
}

// alertLines is each entry of logs, a JSON log, whose message is the alert line's.
func alertLines(t *testing.T, logs string) []map[string]any {
	t.Helper()
	var lines []map[string]any
	for line := range strings.SplitSeq(strings.TrimSpace(logs), "\n") {
		if line == "" {
			continue
		}
		var entry map[string]any
		if err := json.Unmarshal([]byte(line), &entry); err != nil {
			t.Fatalf("the log wrote %q, which is no JSON entry: %v", line, err)
		}
		if entry["msg"] == alertline.Message {
			lines = append(lines, entry)
		}
	}
	return lines
}

// withRunFields is base with each of fields put in place of its own.
func withRunFields(base, fields map[string]any) map[string]any {
	run := maps.Clone(base)
	maps.Copy(run, fields)
	return run
}

// heldRun is watchedRunEnvelope's envelope of id with fields, which github then holds as GitHub
// holds the run the envelope names (ghanswertest.GitHub.HoldDelivered), so its read-back confirms it.
func heldRun(t *testing.T, github *ghanswertest.GitHub, id string, fields map[string]any) []byte {
	t.Helper()
	envelope := watchedRunEnvelope(t, id, fields)
	if err := github.HoldDelivered(envelope); err != nil {
		t.Fatalf("hold the run of %s: %v", id, err)
	}
	return envelope
}

// alertTopic is a stand-in for Pub/Sub's REST API: it counts each publish, refuses the first
// refuse of them, and keeps the program notification each publish it takes carries, decoded.
type alertTopic struct {
	mu       sync.Mutex
	refuse   int
	attempts int
	taken    []map[string]string
}

func (a *alertTopic) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.attempts++
	if a.attempts <= a.refuse {
		w.WriteHeader(http.StatusServiceUnavailable)
		_, _ = w.Write([]byte(`{"error":{"code":503,"message":"The service is currently unavailable.","status":"UNAVAILABLE"}}`))
		return
	}
	var request struct {
		Messages []struct {
			Data string `json:"data"`
		} `json:"messages"`
	}
	body, _ := io.ReadAll(r.Body)
	if err := json.Unmarshal(body, &request); err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	for _, message := range request.Messages {
		data, _ := base64.StdEncoding.DecodeString(message.Data)
		var notification map[string]string
		if err := json.Unmarshal(data, &notification); err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		a.taken = append(a.taken, notification)
	}
	_, _ = w.Write([]byte(`{"messageIds":["1"]}`))
}

func (a *alertTopic) state() (int, []map[string]string) {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.attempts, append([]map[string]string(nil), a.taken...)
}

// alertRoute is CAPTURE's alert route to topic's stand-in, logging to logger.
func alertRoute(t *testing.T, logger *slog.Logger, topic *alertTopic) *alertline.Route {
	t.Helper()
	server := httptest.NewServer(topic)
	t.Cleanup(server.Close)
	route, err := alertline.NewRoute(context.Background(), logger, "CAPTURE", "projects/scratch-project/topics/alerts-to-slack",
		option.WithEndpoint(server.URL+"/"), option.WithoutAuthentication())
	if err != nil {
		t.Fatalf("NewRoute: %v", err)
	}
	return route
}

// The GitHub consumer hears a watched workflow of a repository it hears nothing else of on that
// workflow's default-branch subject alone, and a failed run there is one alert: one alert line,
// and one program notification published to the deployment's alert topic, keyed by the run and
// its attempt, with the project, the kind and the run's link, and no fact, so nothing of it
// reaches a handler or, through one, the controller. Every other delivery is quiet: the same
// workflow's successful run, its failed run on another branch, a failed run of another workflow
// or of another event of that repository, a payload on the watched subject that names another
// workflow, and, of a repository the consumer hears, a watched workflow's failed run on another
// branch, its successful default-branch run and another workflow's failed default-branch run. The
// one alert is the control: a log or a topic the test could not read would show none.
func TestAFailedRunOfAWatchedWorkflowIsOneAlertAndNoFact(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	createWrites(t, pool)
	js, stream := testJetStream(t)
	var logs lockedBuffer
	spec := consumerSpec(&logs)
	spec.Logger = slog.New(slog.NewJSONHandler(&logs, nil))
	topic := &alertTopic{}
	spec.Alerts = alertRoute(t, spec.Logger, topic)
	github := &ghanswertest.GitHub{}
	spec = spec.WithGitHub(github)
	spec.WatchedWorkflows = []config.WatchedWorkflow{
		{Repository: ghrepo.MustParse("acme/gadgets"), File: "nightly.yaml", Events: []string{"schedule"}},
		{Repository: ghrepo.MustParse("sjawhar/legion"), File: "release.yaml", Events: []string{"push"}},
	}
	consumers, err := OpenConsumers(context.Background(), js, pool, spec)
	if err != nil {
		t.Fatalf("OpenConsumers: %v", err)
	}
	nightly := "notifications.github.acme.gadgets.default_branch.workflow.nightly_yaml.completed.schedule"
	if got, want := consumerInfo(t, stream, githubConsumerName(spec.Project)).Config.FilterSubjects,
		[]string{"notifications.github.sjawhar.legion.>", nightly}; !slices.Equal(got, want) {
		t.Fatalf("GitHub consumer filters = %v, want %v: the heard repository's, and the one watched subject of a repository it hears nothing else of", got, want)
	}
	stop := runConsumers(t, consumers, writeHandler("github", nil))
	defer stop()

	gadgets := map[string]any{"repo": "acme/gadgets", "path": ".github/workflows/nightly.yaml", "event": "schedule", "conclusion": "failure"}
	legion := map[string]any{"conclusion": "failure"}
	feature := map[string]any{"branch": "feature", "head_branch": "feature"}
	deliveries := []struct {
		subject string
		fields  map[string]any
	}{
		{nightly, withRunFields(gadgets, map[string]any{"run_id": "41000000001"})},
		{nightly, withRunFields(gadgets, map[string]any{"run_id": "41000000002", "conclusion": "success"})},
		{"notifications.github.acme.gadgets.workflow.nightly_yaml.completed",
			withRunFields(withRunFields(gadgets, feature), map[string]any{"run_id": "41000000003"})},
		{"notifications.github.acme.gadgets.default_branch.workflow.deploy_yaml.completed.schedule",
			withRunFields(gadgets, map[string]any{"run_id": "41000000004", "path": ".github/workflows/deploy.yaml"})},
		{"notifications.github.acme.gadgets.default_branch.workflow.nightly_yaml.completed.push",
			withRunFields(gadgets, map[string]any{"run_id": "41000000005", "event": "push"})},
		{nightly, withRunFields(gadgets, map[string]any{"run_id": "41000000006", "path": ".github/workflows/deploy.yaml"})},
		{"notifications.github.sjawhar.legion.workflow.release_yaml.completed",
			withRunFields(withRunFields(legion, feature), map[string]any{"run_id": "41000000007"})},
		{"notifications.github.sjawhar.legion.default_branch.workflow.release_yaml.completed.push",
			withRunFields(legion, map[string]any{"run_id": "41000000008", "conclusion": "success"})},
		// The last delivery is on a subject of the repository the consumer hears, so its
		// acknowledgement says that every delivery the consumer takes before it was handled.
		{"notifications.github.sjawhar.legion.default_branch.workflow.ci_yaml.completed.push",
			withRunFields(legion, map[string]any{"run_id": "41000000009", "path": ".github/workflows/ci.yaml"})},
	}
	var last *jetstream.PubAck
	for i, delivery := range deliveries {
		last = publish(t, js, delivery.subject, heldRun(t, github, fmt.Sprintf("watched-run-%d", i), delivery.fields))
	}
	assertAcknowledgedThrough(t, stream, githubConsumerName(spec.Project), last)

	const text = "acme/gadgets/nightly.yaml: a schedule run on the repository's default branch ended failure: https://github.com/acme/gadgets/actions/runs/41000000001"
	alerts := alertLines(t, logs.String())
	if len(alerts) != 1 {
		t.Fatalf("the deliveries wrote %d alert lines, want the one of the failed nightly run: %v", len(alerts), alerts)
	}
	want := map[string]any{"level": "WARN", "project": "CAPTURE", "kind": WorkflowRunFailed, "issue": "CAPTURE",
		"key": "run/acme/gadgets/41000000001/1", "text": text}
	for key, value := range want {
		if alerts[0][key] != value {
			t.Errorf("the alert's %s is %v, want %v", key, alerts[0][key], value)
		}
	}
	if _, named := alerts[0]["role"]; named {
		t.Errorf("the alert names role %v, want none", alerts[0]["role"])
	}
	_, taken := topic.state()
	if len(taken) != 1 {
		t.Fatalf("the alert topic took %v, want the failed nightly run's alert once", taken)
	}
	wantPublished := map[string]string{"origin": "agent-infra", "program": "Legion daemon of CAPTURE",
		"subject": "Legion daemon of CAPTURE: " + WorkflowRunFailed + " on CAPTURE: acme/gadgets/nightly.yaml",
		"url":     "https://github.com/acme/gadgets/actions/runs/41000000001",
		"key":     "legion/CAPTURE/run/acme/gadgets/41000000001/1", "state": "firing",
		"summary": WorkflowRunFailed + " on CAPTURE: acme/gadgets/nightly.yaml", "instructions": text}
	for key, value := range wantPublished {
		if taken[0][key] != value {
			t.Errorf("the published alert's %s is %q, want %q", key, taken[0][key], value)
		}
	}
	if count := writeCount(t, pool); count != 0 {
		t.Fatalf("the deliveries applied %d facts, want none: a watched run is no fact, so nothing of it reaches a handler", count)
	}
}

// A failed run whose alert the topic refuses is naked and delivered again, and the alert reaches
// the topic once the topic takes it: the run is not acknowledged while its alert reached nobody.
// The control is the topic's count of refused publishes, which the redelivery passes.
func TestAWatchedRunsAlertTheTopicRefusesIsDeliveredAgain(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	js, stream := testJetStream(t)
	var logs lockedBuffer
	spec := consumerSpec(&logs)
	spec.Logger = slog.New(slog.NewJSONHandler(&logs, nil))
	topic := &alertTopic{refuse: 2}
	spec.Alerts = alertRoute(t, spec.Logger, topic)
	github := &ghanswertest.GitHub{}
	spec = spec.WithGitHub(github)
	spec.WatchedWorkflows = []config.WatchedWorkflow{
		{Repository: ghrepo.MustParse("acme/gadgets"), File: "nightly.yaml", Events: []string{"schedule"}},
	}
	stop := startConsume(t, js, spec, pool)
	defer stop()
	nightly := "notifications.github.acme.gadgets.default_branch.workflow.nightly_yaml.completed.schedule"
	last := publish(t, js, nightly, heldRun(t, github, "watched-run-refused", map[string]any{
		"repo": "acme/gadgets", "path": ".github/workflows/nightly.yaml", "event": "schedule", "conclusion": "timed_out", "run_id": "51"}))
	testwait.Eventually(t, "the alert topic takes the run's alert after its refusals", func() bool {
		_, taken := topic.state()
		return len(taken) == 1
	})
	assertAcknowledgedThrough(t, stream, githubConsumerName(spec.Project), last)
	attempts, taken := topic.state()
	if attempts < 3 || taken[0]["key"] != "legion/CAPTURE/run/acme/gadgets/51/1" {
		t.Fatalf("the topic saw %d publishes and took %v, want the run's alert taken at the third publish or later", attempts, taken)
	}
}

// A failed run whose alert has no topic to go to (a rebuilt project's daemon started with no
// alert topic, alertline.ErrNoTopic) is acknowledged at its first delivery: no redelivery reaches a
// person while the daemon runs with no topic, and a give-up would queue an intake-gave-up notice,
// which is a wake the controller is told. The route writes the run's alert line and its line at
// ERROR; no failure is recorded and nothing is given up, though the bound here gives a message up
// at its second failed delivery and the project's controller is registered, so a nak would show
// as a give-up notice. The control is TestAWatchedRunsAlertTheTopicRefusesIsDeliveredAgain, whose
// refused publish is naked and delivered again.
func TestAWatchedRunsAlertWithNoTopicIsAcknowledgedAndGivesNothingUp(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	registerCaptureController(t, pool)
	js, stream := testJetStream(t)
	var logs lockedBuffer
	spec := consumerSpec(&logs)
	spec.Logger = slog.New(slog.NewJSONHandler(&logs, nil))
	spec.GiveUpDeliveries, spec.GiveUpAfter = 1, time.Nanosecond
	github := &ghanswertest.GitHub{}
	spec = spec.WithGitHub(github)
	spec.WatchedWorkflows = []config.WatchedWorkflow{
		{Repository: ghrepo.MustParse("acme/gadgets"), File: "nightly.yaml", Events: []string{"schedule"}},
	}
	stop := startConsume(t, js, spec, pool)
	defer stop()
	nightly := "notifications.github.acme.gadgets.default_branch.workflow.nightly_yaml.completed.schedule"
	last := publish(t, js, nightly, heldRun(t, github, "watched-run-no-topic", map[string]any{
		"repo": "acme/gadgets", "path": ".github/workflows/nightly.yaml", "event": "schedule", "conclusion": "failure", "run_id": "61"}))
	assertAcknowledgedThrough(t, stream, githubConsumerName(spec.Project), last)
	if alerts := alertLines(t, logs.String()); len(alerts) == 0 || alerts[0]["key"] != "run/acme/gadgets/61/1" {
		t.Fatalf("the run wrote the alert lines %v, want the run's alert line", alerts)
	}
	if !strings.Contains(logs.String(), `"msg":"`+alertline.NoRecipientMessage+`"`) {
		t.Fatalf("the run wrote no line that its alert reached no one: %s", logs.String())
	}
	var failures int
	if err := pool.QueryRow(context.Background(), `select count(*) from intake_failures`).Scan(&failures); err != nil {
		t.Fatalf("read the intake failures: %v", err)
	}
	if failures != 0 {
		t.Fatalf("the run left %d intake failures, want none: an alert with no topic is no failed delivery", failures)
	}
	if notices, _ := giveUpNotices(t, pool); notices != 0 {
		t.Fatalf("the run queued %d intake-gave-up notices, want none: the controller is told no watched run", notices)
	}
}

// The GitHub consumer filters each watched subject exactly where it hears no other subject of
// that subject's repository, each subject once, whatever repositories it hears: JetStream refuses
// a consumer whose filters overlap, so each SetRepositories below would fail if a watched subject
// stayed beside its repository's filter. Two entries whose repositories differ only where a
// subject writes `_` for a dot have one subject, filtered once. A consumer that hears no
// repository filters its watched subjects alone.
func TestTheGitHubConsumerFiltersAWatchedSubjectOnlyWhereItHearsNoOtherSubjectOfItsRepository(t *testing.T) {
	t.Parallel()
	js, stream := testJetStream(t)
	spec := consumerSpec(&lockedBuffer{})
	spec.WatchedWorkflows = []config.WatchedWorkflow{
		{Repository: ghrepo.MustParse("acme/gadgets"), File: "nightly.yaml", Events: []string{"schedule", "workflow_dispatch"}},
		{Repository: ghrepo.MustParse("acme/x.y"), File: "a.yml", Events: []string{"schedule"}},
		{Repository: ghrepo.MustParse("acme/x_y"), File: "a.yml", Events: []string{"schedule"}},
	}
	consumers, err := OpenConsumers(context.Background(), js, migratedPool(t), spec)
	if err != nil {
		t.Fatalf("OpenConsumers: %v", err)
	}
	const (
		schedule   = "notifications.github.acme.gadgets.default_branch.workflow.nightly_yaml.completed.schedule"
		dispatched = "notifications.github.acme.gadgets.default_branch.workflow.nightly_yaml.completed.workflow_dispatch"
		dotted     = "notifications.github.acme.x_y.default_branch.workflow.a_yml.completed.schedule"
	)
	for _, row := range []struct {
		name  string
		heard []ghrepo.Repository
		want  []string
	}{
		{"the boot's repository", nil, []string{"notifications.github.sjawhar.legion.>", schedule, dispatched, dotted}},
		{"no repository", []ghrepo.Repository{}, []string{schedule, dispatched, dotted}},
		{"the watched workflow's repository", []ghrepo.Repository{ghrepo.MustParse("acme/gadgets")},
			[]string{"notifications.github.acme.gadgets.>", dotted}},
		{"the dotted repository", []ghrepo.Repository{ghrepo.MustParse("acme/x.y")},
			[]string{"notifications.github.acme.x_y.>", schedule, dispatched}},
	} {
		if row.heard != nil {
			if err := consumers.SetRepositories(context.Background(), row.heard); err != nil {
				t.Fatalf("%s: SetRepositories: %v", row.name, err)
			}
		}
		if got := consumerInfo(t, stream, githubConsumerName(spec.Project)).Config.FilterSubjects; !slices.Equal(got, row.want) {
			t.Errorf("%s: GitHub consumer filters = %v, want %v", row.name, got, row.want)
		}
	}
}

// A completed run of a watched workflow is a failed run only for a conclusion that is a failure:
// failure, timed_out, startup_failure and cancelled. The other conclusions GitHub gives, and a
// payload whose conclusion is no word at all, are none, and nor is an envelope of another source.
// A run whose payload gives no run number is still one, its alert naming that and keyed by its
// envelope's event.
func TestOnlyAFailedConclusionOfAWatchedRunAlerts(t *testing.T) {
	t.Parallel()
	watched := newWatchedRuns([]config.WatchedWorkflow{
		{Repository: ghrepo.MustParse("acme/gadgets"), File: "nightly.yaml", Events: []string{"schedule"}},
	})
	subject := "notifications.github.acme.gadgets.default_branch.workflow.nightly_yaml.completed.schedule"
	run := map[string]any{"repo": "acme/gadgets", "path": ".github/workflows/nightly.yaml", "event": "schedule", "run_id": "7"}
	for conclusion, fails := range map[string]bool{
		"failure": true, "timed_out": true, "startup_failure": true, "cancelled": true,
		"success": false, "neutral": false, "skipped": false, "action_required": false, "stale": false, "": false,
	} {
		failed, ok := watched.failedRun(subject, watchedRunEnvelope(t, "run-"+conclusion, withRunFields(run, map[string]any{"conclusion": conclusion})))
		if ok != fails {
			t.Errorf("a run that ended %q is a failed run: %t, want %t", conclusion, ok, fails)
			continue
		}
		if !ok {
			continue
		}
		alert := failed.alert("ACME", "")
		if want := "acme/gadgets/nightly.yaml: a schedule run on the repository's default branch ended " + conclusion +
			": https://github.com/acme/gadgets/actions/runs/7"; alert.Text != want || alert.Key != "run/acme/gadgets/7/1" {
			t.Errorf("the alert of a run that ended %q reads %q keyed %q, want %q keyed run/acme/gadgets/7/1", conclusion, alert.Text, alert.Key, want)
		}
	}
	unnumbered := withRunFields(run, map[string]any{"conclusion": "failure", "run_id": nil})
	failed, ok := watched.failedRun(subject, watchedRunEnvelope(t, "run-unnumbered", unnumbered))
	if alert := failed.alert("ACME", ""); !ok ||
		alert.Text != "acme/gadgets/nightly.yaml: a schedule run on the repository's default branch ended failure; the event gives no run number" ||
		alert.Key != "event/run-unnumbered" {
		t.Errorf("a failed run with no run number is %t with %q keyed %q, want the alert naming no run number keyed by its event", ok, alert.Text, alert.Key)
	}
	agent := envelopeJSON(t, "agent-run", "agent", `{"kind":"workflow","action":"completed","repo":"acme/gadgets","path":".github/workflows/nightly.yaml","event":"schedule","conclusion":"failure","run_id":"8"}`)
	if _, ok := watched.failedRun(subject, agent); ok {
		t.Error("an envelope whose source is an agent's is a failed run, want none: only GitHub's own event is a run")
	}
}

// A cancelled run of a watched workflow alerts unless a newer run of the same workflow on the
// default branch, from an event the entry names, started before the cancelled run ended: that
// newer run's own completion then decides, so the cancelled run is quiet.
// The daemon asks WatchedRunReplaced with the run's entry, events, branch, number and end.
// A read that fails, or a daemon with no reader, alerts all the same, naming that the read was not
// made, so no failed run is lost to a read. A run that failed in any other way alerts with no read.
func TestACancelledWatchedRunAlertsUnlessANewerRunReplacedIt(t *testing.T) {
	t.Parallel()
	watched := newWatchedRuns([]config.WatchedWorkflow{
		{Repository: ghrepo.MustParse("acme/gadgets"), File: "nightly.yaml", Events: []string{"schedule", "workflow_dispatch"}},
	})
	subject := "notifications.github.acme.gadgets.default_branch.workflow.nightly_yaml.completed.schedule"
	ended := "2026-11-30T05:00:00Z"
	envelope := func(conclusion string) []byte {
		return watchedRunEnvelope(t, "run-"+conclusion, map[string]any{"repo": "acme/gadgets", "path": ".github/workflows/nightly.yaml",
			"event": "schedule", "conclusion": conclusion, "run_id": "70", "branch": "main", "head_branch": "main", "updated_at": ended})
	}
	cancelled, ok := watched.failedRun(subject, envelope("cancelled"))
	if !ok {
		t.Fatal("the cancelled run is no failed run")
	}
	const base = "acme/gadgets/nightly.yaml: a schedule run on the repository's default branch ended cancelled: https://github.com/acme/gadgets/actions/runs/70"
	for _, tc := range []struct {
		name     string
		replaced bool
		err      error
		alerts   bool
		text     string
	}{
		{"replaced", true, nil, false, ""},
		{"not replaced", false, nil, true, base},
		{"read failed", false, errors.New("GET /actions/workflows/nightly.yaml/runs: 403 Resource not accessible by integration"), true,
			base + "; whether a newer run replaced it was not read: GET /actions/workflows/nightly.yaml/runs: 403 Resource not accessible by integration"},
	} {
		var asked []WatchedRun
		spec := ConsumerSpec{Project: "ACME", Logger: slog.New(slog.NewTextHandler(io.Discard, nil)), WatchedRunReplaced: func(ctx context.Context, run WatchedRun) (bool, error) {
			if deadline, ok := ctx.Deadline(); !ok || time.Until(deadline) > 20*time.Second {
				t.Errorf("%s: the replacement read has deadline %v, present %t; want a bound of at most 20 seconds", tc.name, deadline, ok)
			}
			asked = append(asked, run)
			return tc.replaced, tc.err
		}}
		alert, alerts := watchedRunAlert(context.Background(), spec, cancelled)
		if alerts != tc.alerts || (alerts && alert.Text != tc.text) {
			t.Errorf("%s: the cancelled run alerts %t with %q, want %t with %q", tc.name, alerts, alert.Text, tc.alerts, tc.text)
		}
		wantEnd, _ := time.Parse(time.RFC3339, ended)
		if len(asked) != 1 || asked[0].RunID != 70 || asked[0].Branch != "main" || !asked[0].EndedAt.Equal(wantEnd) ||
			!slices.Equal(asked[0].Workflow.Events, []string{"schedule", "workflow_dispatch"}) || asked[0].Workflow.File != "nightly.yaml" {
			t.Errorf("%s: WatchedRunReplaced was asked %+v, want once for run 70 on main, ended %s, of the entry's two events", tc.name, asked, ended)
		}
	}
	if alert, alerts := watchedRunAlert(context.Background(), ConsumerSpec{Project: "ACME"}, cancelled); !alerts ||
		alert.Text != base+"; whether a newer run replaced it was not read: this daemon reads no newer run" {
		t.Errorf("with no reader the cancelled run alerts %t with %q, want the alert naming the read not made", alerts, alert.Text)
	}
	failure, _ := watched.failedRun(subject, envelope("failure"))
	spec := ConsumerSpec{Project: "ACME", WatchedRunReplaced: func(context.Context, WatchedRun) (bool, error) {
		t.Error("a run that ended failure asked whether a newer run replaced it")
		return true, nil
	}}
	if _, alerts := watchedRunAlert(context.Background(), spec, failure); !alerts {
		t.Error("a run that ended failure does not alert")
	}
}

// A failed watched run's notification names the repository and workflow in its subject and uses
// the run's GitHub URL as its link when the event carries a run number, or the Alerts docs page
// when the event gives no run number.
func TestAWatchedRunsNotificationNamesTheWorkflowAndRunLink(t *testing.T) {
	t.Parallel()
	topic := &alertTopic{}
	server := httptest.NewServer(topic)
	defer server.Close()
	route, err := alertline.NewRoute(context.Background(), slog.New(slog.NewTextHandler(io.Discard, nil)), "INFRA",
		"projects/scratch-project/topics/alerts-to-slack", option.WithEndpoint(server.URL+"/"), option.WithoutAuthentication())
	if err != nil {
		t.Fatalf("NewRoute: %v", err)
	}
	wf := config.WatchedWorkflow{Repository: ghrepo.MustParse("acme/gadgets"), File: "nightly.yaml", Events: []string{"schedule"}}
	withID := WatchedRun{Workflow: wf, Event: "schedule", Conclusion: "failure", RunID: 99, Attempt: 1, EventID: "ev-1"}
	withoutID := WatchedRun{Workflow: wf, Event: "schedule", Conclusion: "failure", EventID: "ev-2"}
	for _, run := range []WatchedRun{withID, withoutID} {
		if err := route.Deliver(context.Background(), run.alert("INFRA", "")); err != nil {
			t.Fatalf("Deliver: %v", err)
		}
	}
	_, taken := topic.state()
	if len(taken) != 2 {
		t.Fatalf("published %d notifications, want 2", len(taken))
	}
	const wantSubject = "Legion daemon of INFRA: " + WorkflowRunFailed + " on INFRA: acme/gadgets/nightly.yaml"
	if taken[0]["subject"] != wantSubject || taken[0]["url"] != "https://github.com/acme/gadgets/actions/runs/99" {
		t.Errorf("with run_id: got subject=%q url=%q, want %q and run URL", taken[0]["subject"], taken[0]["url"], wantSubject)
	}
	if taken[1]["subject"] != wantSubject || taken[1]["url"] != "https://cybermonklabs.github.io/legion/legion/running-legion/#alerts" {
		t.Errorf("without run_id: got subject=%q url=%q, want %q and alerts docs URL", taken[1]["subject"], taken[1]["url"], wantSubject)
	}
}
