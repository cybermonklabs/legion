package daemon

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/nats-io/nats.go/jetstream"
	"google.golang.org/api/option"

	"github.com/sjawhar/legion/daemon/internal/alertline"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/record/recordtest"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/testwait"
	"github.com/sjawhar/legion/daemon/internal/workflow"
)

func TestAConfiguredCancelledRunMakesNoActionsReadOrAlert(t *testing.T) {
	t.Parallel()
	const subject = "notifications.github.sjawhar.legion.default_branch.workflow.release_yaml.completed.push"
	ctx := t.Context()
	uri := workflowNATS(t)
	js := workflowJetStream(t, uri)
	stream, err := js.Stream(ctx, "ENVOY_NOTIFICATIONS")
	if err != nil {
		t.Fatal(err)
	}
	oldSubscriber, err := stream.CreateConsumer(ctx, jetstream.ConsumerConfig{
		Durable: "old-watched-run-probe", FilterSubject: subject, AckPolicy: jetstream.AckExplicitPolicy,
	})
	if err != nil {
		t.Fatal(err)
	}

	path := filepath.Join(t.TempDir(), "legion.yaml")
	if err := os.WriteFile(path, []byte(`project: CAPTURE
state_dir: /var/lib/legion
postgres_dsn: postgres://legion@127.0.0.1:5432/legion
dispatch_url: http://127.0.0.1:8080
dispatch_token_file: /var/run/legion/DISPATCH_TOKEN
github_apps:
  implement: {app_id: "1", private_key_command: "exit 1"}
  review: {app_id: "2", private_key_command: "exit 1"}
nats_urls: [nats://127.0.0.1:4222]
projects:
  CAPTURE:
    watched_workflows:
      - sjawhar/legion/release.yaml@push
      - acme/gadgets/nightly.yaml
`), 0o600); err != nil {
		t.Fatal(err)
	}
	cfg, err := config.LoadForValidation(path, func(string) string { return "" })
	if err != nil {
		t.Fatalf("parse the deployed watched_workflows shape: %v", err)
	}
	watched := cfg.Projects["CAPTURE"].WatchedWorkflows
	if len(watched) != 2 || watched[0].String() != "sjawhar/legion/release.yaml@push" || watched[1].String() != "acme/gadgets/nightly.yaml@schedule" {
		t.Fatalf("the deployment config parsed %v; want the explicit push trigger and the default schedule trigger", watched)
	}
	cfg.NatsURLs = []string{uri}
	var logs syncBuffer
	w := grantWorkflow(t, &logs)
	if err := store.Transact(ctx, w.pool, func(ctx context.Context, tx pgx.Tx) error {
		if err := recordtest.WriteIssue(ctx, tx, w.records, record.Issue{
			Key: "CAPTURE-3", Tree: "CAPTURE-3", Project: "CAPTURE", Title: "The issue that owns pull request 42",
			Generation: 1, Status: "todo", DispatchStatus: "todo", Rank: "UUU", LastDispatchSeq: 1,
			Repo: "sjawhar/legion", DefaultBranch: "main", GitHubRepo: "sjawhar/legion",
		}); err != nil {
			return err
		}
		return w.records.PutPullRequest(ctx, tx, record.PullRequest{
			Issue: "CAPTURE-3", Repo: "sjawhar/legion", Number: 42, Branch: "legion/CAPTURE-3",
			HeadSHA: "abcdef1234567890abcdef1234567890abcdef12", State: record.PullRequestOpen, Generation: 1,
		})
	}); err != nil {
		t.Fatalf("record PR 42 so intake applies the checks settlement: %v", err)
	}
	w.dispatchProject = cfg.Project
	w.log = slog.New(slog.NewJSONHandler(&logs, nil))
	topic := &pubsubStandin{}
	pubsub := httptest.NewServer(topic)
	t.Cleanup(pubsub.Close)
	w.alerts, err = alertline.NewRoute(ctx, w.log, cfg.Project, "projects/scratch-project/topics/alerts-to-slack",
		option.WithEndpoint(pubsub.URL+"/"), option.WithoutAuthentication())
	if err != nil {
		t.Fatal(err)
	}
	var actionsReads atomic.Int32
	github := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.Contains(r.URL.Path, "/actions/") {
			actionsReads.Add(1)
			t.Logf("GitHub received %s %s", r.Method, r.URL.RequestURI())
		}
		switch r.URL.Path {
		case "/repos/sjawhar/legion/actions/workflows/release.yaml/runs":
			_, _ = io.WriteString(w, `{"total_count":0,"workflow_runs":[]}`)
		case "/repos/sjawhar/legion/actions/runs/40203304600":
			_, _ = io.WriteString(w, `{"id":40203304600,"run_attempt":1,"status":"completed","conclusion":"cancelled"}`)
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(github.Close)
	w.githubAPI, w.tokens = github.URL, roleTokens{}
	if err := w.connect(ctx, cfg, natsConnection{}); err != nil {
		t.Fatalf("open the daemon's intake: %v", err)
	}
	defer w.closeNATS()

	// The control the later zero is read against: the alert route the daemon still keeps for the
	// facts it leaves unapplied reaches this topic. The sender's own alert branch is gone with the
	// retired controller-notice kinds, so no outbox row raises an alert here.
	control := alertline.Alert{Project: cfg.Project, Kind: terminalFactFailedAlert, Issue: "CAPTURE-3",
		Role: string(claim.RoleImplementer), Key: "terminal/CAPTURE-3/1",
		Text: "The daemon could not apply the implementer's terminal fact."}
	if err := w.alerts.Deliver(ctx, control); err != nil {
		t.Fatalf("deliver the control alert on the daemon's own alert route: %v", err)
	}
	if attempts, got := topic.state(); attempts != 1 || len(got) != 1 ||
		got[0]["summary"] != "terminal-fact-failed on CAPTURE-3, role implementer" {
		t.Fatalf("control alert: %d publish attempts, messages %v; want the unapplied-fact report once", attempts, got)
	}

	facts := make(watchedCutoverFacts, 3)
	stop := runDaemonGrantConsumers(t, w, facts)
	defer stop()
	data, err := os.ReadFile(filepath.Join("..", "..", "..", "contracts", "fixtures", "github-envelopes", "workflow-run-completed.json"))
	if err != nil {
		t.Fatal(err)
	}
	var golden struct {
		Payload map[string]any `json:"payload"`
	}
	if err := json.Unmarshal(data, &golden); err != nil || golden.Payload["conclusion"] != "success" {
		t.Fatalf("read the captured release run: %v, payload %v", err, golden.Payload)
	}
	golden.Payload["conclusion"] = "cancelled"
	payload, err := json.Marshal(golden.Payload)
	if err != nil {
		t.Fatal(err)
	}
	publishDaemonGrantEnvelope(t, js, subject, "github", "watched-cutover-cancelled", string(payload))
	wire, err := oldSubscriber.Next(jetstream.FetchMaxWait(testwait.Remaining(t)))
	if err != nil {
		t.Fatalf("old watched-run subscriber did not receive the cancellation: %v", err)
	}
	var envelope struct {
		EventID string `json:"event_id"`
		Payload string `json:"payload"`
	}
	if err := json.Unmarshal(wire.Data(), &envelope); err != nil || wire.Subject() != subject ||
		envelope.EventID != "watched-cutover-cancelled" || envelope.Payload != string(payload) {
		t.Fatalf("old subscriber received subject %s and envelope %+v, error %v; want the captured cancellation", wire.Subject(), envelope, err)
	}
	if err := wire.Ack(); err != nil {
		t.Fatal(err)
	}

	pr, err := os.ReadFile("../intake/testdata/github/pr-opened.json")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := js.Publish(ctx, "notifications.github.sjawhar.legion.pr.42", bytes.ReplaceAll(pr, []byte("LEGION-208"), []byte("CAPTURE-3"))); err != nil {
		t.Fatal(err)
	}
	checks, err := os.ReadFile("../intake/testdata/github/checks.json")
	if err != nil {
		t.Fatal(err)
	}
	last, err := js.Publish(ctx, "notifications.github.sjawhar.legion.pr.42.checks", checks)
	if err != nil {
		t.Fatal(err)
	}
	consumer, err := stream.Consumer(ctx, githubGrantConsumer)
	if err != nil {
		t.Fatal(err)
	}
	testwait.Eventually(t, "the GitHub intake to acknowledge the issue's pull request and checks after the cancellation", func() bool {
		info, err := consumer.Info(ctx)
		return err == nil && info.AckFloor.Stream >= last.Sequence
	})
	select {
	case fact := <-facts:
		if opened, ok := fact.(intake.PullRequestOpened); !ok || opened.Branch != "legion/CAPTURE-3" || opened.Number != 42 {
			t.Fatalf("GitHub intake applied %+v; want PR 42 for CAPTURE-3", fact)
		}
	default:
		t.Fatal("GitHub intake acknowledged the control PR without applying it")
	}
	select {
	case fact := <-facts:
		if checked, ok := fact.(intake.PullRequestChecks); !ok || checked.Number != 42 || len(checked.Failing) != 1 || checked.Failing[0] != "unit" {
			t.Fatalf("GitHub intake applied %+v; want PR 42's failed unit check", fact)
		}
	default:
		t.Fatal("GitHub intake acknowledged the checks without applying them")
	}
	t.Log("the old subject delivered the cancellation, the control alert published, and PR 42 and its failed unit check applied")
	info, err := consumer.Info(ctx)
	if err != nil || len(info.Config.FilterSubjects) == 0 {
		t.Fatalf("could not read the GitHub consumer's nonempty filter list: info %v, error %v", info, err)
	}
	for _, filter := range info.Config.FilterSubjects {
		if strings.HasPrefix(filter, "notifications.github.acme.gadgets.") {
			t.Errorf("GitHub intake still subscribes to %s for a repository with only the obsolete watch", filter)
		}
	}
	if len(facts) != 0 {
		t.Errorf("GitHub intake applied %d additional facts; the standalone run is not an issue fact", len(facts))
	}
	if got := actionsReads.Load(); got != 0 {
		t.Errorf("configured cancellation made %d GitHub Actions reads; want none", got)
	}
	if attempts, got := topic.state(); attempts != 1 || len(got) != 1 {
		t.Errorf("alert topic saw %d publishes, messages %v; want only the control report, no watched-run alert", attempts, got)
	}
	if lines := loggedMessages(t, logs.String(), alertline.Message); len(lines) != 1 || lines[0]["kind"] != terminalFactFailedAlert {
		t.Errorf("alert log lines = %v; want the control report only", lines)
	}
}

type watchedCutoverFacts chan intake.Fact

func (facts watchedCutoverFacts) Apply(_ context.Context, _ pgx.Tx, fact intake.Fact) (intake.Result, error) {
	facts <- fact
	return intake.Result{}, nil
}

func TestAPodHoldQueuesNoNewControllerCopy(t *testing.T) {
	t.Parallel()
	t.Run("idle suspension", func(t *testing.T) {
		rig := newIdleRig(t)
		rig.w.records = rig.issues
		rig.suspendedByOperator(t)
		rig.startWaitsForPod(t, "checker")
		noFreshPodWaitCopy(t, rig.pool, rig.issue.Key)

		rig.w.releaseUnownedPods(t.Context())
		records := rig.records(t)
		if len(records.Holds) != 1 || records.Holds[0].Reason != workflow.IdleHoldUnownedSuspensionHolds.String() || len(records.Releases) != 0 {
			t.Fatalf("idle release records %+v; want a suspension hold and no release", records)
		}
		noFreshPodWaitCopy(t, rig.pool, rig.issue.Key)
	})
	for _, declined := range []bool{false, true} {
		name := "start fence without a decline"
		if declined {
			name = "start fence with a standing decline"
		}
		t.Run(name, func(t *testing.T) {
			ctx := t.Context()
			runner, sup, _, issue := podWaitRunner(t, map[claim.Role]string{"checker": "pod-1"})
			at := time.Now().UTC().Truncate(time.Microsecond)
			if declined {
				if err := sup.store.PutClaim(ctx, supervise.Claim{
					Token: mustClaimToken(t, issue.Key, claim.RoleImplementer), Project: "legion",
					Tree: issue.Tree, Issue: issue.Key, Role: claim.RoleImplementer, TreeEpoch: 1, Generation: 1,
					State: supervise.StateSuspended, SuspendedBy: supervise.SuspendedByOperator,
				}); err != nil {
					t.Fatal(err)
				}
				const head = "4c1b8e2a6f9d3047b5e1c8a2f6d940b3e7c5a128"
				work := runtime.WorkspaceWork{Head: head, Commits: []string{head}, Count: 1}
				if _, err := sup.store.DeclinePodReplacement(ctx, "legion", issue.Key, declineOf(claim.RoleImplementer, "pod-1", at.Add(-time.Minute), work, nil)); err != nil {
					t.Fatal(err)
				}
			}
			start := mustOutboxRow(t, issue.Key, record.SuperviseRequest{Op: "start", Tree: issue.Tree, Role: "checker", Task: "Check it.", Generation: issue.Generation}, at)
			enqueueOutbox(t, runner.pool, runner.records, start)
			var id int64
			if err := runner.pool.QueryRow(ctx, `select id from outbox where issue = $1 and kind = 'supervise'`, issue.Key).Scan(&id); err != nil {
				t.Fatal(err)
			}
			noFreshPodWaitCopy(t, runner.pool, issue.Key)

			if err := runner.runRow(ctx, record.OutboxRow{ID: id, Kind: start.Kind, Issue: start.Issue}); err != nil {
				t.Fatal(err)
			}
			var since *time.Time
			if err := runner.pool.QueryRow(ctx, `select awaits_pod_since from outbox where id = $1`, id).Scan(&since); err != nil || since == nil {
				t.Fatalf("waiting start %d is dated %v, error %v; want the start still waiting on the pod", id, since, err)
			}
			if _, started := sup.Machine(mustClaimToken(t, issue.Key, "checker")); started {
				t.Fatal("the checker started on the pod that lacks its role")
			}
			noFreshPodWaitCopy(t, runner.pool, issue.Key)
		})
	}
	t.Run("update sweep with a round cap", func(t *testing.T) {
		rig := podBuiltBeforeChecker(t, readyWorker(claim.RoleImplementer))
		rig.s.cfg.PodUpdateMaxOpenRounds = new(1)
		rig.driftingIssue("LEGION-1", "1f0e5c2a-7b3d-4e98-a6c1-0d2f9b8e3a47")
		rig.startWaits(checkerRole, checkerWaits, true)
		noFreshPodWaitCopy(t, rig.pool, podUpdateIssue)

		rig.sweepsSettled(2)
		rig.noRoundOver("while the other issue holds the one open round", claim.RoleImplementer)
		noFreshPodWaitCopy(t, rig.pool, podUpdateIssue)
		rig.s.cfg.PodUpdateMaxOpenRounds = nil
		rig.tick()
		rig.awaitRound(claim.RoleImplementer, podUpdateRound)
	})
}

func noFreshPodWaitCopy(t *testing.T, pool *store.Pool, issue string) {
	t.Helper()
	var count int
	if err := pool.QueryRow(t.Context(), `select count(*) from outbox where issue = $1 and kind = 'controller_notice' and payload->>'kind' = 'pod-wait-held'`, issue).Scan(&count); err != nil {
		t.Fatalf("read the fresh pod-hold outbox rows of %s: %v", issue, err)
	}
	if count != 0 {
		t.Errorf("%s has %d fresh pod-wait-held controller rows; want none (ordinary pod wait or hold stays)", issue, count)
	}
}
