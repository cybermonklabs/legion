//go:build e2e

package daemon

import (
	"context"
	"debug/buildinfo"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"net"
	"net/http"
	"net/netip"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/nats-io/nats.go/jetstream"
	"google.golang.org/api/option"
	"google.golang.org/api/pubsub/v1"

	"github.com/sjawhar/legion/daemon/internal/alertline"
	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/ghrepo"
	"github.com/sjawhar/legion/daemon/internal/ompsessions"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/runtime/fake"
	"github.com/sjawhar/legion/daemon/internal/runtime/sandbox"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/testwait"
	"github.com/sjawhar/legion/daemon/internal/treelifecycle"
)

const (
	operatorFaultsProof = "scripts/e2e/operator-faults-rig.sh"
	faultRigPubSubHost  = "OPERATOR_FAULTS_PUBSUB_EMULATOR_HOST"
	faultRigGiveUp      = "intake-gave-up"
	faultRigWorkflow    = "workflow-run-failed"
	faultRigPod         = "workspace-no-reader"
)

type faultRigProject struct {
	key, file string
	run       int
	public    bool
}

type faultRigState struct {
	Daemon struct {
		Project string `json:"project"`
	} `json:"daemon"`
	IntakeGiveUps          api.IntakeGiveUpsView `json:"intakeGiveUps"`
	OperatorNoticesPending *int                  `json:"operatorNoticesPending"`
	OperatorFaults         []struct {
		Kind, Issue string
		Evidence    record.ControllerNotice
		OpenedAt    time.Time
	} `json:"operatorFaults"`
}

