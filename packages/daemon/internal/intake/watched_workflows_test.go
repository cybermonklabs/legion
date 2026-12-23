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

	"github.com/jackc/pgx/v5"
	"github.com/nats-io/nats.go/jetstream"
	"google.golang.org/api/option"

	"github.com/sjawhar/legion/daemon/internal/alertline"
	"github.com/sjawhar/legion/daemon/internal/clock/clocktest"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/ghrepo"
	"github.com/sjawhar/legion/daemon/internal/record"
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
	spec.WatchedWorkflows = []config.WatchedWorkflow{
		{Repository: ghrepo.MustParse("acme/gadgets"), File: "nightly.yaml", Events: []string{"schedule"}},
		{Repository: ghrepo.MustParse("sjawhar/legion"), File: "release.yaml", Events: []string{"push"}},
	}
	consumers, err := OpenConsumers(context.Background(), js, countedFixturePool(pool), spec)
	if err != nil {
		t.Fatalf("OpenConsumers: %v", err)
	}
	nightly := "notifications.github.acme.gadgets.default_branch.workflow.nightly_yaml.completed.schedule"
	if got, want := consumerInfo(t, stream, githubConsumerName(spec.Project)).Config.FilterSubjects,
		append(githubFilters([]ghrepo.Repository{ghrepo.MustParse("sjawhar/legion")}), nightly); !slices.Equal(got, want) {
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
		last = publish(t, js, delivery.subject, watchedRunEnvelope(t, fmt.Sprintf("watched-run-%d", i), delivery.fields))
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
	spec.WatchedWorkflows = []config.WatchedWorkflow{
		{Repository: ghrepo.MustParse("acme/gadgets"), File: "nightly.yaml", Events: []string{"schedule"}},
	}
	stop := startConsume(t, js, spec, pool)
	defer stop()
	nightly := "notifications.github.acme.gadgets.default_branch.workflow.nightly_yaml.completed.schedule"
	last := publish(t, js, nightly, watchedRunEnvelope(t, "watched-run-refused", map[string]any{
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

func TestAWatchedRunAlertKeepsItsGiveUpBoundWithoutAnIssueReceipt(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	logs := &lockedBuffer{}
	now := time.Now().UTC().Truncate(time.Microsecond)
	run := productionRun(t, pool, logs, clocktest.New(now))
	run.spec.GiveUpDeliveries, run.spec.GiveUpAfter = 2, 0
	run.spec.watched = newWatchedRuns([]config.WatchedWorkflow{{
		Repository: ghrepo.MustParse("acme/gadgets"), File: "nightly.yaml", Events: []string{"schedule"},
	}})
	topic := &alertTopic{refuse: 3}
	run.spec.Alerts = alertRoute(t, run.spec.Logger, topic)
	consumer := githubConsumerName(run.spec.Project)
	const subject = "notifications.github.acme.gadgets.default_branch.workflow.nightly_yaml.completed.schedule"
	data := watchedRunEnvelope(t, "watched-run-bound", map[string]any{
		"repo": "acme/gadgets", "path": ".github/workflows/nightly.yaml", "event": "schedule",
		"conclusion": "timed_out", "run_id": "51",
	})
	apply := handlerFunc(func(context.Context, pgx.Tx, Fact) (Result, error) {
		t.Error("a watched-run alert reached an issue fact handler")
		return Result{}, errAlwaysFails
	})
	first := newDelivery(t, consumer, subject, data, 50, now)
	consumeDelivery(t.Context(), first, run, apply)
	if acks, terms, naks := first.asked(); acks != 0 || terms != 0 || len(naks) != 1 {
		t.Fatalf("first alert attempt = %d ACKs, %d TERMs, NAKs %v; want retry", acks, terms, naks)
	}
	last := first.deliveredAgain(2)
	consumeDelivery(t.Context(), last, run, apply)
	attempts, taken := topic.state()
	if acks, terms, naks := last.asked(); attempts != 2 || len(taken) != 0 || acks != 0 || terms != 1 || len(naks) != 0 {
		t.Fatalf("alert at bound = %d attempts, %d accepted, %d ACKs, %d TERMs, NAKs %v; want exact-bound termination", attempts, len(taken), acks, terms, naks)
	}
	given, found := intakeRecordOf(t, pool, consumer, 50)
	if !found || given.GiveUpReason != record.GiveUpBound || given.FailureClass != "" ||
		len(readFailureRecipientNotices(t, pool)) != 0 {
		t.Fatalf("alert failure = %+v (found %t); want bounded failure with no ownership class or notice", given, found)
	}
}

// A failed watched run with no alert topic is acknowledged on its first delivery. The daemon
// logs the undelivered alert without recording an intake failure or queuing a notice.
// TestAWatchedRunsAlertTheTopicRefusesIsDeliveredAgain controls for a publish failure.
func TestAWatchedRunsAlertWithNoTopicIsAcknowledgedAndGivesNothingUp(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	registerCaptureController(t, pool)
	js, stream := testJetStream(t)
	var logs lockedBuffer
	spec := consumerSpec(&logs)
	spec.Logger = slog.New(slog.NewJSONHandler(&logs, nil))
	spec.GiveUpDeliveries, spec.GiveUpAfter = 1, time.Nanosecond
	spec.WatchedWorkflows = []config.WatchedWorkflow{
		{Repository: ghrepo.MustParse("acme/gadgets"), File: "nightly.yaml", Events: []string{"schedule"}},
	}
	stop := startConsume(t, js, spec, pool)
	defer stop()
	nightly := "notifications.github.acme.gadgets.default_branch.workflow.nightly_yaml.completed.schedule"
	last := publish(t, js, nightly, watchedRunEnvelope(t, "watched-run-no-topic", map[string]any{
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
	if notices := readFailureRecipientNotices(t, pool); len(notices) != 0 {
		t.Fatalf("the run queued notices %+v, want none", notices)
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
	consumers, err := OpenConsumers(context.Background(), js, countedFixturePool(migratedPool(t)), spec)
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
		{"the boot's repository", nil, append(githubFilters([]ghrepo.Repository{ghrepo.MustParse("sjawhar/legion")}), schedule, dispatched, dotted)},
		{"no repository", []ghrepo.Repository{}, []string{schedule, dispatched, dotted}},
		{"the watched workflow's repository", []ghrepo.Repository{ghrepo.MustParse("acme/gadgets")},
			append(githubFilters([]ghrepo.Repository{ghrepo.MustParse("acme/gadgets")}), dotted)},
		{"the dotted repository", []ghrepo.Repository{ghrepo.MustParse("acme/x.y")},
			append(githubFilters([]ghrepo.Repository{ghrepo.MustParse("acme/x.y")}), schedule, dispatched)},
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
// payload whose conclusion is no word at all, are completed runs that did not fail, and an
// envelope of another source is no run at all. A run whose payload gives no run number is still
// one, its alert naming that and keyed by its envelope's event.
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
		completed, ok := watched.completedRun(subject, watchedRunEnvelope(t, "run-"+conclusion, withRunFields(run, map[string]any{"conclusion": conclusion})))
		if !ok || completed.Conclusion != conclusion {
			t.Errorf("a run that ended %q is a completed run %t ending %q, want one ending %q", conclusion, ok, completed.Conclusion, conclusion)
			continue
		}
		if completed.failed() != fails {
			t.Errorf("a run that ended %q is a failed run: %t, want %t", conclusion, completed.failed(), fails)
			continue
		}
		if !fails {
			continue
		}
		alert := completed.alert("ACME", "")
		if want := "acme/gadgets/nightly.yaml: a schedule run on the repository's default branch ended " + conclusion +
			": https://github.com/acme/gadgets/actions/runs/7"; alert.Text != want || alert.Key != "run/acme/gadgets/7/1" {
			t.Errorf("the alert of a run that ended %q reads %q keyed %q, want %q keyed run/acme/gadgets/7/1", conclusion, alert.Text, alert.Key, want)
		}
	}
	unnumbered := withRunFields(run, map[string]any{"conclusion": "failure", "run_id": nil})
	failed, ok := watched.completedRun(subject, watchedRunEnvelope(t, "run-unnumbered", unnumbered))
	if alert := failed.alert("ACME", ""); !ok || !failed.failed() ||
		alert.Text != "acme/gadgets/nightly.yaml: a schedule run on the repository's default branch ended failure; the event gives no run number" ||
		alert.Key != "event/run-unnumbered" {
		t.Errorf("a failed run with no run number is %t with %q keyed %q, want the alert naming no run number keyed by its event", ok, alert.Text, alert.Key)
	}
	agent := envelopeJSON(t, "agent-run", "agent", `{"kind":"workflow","action":"completed","repo":"acme/gadgets","path":".github/workflows/nightly.yaml","event":"schedule","conclusion":"failure","run_id":"8"}`)
	if _, ok := watched.completedRun(subject, agent); ok {
		t.Error("an envelope whose source is an agent's is a completed run, want none: only GitHub's own event is a run")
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
	cancelled, ok := watched.completedRun(subject, envelope("cancelled"))
	if !ok {
		t.Fatal("the cancelled run is no completed run")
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
		spec := ConsumerSpec{Project: "ACME", Logger: slog.New(slog.NewTextHandler(io.Discard, nil)), Clock: newUnreadClock(t), WatchedRunReplaced: func(ctx context.Context, run WatchedRun) (bool, error) {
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
	if alert, alerts := watchedRunAlert(context.Background(), ConsumerSpec{Project: "ACME", Clock: newUnreadClock(t)}, cancelled); !alerts ||
		alert.Text != base+"; whether a newer run replaced it was not read: this daemon reads no newer run" {
		t.Errorf("with no reader the cancelled run alerts %t with %q, want the alert naming the read not made", alerts, alert.Text)
	}
	failure, _ := watched.completedRun(subject, envelope("failure"))
	spec := ConsumerSpec{Project: "ACME", Clock: newUnreadClock(t), WatchedRunReplaced: func(context.Context, WatchedRun) (bool, error) {
		t.Error("a run that ended failure asked whether a newer run replaced it")
		return true, nil
	}}
	if _, alerts := watchedRunAlert(context.Background(), spec, failure); !alerts {
		t.Error("a run that ended failure does not alert")
	}
}

// foldedRun is the run of workflow numbered id, on main, that ended with conclusion at 05:00 UTC on
// 2026-11-30 plus after.
func foldedRun(workflow config.WatchedWorkflow, id int, conclusion string, after time.Duration) WatchedRun {
	return WatchedRun{Workflow: workflow, Event: "schedule", Conclusion: conclusion, RunID: id, Attempt: 1, Branch: "main",
		EndedAt: time.Date(2026, 11, 30, 5, 0, 0, 0, time.UTC).Add(after), EventID: fmt.Sprintf("run-%d", id)}
}

// foldSpec is ACME's consumer spec watching workflows, indexed as normalizedSpec indexes them,
// with replaced as its WatchedRunReplaced. Each run these tests give names its end, so a read of
// the spec's clock fails the test (unreadClock).
func foldSpec(t *testing.T, replaced func(context.Context, WatchedRun) (bool, error), workflows ...config.WatchedWorkflow) ConsumerSpec {
	t.Helper()
	return ConsumerSpec{Project: "ACME", Logger: slog.New(slog.NewTextHandler(io.Discard, nil)), watched: newWatchedRuns(workflows),
		WatchedRunReplaced: replaced, Clock: newUnreadClock(t)}
}

// unreadClock is the clock of a spec each of whose runs names its end: a fake that never moves
// (clocktest.Fake), a read of whose time fails t. watchedRunAlert hands the fold its spec's
// clock whether or not the spec has a fold, so a spec normalizedSpec did not make needs one too.
type unreadClock struct {
	*clocktest.Fake
	t *testing.T
}

func newUnreadClock(t *testing.T) unreadClock {
	return unreadClock{Fake: clocktest.New(time.Time{}), t: t}
}

func (c unreadClock) Now() time.Time {
	c.t.Error("the fold read the clock for a run that names its end")
	return c.Fake.Now()
}

// foldedText is run's own alert text followed by what an alert that count failed runs share adds:
// since, when the first of them ended, and newest, which names the newest of them (thisNewest, or
// "the newest " and that run's link).
func foldedText(run WatchedRun, count int, since, newest string) string {
	return run.alert("ACME", "").Text + fmt.Sprintf("; %d failed runs of the workflow since %s share this alert, %s", count, since, newest)
}

// thisNewest is how a shared alert's text names its newest run where that is the run it is of.
const thisNewest = "this run the newest"

// runLink is run's GitHub link.
func runLink(run WatchedRun) string {
	return fmt.Sprintf("https://github.com/%s/actions/runs/%d", run.Workflow.Repository.String(), run.RunID)
}

// foldStep is a failed run given to watchedRunAlert, and the key, the text and the link its alert
// is to have, an empty link standing for the run's own (runLink).
type foldStep struct {
	run  WatchedRun
	key  string
	text string
	link string
}

// assertFolds gives each step's run to watchedRunAlert in turn and checks that it alerts with the
// step's key, text and link.
func assertFolds(t *testing.T, spec ConsumerSpec, steps []foldStep) {
	t.Helper()
	for _, step := range steps {
		alert, alerts := watchedRunAlert(context.Background(), spec, step.run)
		link := step.link
		if link == "" {
			link = runLink(step.run)
		}
		if !alerts || alert.Key != step.key || alert.Text != step.text || alert.URL != link {
			t.Errorf("run %d alerts %t keyed %q linking %q with %q; want keyed %q linking %q with %q",
				step.run.RunID, alerts, alert.Key, alert.URL, alert.Text, step.key, link, step.text)
		}
	}
}

// Failed runs of one watched workflow that end within 15 minutes of the first are one alert: each
// is keyed as the first run's alert is, so the alert sink, which posts one line for each key and
// UTC day, posts one line for them all. From the second run on, the text is the run's own, naming
// and linking it, followed by how many failed runs share the alert, when the first ended and which
// is the newest by end, whose link the alert carries. A run delivered again counts once and leaves
// the newer run that link. A run that ends 15 minutes or more after the first opens a new alert,
// keyed by its own run, which the runs after it then share.
func TestFailedRunsOfAWatchedWorkflowWithinFifteenMinutesAreOneAlert(t *testing.T) {
	t.Parallel()
	nightly := config.WatchedWorkflow{Repository: ghrepo.MustParse("acme/gadgets"), File: "nightly.yaml", Events: []string{"schedule"}}
	first := foldedRun(nightly, 71, "failure", 0)
	second := foldedRun(nightly, 72, "timed_out", 7*time.Minute)
	third := foldedRun(nightly, 73, "startup_failure", 15*time.Minute-time.Second)
	late := foldedRun(nightly, 74, "failure", 15*time.Minute)
	after := foldedRun(nightly, 75, "failure", 16*time.Minute)
	assertFolds(t, foldSpec(t, nil, nightly), []foldStep{
		{first, "run/acme/gadgets/71/1",
			"acme/gadgets/nightly.yaml: a schedule run on the repository's default branch ended failure: https://github.com/acme/gadgets/actions/runs/71", ""},
		{second, "run/acme/gadgets/71/1",
			"acme/gadgets/nightly.yaml: a schedule run on the repository's default branch ended timed_out: https://github.com/acme/gadgets/actions/runs/72; " +
				"2 failed runs of the workflow since 2026-11-30T05:00:00Z share this alert, this run the newest", ""},
		{third, "run/acme/gadgets/71/1", foldedText(third, 3, "2026-11-30T05:00:00Z", thisNewest), ""},
		{second, "run/acme/gadgets/71/1",
			foldedText(second, 3, "2026-11-30T05:00:00Z", "the newest https://github.com/acme/gadgets/actions/runs/73"), runLink(third)},
		{late, "run/acme/gadgets/74/1", late.alert("ACME", "").Text, ""},
		{after, "run/acme/gadgets/74/1", foldedText(after, 2, "2026-11-30T05:15:00Z", thisNewest), ""},
	})
}

// A run delivered again keeps the alert it first shared, even after a later window opened a new
// alert, so a run whose publish failed is posted again under its own window's key. A failed run
// that ended before every alert of its workflow opens an alert of its own. A run whose event gives
// no end is placed at the time it is first heard, and a delivery of it again later moves neither
// the run nor the alert it opened: the next run past that alert's window opens a new one.
func TestAWatchedRunDeliveredAgainKeepsTheAlertItShared(t *testing.T) {
	t.Parallel()
	nightly := config.WatchedWorkflow{Repository: ghrepo.MustParse("acme/gadgets"), File: "nightly.yaml", Events: []string{"schedule"}}
	first := foldedRun(nightly, 71, "failure", 0)
	next := foldedRun(nightly, 72, "failure", 16*time.Minute)
	following := foldedRun(nightly, 73, "failure", 17*time.Minute)
	earlier := foldedRun(nightly, 70, "failure", -time.Minute)
	assertFolds(t, foldSpec(t, nil, nightly), []foldStep{
		{first, "run/acme/gadgets/71/1", first.alert("ACME", "").Text, ""},
		{next, "run/acme/gadgets/72/1", next.alert("ACME", "").Text, ""},
		{first, "run/acme/gadgets/71/1", first.alert("ACME", "").Text, ""},
		{following, "run/acme/gadgets/72/1", foldedText(following, 2, "2026-11-30T05:16:00Z", thisNewest), ""},
		{earlier, "run/acme/gadgets/70/1", earlier.alert("ACME", "").Text, ""},
	})

	unended := func(id int) WatchedRun {
		run := foldedRun(nightly, id, "failure", 0)
		run.EndedAt = time.Time{}
		return run
	}
	clock := clocktest.New(time.Date(2026, 11, 30, 6, 0, 0, 0, time.UTC))
	spec := foldSpec(t, nil, nightly)
	spec.Clock = clock
	assertFolds(t, spec, []foldStep{{unended(81), "run/acme/gadgets/81/1", unended(81).alert("ACME", "").Text, ""}})
	clock.Advance(20 * time.Minute)
	assertFolds(t, spec, []foldStep{{unended(81), "run/acme/gadgets/81/1", unended(81).alert("ACME", "").Text, ""}})
	clock.Advance(time.Minute)
	assertFolds(t, spec, []foldStep{{unended(82), "run/acme/gadgets/82/1", unended(82).alert("ACME", "").Text, ""}})
}

// Failed runs of two watched workflows are two alerts, even of one repository and within one
// window, and so are those of one file in two repositories: each workflow's runs share that
// workflow's alert alone.
func TestFailedRunsOfTwoWatchedWorkflowsAreTwoAlerts(t *testing.T) {
	t.Parallel()
	nightly := config.WatchedWorkflow{Repository: ghrepo.MustParse("acme/gadgets"), File: "nightly.yaml", Events: []string{"schedule"}}
	deploy := config.WatchedWorkflow{Repository: ghrepo.MustParse("acme/gadgets"), File: "deploy.yaml", Events: []string{"schedule"}}
	widgets := config.WatchedWorkflow{Repository: ghrepo.MustParse("acme/widgets"), File: "nightly.yaml", Events: []string{"schedule"}}
	nightlyRun := foldedRun(nightly, 71, "failure", 0)
	deployRun := foldedRun(deploy, 81, "failure", time.Minute)
	widgetsRun := foldedRun(widgets, 91, "failure", 2*time.Minute)
	again := foldedRun(nightly, 72, "failure", 3*time.Minute)
	assertFolds(t, foldSpec(t, nil, nightly, deploy, widgets), []foldStep{
		{nightlyRun, "run/acme/gadgets/71/1", nightlyRun.alert("ACME", "").Text, ""},
		{deployRun, "run/acme/gadgets/81/1", deployRun.alert("ACME", "").Text, ""},
		{widgetsRun, "run/acme/widgets/91/1", widgetsRun.alert("ACME", "").Text, ""},
		{again, "run/acme/gadgets/71/1", foldedText(again, 2, "2026-11-30T05:00:00Z", thisNewest), ""},
	})
}

// A successful run of a watched workflow ends the sharing of its alert: a failed run that ends
// after the success opens a new alert, though within 15 minutes of the first, while a failed run
// that ended before the success, delivered after it, still shares the alert it belongs to. A
// success in the same second as an alert's first run, whose order whole-second ends cannot tell,
// ends that alert's sharing too. A success of another workflow, and one that ended before an
// alert's first run, delivered late, end nothing.
func TestASuccessfulRunEndsItsWatchedWorkflowsAlert(t *testing.T) {
	t.Parallel()
	nightly := config.WatchedWorkflow{Repository: ghrepo.MustParse("acme/gadgets"), File: "nightly.yaml", Events: []string{"schedule"}}
	deploy := config.WatchedWorkflow{Repository: ghrepo.MustParse("acme/gadgets"), File: "deploy.yaml", Events: []string{"schedule"}}
	spec := foldSpec(t, nil, nightly, deploy)
	first := foldedRun(nightly, 71, "failure", 0)
	delayed := foldedRun(nightly, 73, "failure", 2*time.Minute)
	reopened := foldedRun(nightly, 74, "failure", 5*time.Minute)
	shared := foldedRun(nightly, 75, "failure", 7*time.Minute)
	stillShared := foldedRun(nightly, 76, "failure", 8*time.Minute)
	assertFolds(t, spec, []foldStep{{first, "run/acme/gadgets/71/1", first.alert("ACME", "").Text, ""}})
	spec.watched.folds.end(foldedRun(nightly, 72, "success", 4*time.Minute), spec.Clock.Now)
	assertFolds(t, spec, []foldStep{
		{delayed, "run/acme/gadgets/71/1", foldedText(delayed, 2, "2026-11-30T05:00:00Z", thisNewest), ""},
		{reopened, "run/acme/gadgets/74/1", reopened.alert("ACME", "").Text, ""},
	})
	spec.watched.folds.end(foldedRun(deploy, 82, "success", 6*time.Minute), spec.Clock.Now)
	assertFolds(t, spec, []foldStep{{shared, "run/acme/gadgets/74/1", foldedText(shared, 2, "2026-11-30T05:05:00Z", thisNewest), ""}})
	spec.watched.folds.end(foldedRun(nightly, 70, "success", -time.Minute), spec.Clock.Now)
	assertFolds(t, spec, []foldStep{{stillShared, "run/acme/gadgets/74/1", foldedText(stillShared, 3, "2026-11-30T05:05:00Z", thisNewest), ""}})

	deployFirst := foldedRun(deploy, 83, "failure", 10*time.Minute)
	deployNext := foldedRun(deploy, 85, "failure", 11*time.Minute)
	assertFolds(t, spec, []foldStep{{deployFirst, "run/acme/gadgets/83/1", deployFirst.alert("ACME", "").Text, ""}})
	spec.watched.folds.end(foldedRun(deploy, 84, "success", 10*time.Minute), spec.Clock.Now)
	assertFolds(t, spec, []foldStep{{deployNext, "run/acme/gadgets/85/1", deployNext.alert("ACME", "").Text, ""}})
}

// The fold keeps the cancelled run's own rule: a cancelled run a newer run replaced is quiet and
// counts in no alert, and one no newer run replaced shares its workflow's alert as any other
// failed run does.
func TestACancelledRunANewerRunReplacedCountsInNoSharedAlert(t *testing.T) {
	t.Parallel()
	nightly := config.WatchedWorkflow{Repository: ghrepo.MustParse("acme/gadgets"), File: "nightly.yaml", Events: []string{"schedule"}}
	spec := foldSpec(t, func(_ context.Context, run WatchedRun) (bool, error) {
		return run.RunID == 72, nil
	}, nightly)
	first := foldedRun(nightly, 71, "failure", 0)
	assertFolds(t, spec, []foldStep{{first, "run/acme/gadgets/71/1", first.alert("ACME", "").Text, ""}})
	if alert, alerts := watchedRunAlert(context.Background(), spec, foldedRun(nightly, 72, "cancelled", time.Minute)); alerts {
		t.Errorf("the cancelled run a newer run replaced alerts keyed %q with %q, want it quiet", alert.Key, alert.Text)
	}
	second := foldedRun(nightly, 73, "failure", 2*time.Minute)
	kept := foldedRun(nightly, 74, "cancelled", 3*time.Minute)
	assertFolds(t, spec, []foldStep{
		{second, "run/acme/gadgets/71/1", foldedText(second, 2, "2026-11-30T05:00:00Z", thisNewest), ""},
		{kept, "run/acme/gadgets/71/1", foldedText(kept, 3, "2026-11-30T05:00:00Z", thisNewest), ""},
	})
}

// Through the GitHub consumer, failed runs of a watched workflow within 15 minutes of the first
// are one alert until the workflow succeeds: each failed run is its own alert line and its own
// publish, all keyed by the first run, so the alert sink posts one line for them, and the second's
// text counts two runs and names and links the second. The successful run after them ends that
// alert's sharing, so the failed run after it is a new alert keyed by its own run. The control is
// an alert line and a publish for each failed run: a fold that dropped a run would show fewer.
func TestAWatchedWorkflowsFailedRunsAreOneAlertUntilItSucceeds(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	js, stream := testJetStream(t)
	var logs lockedBuffer
	spec := consumerSpec(&logs)
	spec.Logger = slog.New(slog.NewJSONHandler(&logs, nil))
	topic := &alertTopic{}
	spec.Alerts = alertRoute(t, spec.Logger, topic)
	spec.WatchedWorkflows = []config.WatchedWorkflow{
		{Repository: ghrepo.MustParse("acme/gadgets"), File: "nightly.yaml", Events: []string{"schedule"}},
	}
	stop := startConsume(t, js, spec, pool)
	defer stop()
	nightly := "notifications.github.acme.gadgets.default_branch.workflow.nightly_yaml.completed.schedule"
	gadgets := map[string]any{"repo": "acme/gadgets", "path": ".github/workflows/nightly.yaml", "event": "schedule"}
	var last *jetstream.PubAck
	for i, run := range []map[string]any{
		{"run_id": "91", "conclusion": "failure", "updated_at": "2026-11-30T05:00:00Z"},
		{"run_id": "92", "conclusion": "failure", "updated_at": "2026-11-30T05:05:00Z"},
		{"run_id": "93", "conclusion": "success", "updated_at": "2026-11-30T05:06:00Z"},
		{"run_id": "94", "conclusion": "failure", "updated_at": "2026-11-30T05:07:00Z"},
	} {
		last = publish(t, js, nightly, watchedRunEnvelope(t, fmt.Sprintf("watched-fold-%d", i), withRunFields(gadgets, run)))
	}
	assertAcknowledgedThrough(t, stream, githubConsumerName(spec.Project), last)

	const runs = "https://github.com/acme/gadgets/actions/runs/"
	const ended = "acme/gadgets/nightly.yaml: a schedule run on the repository's default branch ended failure: " + runs
	want := []struct{ key, url, text string }{
		{"run/acme/gadgets/91/1", runs + "91", ended + "91"},
		{"run/acme/gadgets/91/1", runs + "92", ended + "92; 2 failed runs of the workflow since 2026-11-30T05:00:00Z share this alert, this run the newest"},
		{"run/acme/gadgets/94/1", runs + "94", ended + "94"},
	}
	alerts := alertLines(t, logs.String())
	_, taken := topic.state()
	if len(alerts) != len(want) || len(taken) != len(want) {
		t.Fatalf("the runs wrote the alert lines %v and published %v, want one of each for each failed run", alerts, taken)
	}
	for i, w := range want {
		if alerts[i]["key"] != w.key || alerts[i]["text"] != w.text {
			t.Errorf("alert line %d is keyed %v with %v, want keyed %q with %q", i, alerts[i]["key"], alerts[i]["text"], w.key, w.text)
		}
		if taken[i]["key"] != "legion/CAPTURE/"+w.key || taken[i]["url"] != w.url || taken[i]["instructions"] != w.text {
			t.Errorf("publish %d is keyed %q linking %q with %q, want keyed %q linking %q with %q",
				i, taken[i]["key"], taken[i]["url"], taken[i]["instructions"], "legion/CAPTURE/"+w.key, w.url, w.text)
		}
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