func TestOperatorFaultsLive(t *testing.T) {
	if os.Getenv(rigGrantsEnv) == "" {
		t.Skipf("%s sets the live rig inputs", operatorFaultsProof)
	}
	emulator := newFaultRigPubSub(t)

	var shared *rig
	var publicOperator *faultRigOperator
	var person controllerInboundClient
	missingFaults, missingPosts, missingRoleDeliveries := 0, 0, 0
	roleMode := os.Getenv("LEGION_E2E_OPERATOR_FAULTS_ROLE")
	if roleMode != "live" && roleMode != "control" && roleMode != "off" {
		t.Fatalf("the operator fault rig must select live, control or off for role delivery, got %q", roleMode)
	}
	for _, project := range []faultRigProject{
		{key: "OPPUBLIC", file: "public.yaml", run: 101, public: true},
		{key: "OPPRIVATE", file: "private.yaml", run: 202},
	} {
		r, reader := startFaultRig(t, project, shared, person)
		shared, person = r, reader
		var issue struct{ Key string }
		person.request(t, http.MethodPost, "/api/v2/issues", map[string]any{
			"project": project.key, "title": "Workspace release consent", "repo": liveRepo,
		}, http.StatusCreated, &issue)
		if !claim.KeyOfProject(project.key, issue.Key) {
			t.Fatalf("Dispatch created %q outside %s", issue.Key, project.key)
		}
		person.request(t, http.MethodPatch, "/api/v1/issues/"+issue.Key, map[string]string{"status": "in_progress"}, http.StatusOK, nil)
		pod := strings.ToLower(project.key) + "-pod"
		podRuntime, readerEvidence := seedFaultRigPod(t, r, issue.Key, pod)
		serveFirstMessageGitHub(t, r, issue.Key, firstMessageLiveRepository)
		alertTopic := ""
		if project.public {
			alertTopic = emulator.public.topic
		}
		// The route captures this value at boot. Both projects use the same loopback endpoint.
		t.Setenv(alertline.TopicVariable, alertTopic)
		var operator *faultRigOperator
		if roleMode != "off" {
			operator = newFaultRigOperator(t, r, project.public, roleMode == "control")
			if project.public {
				publicOperator = operator
			}
		}
		boot := func(o *overrides) {
			o.runtime = fakeRuntime(podRuntime, r.built).runtime
			o.idleTick = time.Second
			o.alertClientOptions = emulator.options
		}
		r.bootWith(boot)
		requireFaultRigNoController(t, r, person)
		stream, err := r.js.Stream(t.Context(), "ENVOY_NOTIFICATIONS")
		if err != nil {
			t.Fatal(err)
		}
		dispatch := faultRigConsumer(t, stream, project.key, "dispatch")
		github := faultRigConsumer(t, stream, project.key, "github")
		subject := "notifications.dispatch.issue." + issue.Key + ".issue.updated"
		giveUpSeq := faultRigPublish(t, r.js, subject, []byte(`{`))
		faultRigAck(t, dispatch, giveUpSeq)
		workflowURL, alertKey := faultRigWatchedRun(t, r, github, project)
		awaitFaultRigConsent(t, r, podRuntime, issue.Key, pod, readerEvidence)
		emulator.assertAlert(t, r, project, workflowURL, alertKey)
		requireFaultRigNoController(t, r, person)

		state := readFaultRigState(t, r)
		var giveUp *api.IntakeGiveUpView
		for _, row := range state.IntakeGiveUps.Newest {
			if row.StreamSeq == giveUpSeq && row.Consumer == dispatch.CachedInfo().Name && row.Subject == subject {
				giveUp = &row
				break
			}
		}
		if giveUp == nil || giveUp.ID == 0 || giveUp.Deliveries != 1 || !strings.Contains(giveUp.LastError, "decode Envoy envelope") {
			t.Fatalf("%s: the original intake give-up at %s sequence %d is absent or incomplete: %+v", project.key, subject, giveUpSeq, giveUp)
		}
		t.Logf("%s: intake gave up row %d at stream sequence %d, workflow delivery acknowledged, pod %s kept without consent", project.key, giveUp.ID, giveUpSeq, pod)

		faults := map[string]record.ControllerNotice{}
		for _, want := range []struct{ kind, issue string }{
			{faultRigGiveUp, project.key}, {faultRigWorkflow, project.key}, {faultRigPod, issue.Key},
		} {
			matches := 0
			for _, got := range state.OperatorFaults {
				if got.Kind != want.kind || got.Issue != want.issue {
					continue
				}
				matches++
				if got.OpenedAt.IsZero() || string(got.Evidence.Kind) != want.kind {
					t.Fatalf("%s: fault %s needs its opening time and evidence kind, got %v and %q", project.key, got.Kind, got.OpenedAt, got.Evidence.Kind)
				}
				faults[want.kind] = got.Evidence
			}
			switch matches {
			case 0:
				missingFaults++
				t.Errorf("missing operator fault: %s %s %s", project.key, want.kind, want.issue)
			case 1:
				t.Logf("%s: legion state --json shows %s for %s", project.key, want.kind, want.issue)
			default:
				t.Fatalf("%s: legion state --json shows %d copies of %s for %s", project.key, matches, want.kind, want.issue)
			}
		}
		if evidence, ok := faults[faultRigGiveUp]; ok {
			if evidence.Count != 1 || len(evidence.GiveUps) != 1 || evidence.GiveUps[0].ID != giveUp.ID ||
				evidence.GiveUps[0].Consumer != giveUp.Consumer || evidence.GiveUps[0].Subject != giveUp.Subject ||
				evidence.GiveUps[0].StreamSeq != giveUp.StreamSeq || evidence.GiveUps[0].LastError != giveUp.LastError {
				t.Fatalf("%s: give-up fault evidence names %+v (count %d); want intake row %+v", project.key, evidence.GiveUps, evidence.Count, giveUp)
			}
		}
		if evidence, ok := faults[faultRigWorkflow]; ok {
			if evidence.Ref != workflowURL {
				t.Fatalf("%s: workflow fault links %q, want %q", project.key, evidence.Ref, workflowURL)
			}
			requireFaultRigWords(t, evidence.Reason, liveRepo+"/"+project.file, "schedule", "failure")
		}
		if evidence, ok := faults[faultRigPod]; ok {
			requireFaultRigWords(t, evidence.Reason, pod, issue.Key, readerEvidence, "legion issue confirm-pod-release")
			if !awaitFaultRigIssueMessage(t, r, person, issue.Key, evidence.Reason) {
				missingPosts++
			}
		}
		if operator != nil {
			missingRoleDeliveries += operator.check(boot, state, issue.Key, faults)
		}
		r.d.stop()
	}
	if publicOperator != nil {
		for _, notice := range publicOperator.delivered() {
			if !claim.KeyOfProject(publicOperator.r.cfg.Project, notice.Issue) {
				t.Errorf("public operator received a foreign notice on %s", notice.Issue)
			}
		}
	}
	t.Logf("operator fault verification completed: projects=2 missing-faults=%d missing-issue-posts=%d", missingFaults, missingPosts)
	if roleMode != "off" {
		t.Logf("operator role verification completed: projects=2 missing-deliveries=%d", missingRoleDeliveries)
	}
}

func startFaultRig(t *testing.T, project faultRigProject, shared *rig, person controllerInboundClient) (*rig, controllerInboundClient) {
	t.Helper()
	opts := rigOptions{script: operatorFaultsProof, model: rigModelStandin, project: project.key, shared: shared}
	if shared == nil {
		issuer, identity := firstMessageIdentity(t)
		opts.dispatch = true
		opts.dispatchTokenFile = identity
		opts.dispatchEnv = []string{"DISPATCH_IDENTITY=cookie", "DISPATCH_DEV_SIGNIN=1", "DISPATCH_INSECURE_COOKIE=1"}
		opts.listenerEnv = []string{
			"ENVOY_OIDC_ISSUER=" + issuer, "ENVOY_OIDC_AUDIENCE=" + firstMessageAudience,
			"ENVOY_OIDC_ACCOUNTS=" + firstMessageDispatchPrincipal, "ENVOY_DISPATCH_PRINCIPAL=" + firstMessageDispatchPrincipal,
		}
	}
	r := startRig(t, opts)
	if r.listener == nil || r.scratch == nil || os.Getenv("LIVE_RIG_LISTENER") != "checkout" || os.Getenv("LEGION_E2E_RIG_DISPATCH_BINARY") == "" {
		t.Fatal("the operator faults proof needs the checkout's listener and Dispatch from scripts/e2e/lib/live-rig.sh")
	}
	if shared == nil {
		person = controllerInboundSignIn(t, r.scratch.base)
	}
	person.request(t, http.MethodPost, "/api/v1/projects", map[string]string{"key": project.key, "name": "Operator proof " + project.key}, http.StatusCreated, nil)
	r.cfg.DispatchURL = r.scratch.base
	r.cfg.DispatchTokenFile = r.rt.dispatchTokenFile
	r.cfg.DispatchTokenBroker = true
	r.cfg.ControllerLaunch = config.ControllerLaunchOperator
	r.cfg.ControllerP0 = false
	r.cfg.Projects[project.key] = config.Project{WatchedWorkflows: []config.WatchedWorkflow{{
		Repository: ghrepo.MustParse(liveRepo), File: project.file, Events: []string{"schedule"},
	}}}
	kube := newIssueSandboxAPI()
	kube.serve(t)
	// Boot reads a Kubernetes client configuration even when the pod runtime is replaced.
	r.cfg.Runtime = config.Runtime{Name: "kubernetes", Kubernetes: &config.Kubernetes{
		Namespace: sandboxNamespace, Image: idleRigImage, StorageClass: "standard", IssueVolume: "1Gi",
		Kubeconfig: writeKubeconfig(t, kube.url, "test"),
		Resources:  config.DefaultResources(), RepositoryCache: config.DefaultRepositoryCache(),
		SessionStore: ompsessions.Store{Kind: ompsessions.StoreCloudSQLIAM,
			Database: ompsessions.Database{Instance: "example:us-central1:sessions", Name: idleRigDatabase(t, r.st.Pool()), User: idleRigUser(t, r.st.Pool())}},
		IdleRelease: config.IdleReleaseConfig{IdleMinutes: idleRigIdleMinutes, BackstopMinutes: idleRigBackstopMinutes},
	}}
	return r, person
}

func seedFaultRigPod(t *testing.T, r *rig, issue, pod string) (*releaseRuntime, string) {
	t.Helper()
	ctx := t.Context()
	if err := store.Transact(ctx, r.st.Pool(), func(ctx context.Context, tx pgx.Tx) error {
		_, err := seedIssueAt(ctx, tx, r.records, record.Issue{
			Key: issue, Repo: liveRepo, DefaultBranch: "main", GitHubRepo: liveRepo, Project: r.cfg.Project,
			Tree: issue, Title: "Workspace release consent", Phase: phase.Implementing, Generation: 1,
			Status: "in_progress", DispatchStatus: "in_progress", Rank: "U",
		}, phase.Implementing)
		return err
	}); err != nil {
		t.Fatalf("seed %s's issue standing: %v", issue, err)
	}
	if _, err := r.st.OpenTreeLifecycle(ctx, r.project, issue, treelifecycle.AuthorityWorkflow); err != nil {
		t.Fatal(err)
	}
	token := r.token(issue, claim.RoleImplementer)
	if err := r.st.PutClaim(ctx, supervise.Claim{
		Token: token, Project: r.project, Tree: issue, Issue: issue, Role: claim.RoleImplementer,
		TreeEpoch: 1, Generation: 1, ServingGeneration: 1, State: supervise.StateFailed,
		PluginContract: api.DaemonAPIVersion(),
	}); err != nil {
		t.Fatalf("seed the ended claim of %s: %v", issue, err)
	}
	rt := &releaseRuntime{Runtime: fake.NewRuntime(), image: runtime.PodImageConfigured, sandboxName: sandbox.SandboxName(token)}
	rt.ScriptIssuePod(issue, pod)
	unread := launcherNoReaderRead(issue, pod)
	rt.FailWorkspaceWork(issue, unread)
	return rt, unread.Evidence[0]
}

func requireFaultRigNoController(t *testing.T, r *rig, person controllerInboundClient) {
	t.Helper()
	project := r.cfg.Project
	if row, found, err := r.st.Controller(t.Context(), r.project); err != nil || found {
		t.Fatalf("%s: expected no local controller record, found=%t row=%+v error=%v", project, found, row, err)
	}
	if holder, status, err := r.roleHolder(claim.ControllerToken(r.project)); err != nil || holder != "" {
		t.Fatalf("%s: expected no Envoy controller holder, got holder=%q status=%q error=%v", project, holder, status, err)
	}
	testwait.WithinPolling(t, time.Minute, 100*time.Millisecond, project+" publishing no controller to Dispatch", func() bool {
		var publication struct {
			Session  *string `json:"session"`
			Revision *int64  `json:"revision"`
		}
		person.request(t, http.MethodGet, "/api/v2/projects/"+project+"/controller", nil, http.StatusOK, &publication)
		if publication.Session != nil {
			t.Fatalf("%s: Dispatch published controller session %q", project, *publication.Session)
		}
		return publication.Revision != nil
	})
	t.Logf("%s: no controller in Legion, Envoy or Dispatch", project)
}

func faultRigConsumer(t *testing.T, stream jetstream.Stream, project, source string) jetstream.Consumer {
	t.Helper()
	name := "legion-go-" + project + "-" + source
	var consumer jetstream.Consumer
	var err error
	testwait.WithinPolling(t, time.Minute, 100*time.Millisecond, "JetStream consumer "+name, func() bool {
		consumer, err = stream.Consumer(t.Context(), name)
		return err == nil
	})
	return consumer
}

func faultRigPublish(t *testing.T, js jetstream.JetStream, subject string, data []byte) uint64 {
	t.Helper()
	ack, err := js.Publish(t.Context(), subject, data)
	if err != nil {
		t.Fatalf("publish %s: %v", subject, err)
	}
	return ack.Sequence
}

func faultRigAck(t *testing.T, consumer jetstream.Consumer, seq uint64) {
	t.Helper()
	testwait.WithinPolling(t, time.Minute, 100*time.Millisecond,
		fmt.Sprintf("%s acknowledging stream sequence %d", consumer.CachedInfo().Name, seq), func() bool {
			info, err := consumer.Info(t.Context())
			return err == nil && info.AckFloor.Stream >= seq
		})
}

func faultRigWatchedRun(t *testing.T, r *rig, consumer jetstream.Consumer, project faultRigProject) (url, key string) {
	t.Helper()
	filename := strings.ReplaceAll(project.file, ".", "_")
	subject := "notifications.github." + strings.ReplaceAll(liveRepo, "/", ".") + ".default_branch.workflow." + filename + ".completed.schedule"
	event := "operator-rig-workflow-" + project.key
	payload, err := json.Marshal(map[string]any{"kind": "workflow", "action": "completed", "repo": liveRepo,
		"path": ".github/workflows/" + project.file, "event": "schedule", "conclusion": "failure",
		"head_branch": "main", "run_id": project.run, "run_attempt": 1})
	if err != nil {
		t.Fatal(err)
	}
	envelope, err := json.Marshal(map[string]any{
		"event_id": event, "source": "github", "source_event_id": event, "topic": subject,
		"dedupe_key": event, "issued_at": time.Now().UnixMilli(), "payload_summary": event, "payload": string(payload), "trace_id": event,
	})
	if err != nil {
		t.Fatal(err)
	}
	faultRigAck(t, consumer, faultRigPublish(t, r.js, subject, envelope))
	return fmt.Sprintf("https://github.com/%s/actions/runs/%d", liveRepo, project.run), fmt.Sprintf("run/%s/%d/1", liveRepo, project.run)
}

type faultRigPubSub struct {
	service         *pubsub.Service
	options         []option.ClientOption
	public, private faultRigTopic
}

type faultRigTopic struct {
	topic, subscription string
}

func newFaultRigPubSub(t *testing.T) *faultRigPubSub {
	t.Helper()
	endpoint := os.Getenv(faultRigPubSubHost)
	host, portText, splitErr := net.SplitHostPort(endpoint)
	address, addrErr := netip.ParseAddr(host)
	port, portErr := strconv.ParseUint(portText, 10, 16)
	if splitErr != nil || addrErr != nil || !address.IsLoopback() || portErr != nil || port == 0 {
		t.Fatalf("Set %s to the Pub/Sub emulator's numeric loopback host and port, such as 127.0.0.1:8085.", faultRigPubSubHost)
	}
	options := []option.ClientOption{
		option.WithEndpoint("http://" + net.JoinHostPort(address.String(), strconv.FormatUint(port, 10)) + "/"),
		option.WithoutAuthentication(),
	}
	service, err := pubsub.NewService(t.Context(), options...)
	if err != nil {
		t.Fatalf("create the Pub/Sub emulator client at %s: %v", endpoint, err)
	}
	em := &faultRigPubSub{service: service, options: options}
	project := "projects/operator-rig-" + strings.ToLower(randomSuffix(t))
	em.public = em.create(t, project, "public-alerts")
	em.private = em.create(t, project, "private-alerts")
	// An empty pull cannot prove the private subscription can receive a publication.
	const probe = "private subscription probe"
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	if _, err := service.Projects.Topics.Publish(em.private.topic, &pubsub.PublishRequest{
		Messages: []*pubsub.PubsubMessage{{Data: base64.StdEncoding.EncodeToString([]byte(probe))}},
	}).Context(ctx).Do(); err != nil {
		t.Fatalf("publish the probe to %s: %v", em.private.topic, err)
	}
	message := em.receive(t, em.private)
	if string(message.data) != probe {
		t.Fatalf("%s: received %q, want the private subscription probe", em.private.subscription, message.data)
	}
	em.ack(t, em.private, message.ackID)
	t.Logf("Pub/Sub emulator %s: created %s and %s and read the private subscription probe", endpoint, em.public.topic, em.private.topic)
	return em
}

func (em *faultRigPubSub) create(t *testing.T, project, name string) faultRigTopic {
	t.Helper()
	target := faultRigTopic{topic: project + "/topics/" + name, subscription: project + "/subscriptions/" + name}
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	if _, err := em.service.Projects.Topics.Create(target.topic, &pubsub.Topic{}).Context(ctx).Do(); err != nil {
		t.Fatalf("create Pub/Sub emulator topic %s: %v", target.topic, err)
	}
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		if _, err := em.service.Projects.Topics.Delete(target.topic).Context(ctx).Do(); err != nil {
			t.Errorf("delete Pub/Sub emulator topic %s: %v", target.topic, err)
		}
	})
	if _, err := em.service.Projects.Subscriptions.Create(target.subscription, &pubsub.Subscription{
		Topic: target.topic,
	}).Context(ctx).Do(); err != nil {
		t.Fatalf("create Pub/Sub emulator subscription %s: %v", target.subscription, err)
	}
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		if _, err := em.service.Projects.Subscriptions.Delete(target.subscription).Context(ctx).Do(); err != nil {
			t.Errorf("delete Pub/Sub emulator subscription %s: %v", target.subscription, err)
		}
	})
	return target
}

func (em *faultRigPubSub) pull(t *testing.T, target faultRigTopic) []*pubsub.ReceivedMessage {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	got, err := em.service.Projects.Subscriptions.Pull(target.subscription, &pubsub.PullRequest{
		MaxMessages: 10, ReturnImmediately: true,
	}).Context(ctx).Do()
	if err != nil {
		t.Fatalf("pull Pub/Sub emulator subscription %s: %v", target.subscription, err)
	}
	return got.ReceivedMessages
}

type faultRigReceipt struct {
	id, ackID string
	data      []byte
}

func (em *faultRigPubSub) receive(t *testing.T, target faultRigTopic) faultRigReceipt {
	t.Helper()
	var messages []*pubsub.ReceivedMessage
	testwait.WithinPolling(t, time.Minute, 100*time.Millisecond, "a Pub/Sub message on "+target.subscription, func() bool {
		messages = em.pull(t, target)
		return len(messages) > 0
	})
	if len(messages) != 1 || messages[0] == nil || messages[0].Message == nil || messages[0].AckId == "" || messages[0].Message.MessageId == "" {
		t.Fatalf("%s: expected one Pub/Sub message with its receipt, got %v", target.subscription, messages)
	}
	msg := messages[0]
	data, err := base64.StdEncoding.DecodeString(msg.Message.Data)
	if err != nil {
		t.Fatalf("decode Pub/Sub message %s on %s: %v", msg.Message.MessageId, target.subscription, err)
	}
	return faultRigReceipt{id: msg.Message.MessageId, ackID: msg.AckId, data: data}
}

func (em *faultRigPubSub) ack(t *testing.T, target faultRigTopic, id string) {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	if _, err := em.service.Projects.Subscriptions.Acknowledge(target.subscription, &pubsub.AcknowledgeRequest{
		AckIds: []string{id},
	}).Context(ctx).Do(); err != nil {
		t.Fatalf("acknowledge Pub/Sub message on %s: %v", target.subscription, err)
	}
}

func (em *faultRigPubSub) assertAlert(t *testing.T, r *rig, project faultRigProject, workflowURL, alertKey string) {
	t.Helper()
	if project.public {
		message := em.receive(t, em.public)
		var alert map[string]string
		if err := json.Unmarshal(message.data, &alert); err != nil {
			t.Fatalf("decode public Pub/Sub alert %s: %v", message.id, err)
		}
		if alert["key"] != "legion/"+project.key+"/"+alertKey || alert["url"] != workflowURL {
			t.Fatalf("%s: Pub/Sub recorded %v; want %s with link %s", project.key, alert, alertKey, workflowURL)
		}
		requireFaultRigWords(t, alert["instructions"], liveRepo+"/"+project.file, "schedule", "failure")
		em.ack(t, em.public, message.ackID)
		writeFaultRigEvidence(t, r, "public-pubsub.json", map[string]any{
			"topic": em.public.topic, "subscription": em.public.subscription, "messageId": message.id, "alert": alert,
		})
		t.Logf("%s: read and acknowledged Pub/Sub message %s for %s at %s", project.key, message.id, alert["key"], alert["url"])
	} else {
		logs := r.daemon.matching(func(row loggedRecord) bool {
			return row.Message == alertline.NoRecipientMessage && row.Attrs["project"] == project.key && row.Attrs["key"] == alertKey
		})
		if len(logs) != 1 {
			t.Fatalf("%s: want one no-recipient report for %s, got %v", project.key, workflowURL, logs)
		}
		writeFaultRigEvidence(t, r, "private-no-recipient.json", logs[0].Attrs)
	}
	counts := map[string]int{}
	for _, target := range []faultRigTopic{em.public, em.private} {
		counts[target.subscription] = len(em.pull(t, target))
		if counts[target.subscription] != 0 {
			t.Fatalf("%s: unexpected Pub/Sub messages remaining on %s: %d", project.key, target.subscription, counts[target.subscription])
		}
	}
	writeFaultRigEvidence(t, r, project.key+"-pubsub-empty.json", counts)
	t.Logf("%s: both Pub/Sub subscriptions returned no further messages", project.key)
}

func awaitFaultRigConsent(t *testing.T, r *rig, rt *releaseRuntime, issue, pod, evidence string) {
	t.Helper()
	if changed, err := r.st.Pool().Exec(t.Context(), `update claims set updated_at = now() - interval '30 minutes' where issue = $1`, issue); err != nil || changed.RowsAffected() != 1 {
		t.Fatalf("make %s's claim eligible for idle release: updated %d claims, want one: %v", issue, changed.RowsAffected(), err)
	}
	var readings store.WorkspaceReleaseRecords
	testwait.WithinPolling(t, time.Minute, 100*time.Millisecond, "a real idle release check of "+issue+" finding no reader", func() bool {
		var err error
		readings, err = r.st.WorkspaceReleaseRecords(t.Context(), r.project, issue)
		if err != nil {
			t.Fatal(err)
		}
		return len(readings.Observations) > 0
	})
	if got := readings.Observations[0]; got.PodUID != pod || got.Operation != store.PodReleaseIdleRelease ||
		len(got.Evidence) != 1 || got.Evidence[0] != evidence || len(readings.Confirmations) != 0 ||
		len(rt.CallsOf("PodWorkspaceWork")) == 0 || len(rt.teardownsAsked()) != 0 {
		t.Fatalf("%s: need a read of %s that kept it without consent or teardown, got %+v, calls %v", issue, pod, readings, rt.teardownsAsked())
	}
	writeFaultRigEvidence(t, r, r.cfg.Project+"-release-record.json", readings)
}

func readFaultRigState(t *testing.T, r *rig) faultRigState {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), time.Minute)
	defer cancel()
	cmd := exec.CommandContext(ctx, r.legion, "state", "--json", "--operator-token-file", r.cfg.OperatorTokenFile)
	cmd.Env = []string{"PATH=" + os.Getenv("PATH"), "HOME=" + r.home, "LEGION_DAEMON_URL=" + r.cfg.DaemonURL,
		rigRunEnv + "=" + os.Getenv(rigRunEnv)}
	body, err := cmd.Output()
	if exit, ok := err.(*exec.ExitError); ok {
		t.Fatalf("%s: legion state --json: %v\n%s", r.cfg.Project, err, exit.Stderr)
	}
	if err != nil {
		t.Fatalf("%s: legion state --json: %v", r.cfg.Project, err)
	}
	var state faultRigState
	if err := json.Unmarshal(body, &state); err != nil || state.Daemon.Project != r.cfg.Project || state.OperatorFaults == nil {
		t.Fatalf("%s: legion state --json did not return that daemon's operatorFaults array: project=%q, error=%v", r.cfg.Project, state.Daemon.Project, err)
	}
	if err := os.WriteFile(filepath.Join(r.evidence, r.cfg.Project+"-state.json"), body, 0o600); err != nil {
		t.Fatal(err)
	}
	info, err := buildinfo.ReadFile(r.legion)
	if err != nil {
		t.Fatalf("read the tested legion binary's build information: %v", err)
	}
	if err := os.WriteFile(filepath.Join(r.evidence, r.cfg.Project+"-legion-buildinfo.txt"), []byte(info.String()), 0o600); err != nil {
		t.Fatal(err)
	}
	return state
}

func awaitFaultRigIssueMessage(t *testing.T, r *rig, person controllerInboundClient, issue, reason string) bool {
	t.Helper()
	forIssue := "/api/v1/issues/" + issue + "/messages"
	var threads []struct {
		Message struct {
			ID, Body string
			IssueKey string `json:"issue_key"`
			Author   struct{ ID string }
		} `json:"message"`
	}
	found := testwait.Holds(testwait.Bounded(t, time.Minute, time.Second), 100*time.Millisecond, func() bool {
		person.request(t, http.MethodGet, forIssue, nil, http.StatusOK, &threads)
		if threads == nil {
			t.Fatalf("Dispatch issue %s did not return a message list", issue)
		}
		ids := []string{}
		for _, thread := range threads {
			body, _, _ := strings.Cut(thread.Message.Body, "\n\n<!-- legion-outbox:")
			if body == reason && thread.Message.IssueKey == issue && thread.Message.Author.ID == "legion-daemon:"+r.cfg.Project {
				ids = append(ids, thread.Message.ID)
			}
		}
		if len(ids) == 0 {
			return false
		}
		if len(ids) != 1 || ids[0] == "" {
			t.Fatalf("%s: want one identified daemon message carrying the fault, got %v", issue, ids)
		}
		t.Logf("%s: Dispatch issue %s has pod fault message %s", r.cfg.Project, issue, ids[0])
		return true
	})
	writeFaultRigEvidence(t, r, r.cfg.Project+"-issue-messages.json", threads)
	if !found {
		t.Errorf("missing operator fault issue post: %s %s", r.cfg.Project, issue)
	}
	return found
}

func writeFaultRigEvidence(t *testing.T, r *rig, name string, view any) {
	t.Helper()
	data, err := json.MarshalIndent(view, "", "  ")
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(r.evidence, name), append(data, '\n'), 0o600); err != nil {
		t.Fatal(err)
	}
}

func requireFaultRigWords(t *testing.T, text string, fragments ...string) {
	t.Helper()
	for _, fragment := range fragments {
		if !strings.Contains(text, fragment) {
			t.Fatalf("operator evidence %q does not name %q", text, fragment)
		}
	}
}
