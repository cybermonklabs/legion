package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/envoy/cievidence"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/bus/bustest"
	"github.com/sjawhar/envoy/internal/cistore"
	"github.com/sjawhar/envoy/internal/cmdtest"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/logging"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	reconcile "github.com/sjawhar/envoy/internal/topology"
	"github.com/sjawhar/envoy/internal/webhook"
	"github.com/sjawhar/envoy/listenerwire"
	"github.com/sjawhar/envoy/natsgrant"
	"github.com/sjawhar/envoy/topology"
)

// testEvidenceBucketConfig is the CI evidence bucket's row (cistore.EvidenceBucketConfig) with only
// its copies and its byte limit reduced, for a test server of one copy that keeps no production
// budget, as natsd -ci-evidence reduces them.
func testEvidenceBucketConfig() jetstream.KeyValueConfig {
	config := cistore.EvidenceBucketConfig()
	config.Replicas, config.MaxBytes = 1, 64<<20
	return config
}

// provisionCIEvidence makes the CI evidence bucket on conn's account as the topology service makes
// it before a listener with the GitHub webhook route starts: from the bucket's row in
// topology.Declared(), with only its copies and byte limit reduced as testEvidenceBucketConfig
// reduces them. That listener opens the bucket and never makes it, and keeps the route closed
// without it (openCIWebhookStore).
func provisionCIEvidence(t *testing.T, conn *natsgo.Conn) {
	t.Helper()
	reduced := testEvidenceBucketConfig()
	for _, row := range topology.Declared() {
		if row.Bucket != nil && row.Bucket.Bucket == cievidence.EvidenceBucketName {
			row.Bucket.Replicas, row.Bucket.MaxBytes = reduced.Replicas, reduced.MaxBytes
			if _, err := reconcile.Apply(testwait.Context(t), conn, []topology.Store{row}, reconcile.FixedNames); err != nil {
				t.Fatalf("apply the CI evidence bucket's declared row: %v", err)
			}
			return
		}
	}
	t.Fatalf("topology.Declared() holds no row of the bucket %s", cievidence.EvidenceBucketName)
}

// ciRouteStart is a listener's start of its GitHub webhook route over one account
// (startCIRoute): the CI store openCIWebhookStore opened, where it publishes its revision loop, the
// webhook routes main opens behind the webhook gate, and what the start logged.
type ciRouteStart struct {
	ci       *ciWebhookStore
	loops    *atomic.Pointer[cistore.RevisionLoop]
	webhooks http.Handler
	logs     *cmdtest.LockedBuffer
}

// startCIRoute runs the step of a listener's start that opens its GitHub webhook route on client,
// with env as its environment: openCIWebhookStore, then the webhook routes, GitHub's and Slack's,
// opened behind the webhook gate as main opens them (ciWebhookStore.routes, openWebhooks). The start
// ends the process only where this step answers an error (main's log.Fatal), so a step that answers
// none leaves the listener running; a row that wants it running fails at such an error.
func startCIRoute(t *testing.T, client *bus.Client, env map[string]string, options ...bus.ConnectOption) *ciRouteStart {
	t.Helper()
	logs := &cmdtest.LockedBuffer{}
	logger := logging.NewWithWriter("test", logs)
	loops := new(atomic.Pointer[cistore.RevisionLoop])
	ci, err := openCIWebhookStore(testwait.Context(t), client, logger, func(name string) string { return env[name] }, "", 1, loops, []string{client.Conn.ConnectedUrl()}, append(heldClient(t), options...)...)
	if err != nil {
		t.Fatalf("the start ended at the CI store's open, where the listener exits: %v\n%s", err, logs.String())
	}
	t.Cleanup(func() {
		if !ci.stop(testwait.Context(t)) {
			t.Errorf("the revision loop did not stop")
		}
		ci.ciStore().StopWatch()
	})
	return &ciRouteStart{ci: ci, loops: loops, webhooks: ciRouteWebhooks(ci, client, logger), logs: logs}
}

// ciRouteWebhooks is the webhook gate main opens over ci: the GitHub and Slack routes, the GitHub
// route refusing the events that record checks while ci's evidence bucket is not ready.
func ciRouteWebhooks(ci *ciWebhookStore, client *bus.Client, logger *logging.Logger) http.Handler {
	hooks := webhookRoutes(&webhook.WebhookConfig{
		GitHub:     &webhook.GitHubWebhook{Secret: webhookSecret, MentionTrigger: "@legion"},
		Slack:      &webhook.SlackWebhook{Secret: webhookSecret},
		BodyBudget: webhook.DefaultBodyBudget,
	}, nil)
	gate := newStartingGate("webhook", logger)
	openWebhooks(gate, ci.routes(hooks, logger), client, ci.recorder())
	return gate
}

// post answers an unsigned delivery of event to path through webhooks: a route that serves refuses
// its signature, and a closed one answers 503 "service starting".
func post(t *testing.T, webhooks http.Handler, path, event string) (int, string) {
	t.Helper()
	recorder := httptest.NewRecorder()
	request := httptest.NewRequest(http.MethodPost, path, strings.NewReader(`{"zen":"unsigned"}`)).WithContext(testwait.Context(t))
	request.Header.Set("X-GitHub-Event", event)
	request.Header.Set("X-GitHub-Delivery", "ci-evidence-readiness")
	testwait.Returns(t, "POST "+path+" to answer", func() { webhooks.ServeHTTP(recorder, request) })
	return recorder.Code, recorder.Body.String()
}

// refusedPullRequestDelivery is the delivery id of refusedPullRequest, which its envelope carries as
// its source event id.
const refusedPullRequestDelivery = "ci-evidence-refused-pull-request"

// refusedPullRequest is the body of a pull request of acme/widgets#7 opened, which the GitHub route
// publishes on that pull request's topic and records nothing of.
const refusedPullRequest = `{"action":"opened","number":7,` +
	`"pull_request":{"number":7,"title":"opened while the CI evidence bucket is not ready","html_url":"https://github.com/acme/widgets/pull/7","user":{"login":"example-author"},"body":"a pull request body with no trigger in it"},` +
	`"repository":{"name":"widgets","owner":{"login":"acme"},"full_name":"acme/widgets"},` +
	`"sender":{"login":"example-author","type":"User"}}`

// githubRecordingEvents are the GitHub events whose deliveries the GitHub route records in the CI
// store (webhook.GitHubHandler), and githubPublishingEvents some it records nothing of, a commit
// status among them, which the route records only where the webhook of the App it serves delivered
// it, and these deliveries name no webhook.
var (
	githubRecordingEvents  = []string{"check_run", "check_suite", "workflow_run"}
	githubPublishingEvents = []string{"pull_request", "issue_comment", "push", "status", "ping"}
)

// ciEvidenceHealth answers /healthz, as the listener mounts it, over healthy, with ci as the
// listener's CI store (listenerDeps.ci), whose refusal it reports.
func ciEvidenceHealth(t *testing.T, healthy *listenerDeps, ci *ciWebhookStore) (int, listenerwire.Health) {
	t.Helper()
	deps := *healthy
	deps.ci = ci
	var state atomic.Pointer[listenerDeps]
	state.Store(&deps)
	recorder := httptest.NewRecorder()
	healthzHandler(&state, nil, nil, nil).ServeHTTP(recorder, httptest.NewRequest(http.MethodGet, "/healthz", nil).WithContext(testwait.Context(t)))
	var health listenerwire.Health
	if err := json.Unmarshal(recorder.Body.Bytes(), &health); err != nil {
		t.Fatalf("decode /healthz %q: %v", recorder.Body.String(), err)
	}
	return recorder.Code, health
}

// requireRouteClosed fails unless ci's refusal is a refusal of the CI evidence bucket that names
// reason and is one of the three reasons a listener refuses the events that record checks for;
// unless the GitHub route answers a delivery of each such event (githubRecordingEvents) 503
// "service starting" through the webhook gate, unsigned, so before it reads the body; unless it
// serves each other event (githubPublishingEvents), refusing the unsigned delivery's signature, and
// publishes a signed pull request's delivery on client's notification stream; unless the Slack
// route serves; and unless /healthz over healthy, with ci, answers 200 "degraded" naming the CI
// evidence bucket and reason. logs, where not nil, is what the start logged, which must carry its
// ERROR line with the reason.
func requireRouteClosed(t *testing.T, healthy *listenerDeps, webhooks http.Handler, client *bus.Client, logs *cmdtest.LockedBuffer, ci *ciWebhookStore, reason error, words string) {
	t.Helper()
	if refused := ci.refusal(); refused == nil || !errors.Is(refused, reason) || !evidenceNotReady(refused) || !strings.Contains(refused.Error(), words) {
		t.Fatalf("the start's refusal of the CI evidence bucket is %v, want %v naming %q", refused, reason, words)
	}
	for _, event := range githubRecordingEvents {
		if code, answer := post(t, webhooks, "/webhook/github", event); code != http.StatusServiceUnavailable || !strings.Contains(answer, "service starting") {
			t.Fatalf("POST /webhook/github of a %s while the CI evidence bucket is not ready: %d %q, want the closed gate's 503 service starting", event, code, answer)
		}
	}
	for _, event := range githubPublishingEvents {
		if code, answer := post(t, webhooks, "/webhook/github", event); code != http.StatusUnauthorized {
			t.Fatalf("POST /webhook/github of an unsigned %s while the CI evidence bucket is not ready: %d %q, want the route's 401 for its signature, since it records no check of a %s", event, code, answer, event)
		}
	}
	recorder := httptest.NewRecorder()
	request := githubDelivery("pull_request", refusedPullRequestDelivery, refusedPullRequest).WithContext(testwait.Context(t))
	testwait.Returns(t, "the pull request's delivery to answer", func() { webhooks.ServeHTTP(recorder, request) })
	if recorder.Code != http.StatusOK || recorder.Body.String() != "ok" {
		t.Fatalf("a signed pull request's delivery while the CI evidence bucket is not ready: %d %q, want 200 ok", recorder.Code, recorder.Body.String())
	}
	subject := contracts.GithubSubject("acme", "widgets", "pr.7")
	message, err := client.JS().GetLastMsg(bus.Stream, subject)
	if err != nil {
		t.Fatalf("the pull request answered 200 while the CI evidence bucket is not ready, and the stream holds nothing on %s: %v", subject, err)
	}
	var envelope contracts.Envelope
	if err := json.Unmarshal(message.Data, &envelope); err != nil || envelope.SourceEventID != refusedPullRequestDelivery {
		t.Fatalf("the stream's last message on %s is %s (%v), want the pull request's delivery %s", subject, message.Data, err, refusedPullRequestDelivery)
	}
	if code, answer := post(t, webhooks, "/webhook/slack", "ping"); code == http.StatusServiceUnavailable {
		t.Fatalf("POST /webhook/slack while the CI evidence bucket is not ready: %d %q, want the Slack route served, since it records no check", code, answer)
	}
	if logs != nil {
		line := logs.Lines(ciEvidenceNotReadyLine)
		if line == "" || !strings.Contains(line, words) || !strings.Contains(line, `"level":"ERROR"`) {
			t.Fatalf("the start logged no ERROR %q naming %q:\n%s", ciEvidenceNotReadyLine, words, logs.String())
		}
	}
	code, health := ciEvidenceHealth(t, healthy, ci)
	if code != http.StatusOK || health.Status != listenerwire.HealthDegraded || !strings.Contains(health.Error, "CI evidence bucket unavailable: ") || !strings.Contains(health.Error, words) {
		t.Fatalf("/healthz while the CI evidence bucket is not ready: %d %+v, want 200 degraded naming the CI evidence bucket and %q", code, health, words)
	}
	if health.SessionCache == nil || health.DurableLag == nil {
		t.Fatalf("/healthz while the CI evidence bucket is not ready dropped the healthy answer's fields: %+v", health)
	}
}

// A listener with the GitHub webhook route opens the CI evidence bucket by name and never makes it,
// and records no check until the bucket is there, granted, and holds the settings that decide how
// the store behaves (cistore.EvidenceBucketConfig, EvidenceBucketReady). An absent bucket, a lookup
// the listener's grant refuses (natsgrant.WebhookListener less its evidence entries,
// withoutEvidenceAccess) and a bucket that differs from its row in one such setting each leave the
// start going, with no exit, its GitHub route answering the closed gate's 503 to the events that
// record checks while it publishes a pull request and the Slack route serves, the reason logged at
// ERROR and named by /healthz, which answers 200 degraded. So the row's settings can make no store
// anywhere: a listener only reads them. Each row plants one fault on a real NATS server, one setting
// at a time, from the row's own reduced copies and byte limit, which are capacity and do not decide
// readiness: the bucket the topology service makes from the row in topology.Declared(), with only
// those reduced (provisionCIEvidence), is ready, and its route takes check events and its revision
// loop sends as ENVOY_CI_REVISIONS says. A backing stream of another name and a bucket of no copy
// cannot be made, since the lookup names the stream and NATS stores at least one copy, so those two
// rows hand the comparison the ready bucket's configuration with that one difference.
func TestEvidenceStorageMustExistBeforeWebhookReadiness(t *testing.T) {
	t.Parallel()
	healthy := healthyListenerDeps(t, "listener-ci-evidence-readiness")
	if code, health := ciEvidenceHealth(t, healthy, &ciWebhookStore{}); code != http.StatusOK || health.Status != listenerwire.HealthHealthy {
		t.Fatalf("control: /healthz over the rig with no CI evidence refusal: %d %+v, want 200 healthy", code, health)
	}

	t.Run("an absent bucket", func(t *testing.T) {
		t.Parallel()
		client := setupPublishTestClient(t)
		start := startCIRoute(t, client, nil)
		requireRouteClosed(t, healthy, start.webhooks, client, start.logs, start.ci, cistore.ErrEvidenceBucketAbsent, "envoy_ci_evidence does not exist")
		if start.ci.revisionLoop() != nil {
			t.Fatal("a revision loop runs over an absent bucket")
		}
		js, err := jetstream.New(client.Conn)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := js.Stream(testwait.Context(t), "KV_"+cievidence.EvidenceBucketName); !errors.Is(err, jetstream.ErrStreamNotFound) {
			t.Fatalf("after the start the account's KV_%s stream answers %v, want none: the listener makes no evidence bucket", cievidence.EvidenceBucketName, err)
		}
	})

	t.Run("a missing grant", func(t *testing.T) {
		t.Parallel()
		listenerSeed, listenerPublic := testnats.User(t)
		adminSeed, adminPublic := testnats.User(t)
		grant := withoutEvidenceAccess(natsgrant.WebhookListener("ci-evidence-grant"))
		_, uri := testnats.StartConfig(t, testnats.GrantedUsersConfig(
			testnats.StaticUser{NKey: listenerPublic, Publish: grant.Publish, Subscribe: grant.Subscribe},
			testnats.StaticUser{NKey: adminPublic, Publish: []string{">"}, Subscribe: []string{">"}},
		), []string{"-js"}, false)
		// The admin makes both of the route's buckets, a hub's provisioning: the evidence bucket
		// ready, and the CI state bucket as the listener's open makes it, so the listener's grant
		// needs to make neither. It owns the notification stream too, which the route publishes on.
		admin, err := testnats.AwaitConnectSeed(t, uri, adminSeed)
		if err != nil {
			t.Fatalf("connect as the admin: %v", err)
		}
		t.Cleanup(admin.Close)
		provisionCIEvidence(t, admin)
		legacy, err := admin.JetStream(testnats.MaxWait(t))
		if err != nil {
			t.Fatal(err)
		}
		if _, err := legacy.CreateKeyValue(&natsgo.KeyValueConfig{Bucket: bus.CIStateBucket, Replicas: 1, Storage: natsgo.FileStorage, TTL: 7 * 24 * time.Hour}); err != nil {
			t.Fatalf("the admin makes the CI state bucket: %v", err)
		}
		setupPublishTestClientOn(t, uri, bus.WithEnvironment(testnats.SeedOnly(adminSeed)))
		client, err := bus.Connect([]string{uri}, bus.WithEnvironment(testnats.SeedOnly(listenerSeed)), answeredRequests(t))
		if err != nil {
			t.Fatalf("connect as the webhook listener's user: %v", err)
		}
		t.Cleanup(func() { bustest.Close(t, client) })
		start := startCIRoute(t, client, nil, bus.WithEnvironment(testnats.SeedOnly(listenerSeed)))
		requireRouteClosed(t, healthy, start.webhooks, client, start.logs, start.ci, cistore.ErrEvidenceBucketRefused, "$JS.API.STREAM.INFO.KV_envoy_ci_evidence")
	})

	for _, row := range []struct {
		name string
		// edit plants the difference in the bucket's row before the bucket is made; update plants
		// it in its stream once made, for a setting a KV bucket's configuration cannot carry.
		edit   func(*jetstream.KeyValueConfig)
		update func(*jetstream.StreamConfig)
		words  string
	}{
		{name: "other subjects", update: func(c *jetstream.StreamConfig) { c.Subjects = []string{"$KV.envoy_ci_evidence.head.>"} },
			words: "subjects [$KV.envoy_ci_evidence.head.>], want [$KV.envoy_ci_evidence.>]"},
		{name: "memory storage", edit: func(c *jetstream.KeyValueConfig) { c.Storage = jetstream.MemoryStorage },
			words: "storage Memory, want File"},
		{name: "a history of two", edit: func(c *jetstream.KeyValueConfig) { c.History = 2 },
			words: "history 2, want 1"},
		{name: "a MaxAge of seven days", edit: func(c *jetstream.KeyValueConfig) { c.TTL = 7 * 24 * time.Hour },
			words: "MaxAge 168h0m0s, want 192h0m0s"},
		{name: "a subject-delete-marker TTL", edit: func(c *jetstream.KeyValueConfig) { c.LimitMarkerTTL = time.Hour },
			words: "subject-delete-marker TTL 1h0m0s, want 0s"},
		{name: "discard old", update: func(c *jetstream.StreamConfig) { c.Discard = jetstream.DiscardOld },
			words: "discard policy DiscardOld, want DiscardNew"},
		{name: "a stored-value bound of 1 MiB", edit: func(c *jetstream.KeyValueConfig) { c.MaxValueSize = 1 << 20 },
			words: "stored-value bound 1048576, want 983040"},
		{name: "a byte limit that is not finite", edit: func(c *jetstream.KeyValueConfig) { c.MaxBytes = -1 },
			words: "byte limit -1, want a finite limit above 0"},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			client := setupPublishTestClient(t)
			js, err := jetstream.New(client.Conn)
			if err != nil {
				t.Fatal(err)
			}
			config := testEvidenceBucketConfig()
			if row.edit != nil {
				row.edit(&config)
			}
			kv, err := js.CreateKeyValue(testwait.Context(t), config)
			if err != nil {
				t.Fatalf("make the evidence bucket with %s: %v", row.name, err)
			}
			if row.update != nil {
				status, err := kv.Status(testwait.Context(t))
				if err != nil {
					t.Fatal(err)
				}
				stream := status.(*jetstream.KeyValueBucketStatus).StreamInfo().Config
				row.update(&stream)
				if _, err := js.UpdateStream(testwait.Context(t), stream); err != nil {
					t.Fatalf("plant %s in the evidence bucket's stream: %v", row.name, err)
				}
			}
			start := startCIRoute(t, client, nil)
			requireRouteClosed(t, healthy, start.webhooks, client, start.logs, start.ci, cistore.ErrEvidenceBucketDiffers, row.words)
			if start.ci.revisionLoop() != nil {
				t.Fatalf("a revision loop runs over a bucket with %s", row.name)
			}
		})
	}

	for _, row := range []struct {
		name  string
		plant func(*jetstream.StreamConfig)
		words string
	}{
		{name: "another backing stream", plant: func(c *jetstream.StreamConfig) { c.Name = "KV_" + bus.CIStateBucket },
			words: "backing stream KV_envoy_ci_state, want KV_envoy_ci_evidence"},
		{name: "zero copies", plant: func(c *jetstream.StreamConfig) { c.Replicas = 0 },
			words: "copies 0, want at least 1"},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			client := setupPublishTestClient(t)
			provisionCIEvidence(t, client.Conn)
			js, err := jetstream.New(client.Conn)
			if err != nil {
				t.Fatal(err)
			}
			stream, err := js.Stream(testwait.Context(t), "KV_"+cievidence.EvidenceBucketName)
			if err != nil {
				t.Fatal(err)
			}
			config := stream.CachedInfo().Config
			if err := cistore.EvidenceBucketReady(config); err != nil {
				t.Fatalf("control: the provisioned bucket is refused: %v", err)
			}
			row.plant(&config)
			ci := &ciWebhookStore{refused: cistore.EvidenceBucketReady(config)}
			requireRouteClosed(t, healthy, ciRouteWebhooks(ci, client, logging.New("test")), client, nil, ci, cistore.ErrEvidenceBucketDiffers, row.words)
		})
	}

	t.Run("a bad ENVOY_CI_REVISIONS", func(t *testing.T) {
		t.Parallel()
		client := setupPublishTestClient(t)
		provisionCIEvidence(t, client.Conn)
		_, err := openCIWebhookStore(testwait.Context(t), client, logging.New("test"), func(name string) string {
			if name == cistore.CIRevisionsEnv {
				return "yes"
			}
			return ""
		}, "", 1, new(atomic.Pointer[cistore.RevisionLoop]), []string{client.Conn.ConnectedUrl()})
		if err == nil || !strings.Contains(err.Error(), `ENVOY_CI_REVISIONS="yes"`) {
			t.Fatalf("the start with ENVOY_CI_REVISIONS=yes answered %v, want its refusal naming the variable", err)
		}
	})

	t.Run("a bucket of the row with its copies and byte limit reduced", func(t *testing.T) {
		t.Parallel()
		client := setupPublishTestClient(t)
		provisionCIEvidence(t, client.Conn)
		start := startCIRoute(t, client, map[string]string{cistore.CIRevisionsEnv: "on"})
		if err := start.ci.refusal(); err != nil {
			t.Fatalf("the start refused the ready bucket: %v\n%s", err, start.logs.String())
		}
		if lines := start.logs.Lines(ciEvidenceNotReadyLine); lines != "" {
			t.Fatalf("the start logged the route closed over a ready bucket: %v", lines)
		}
		if lines := start.logs.Lines(`"msg":"ci revisions setting"`); strings.Count(lines, "\n") != 1 || !strings.Contains(lines, `"value":"on"`) {
			t.Fatalf("the start logged %v, want one ci revisions setting line with the value on", lines)
		}
		for _, event := range append([]string{"ping"}, githubRecordingEvents...) {
			if code, answer := post(t, start.webhooks, "/webhook/github", event); code != http.StatusUnauthorized {
				t.Fatalf("POST /webhook/github of an unsigned %s over a ready bucket: %d %q, want the open route's 401 for its signature", event, code, answer)
			}
		}
		if code, health := ciEvidenceHealth(t, healthy, start.ci); code != http.StatusOK || health.Status != listenerwire.HealthHealthy || health.Error != "" {
			t.Fatalf("/healthz over a ready bucket: %d %+v, want 200 healthy", code, health)
		}
		if start.ci.revisionLoop() == nil || start.loops.Load() != start.ci.revisionLoop() {
			t.Fatalf("the revision loop over the ready bucket is %p and the start published %p for the legacy guard gauges, want one loop, published", start.ci.revisionLoop(), start.loops.Load())
		}
		// The loop sends, as the setting says: it recorded the setting on, and it holds the lease
		// only a sending loop takes.
		js, err := jetstream.New(client.Conn)
		if err != nil {
			t.Fatal(err)
		}
		kv, err := js.KeyValue(testwait.Context(t), cievidence.EvidenceBucketName)
		if err != nil {
			t.Fatal(err)
		}
		testwait.Until(t, "the revision loop to hold its lease and the publishing state to read on", func() (string, bool) {
			publishing, err := kv.Get(testwait.Context(t), "ci.publishing")
			if err != nil {
				return "read ci.publishing: " + err.Error(), false
			}
			if !strings.Contains(string(publishing.Value()), `"setting":"on"`) {
				return "ci.publishing holds " + string(publishing.Value()), false
			}
			if _, err := kv.Get(testwait.Context(t), "ci.loop"); err != nil {
				return "read ci.loop: " + err.Error(), false
			}
			return "", true
		})
	})
}

// recordedEvents is a webhook.CIRecorder that keeps nothing and counts the records it is asked for.
type recordedEvents struct{ records atomic.Int64 }

func (r *recordedEvents) Record(context.Context, contracts.CIObservation) error {
	r.records.Add(1)
	return nil
}

func (r *recordedEvents) RecordSuite(context.Context, contracts.CIObservation) error {
	r.records.Add(1)
	return nil
}

func (r *recordedEvents) RecordStatus(context.Context, contracts.StatusObservation) error {
	r.records.Add(1)
	return nil
}

// acceptedPublishes is a webhook.Publisher that takes every envelope and stores none.
type acceptedPublishes struct{}

func (acceptedPublishes) PublishEachWithin(context.Context, contracts.Envelope, func(string, bool, bool)) error {
	return nil
}

// The deliveries the closed GitHub route refuses while the CI evidence bucket is not ready
// (githubDeliveryRecordsChecks) are exactly the deliveries the route records checks of. Each event
// below, every one the route's handler names (webhook.GitHubHandler, contracts.GithubEnvelopes) and
// some it does not, is delivered signed to the GitHub route as webhookRoutes builds it, serving the
// App routeApp, through that App's webhook, through a repository's webhook whose id is the App's,
// and through another App's webhook, with one body that carries, under the event's own key and at
// its top level, every field any of them records from: a completed run of GitHub Actions of
// acme/widgets#7, its suite, its workflow run and a commit status. The open route asks its recorder
// for a record of a delivery exactly where the closed route answers it 503 "service starting" and
// asks none: a gate that missed one, such as a status of the App's webhook, would let it record
// without the evidence bucket, and one that refused another would hold back a delivery that records
// nothing, such as a status another webhook delivered.
func TestTheClosedGitHubRouteRefusesTheEventsItRecordsChecksOf(t *testing.T) {
	t.Parallel()
	const routeApp = "901"
	hooks := webhookRoutes(&webhook.WebhookConfig{GitHub: &webhook.GitHubWebhook{Secret: webhookSecret, MentionTrigger: "@legion", MergeWindowAppID: routeApp}, BodyBudget: webhook.DefaultBodyBudget}, nil)
	if len(hooks) != 1 || !hooks[0].recordsChecks {
		t.Fatalf("the GitHub configuration built the routes %+v, want the one GitHub route, recording checks", hooks)
	}
	closed := (&ciWebhookStore{refused: cistore.ErrEvidenceBucketAbsent, app: routeApp}).routes(hooks, logging.New("test"))
	events := append(slices.Clone(githubRecordingEvents), githubPublishingEvents...)
	events = append(events, "workflow_job", "merge_group", "pull_request_review", "pull_request_review_comment", "issues", "sub_issues", "repository", "release", "create", "delete")
	for _, event := range events {
		object := map[string]any{
			"id": 4242, "number": 7, "name": "build", "head_sha": lateEvidenceSHA, "status": "completed", "conclusion": "success",
			"started_at": "2026-12-15T10:00:00Z", "completed_at": "2026-12-15T10:01:00Z", "updated_at": "2026-12-15T10:01:00Z",
			"html_url": "https://github.com/acme/widgets/runs/4242", "app": map[string]any{"id": 15368, "slug": "github-actions"},
			"check_suite": map[string]any{"id": 420, "head_branch": "feature"}, "check_suite_id": 420, "event": "pull_request",
			"pull_requests": []any{map[string]any{"number": 7}},
		}
		body, err := json.Marshal(map[string]any{
			"action": "completed", "number": 7, "sha": lateEvidenceSHA, "state": "success", "context": "build", "id": 4243,
			"repository": map[string]any{"name": "widgets", "owner": map[string]any{"login": "acme"}, "full_name": "acme/widgets"},
			"sender":     map[string]any{"login": "github-actions[bot]", "type": "Bot"},
			event:        object,
		})
		if err != nil {
			t.Fatal(err)
		}
		for _, through := range []struct{ name, targetType, targetID string }{
			{"the App's webhook", "integration", routeApp},
			{"a repository's webhook", "repository", routeApp},
			{"another App's webhook", "integration", "902"},
		} {
			deliver := func(route webhookRoute) (*recordedEvents, *httptest.ResponseRecorder) {
				recorder := &recordedEvents{}
				answer := httptest.NewRecorder()
				request := githubDelivery(event, "every-event-"+event, string(body)).WithContext(testwait.Context(t))
				request.Header.Set("X-GitHub-Hook-Installation-Target-Type", through.targetType)
				request.Header.Set("X-GitHub-Hook-Installation-Target-ID", through.targetID)
				testwait.Returns(t, "the "+event+" delivery to answer", func() { route.handler(acceptedPublishes{}, recorder).ServeHTTP(answer, request) })
				return recorder, answer
			}
			open, answer := deliver(hooks[0])
			refused, refusal := deliver(closed[0])
			refusedHere := refusal.Code == http.StatusServiceUnavailable && strings.Contains(refusal.Body.String(), "service starting") && refused.records.Load() == 0
			if recorded := open.records.Load() > 0; recorded != refusedHere {
				t.Errorf("a %s delivery through %s asked the open route for %d records (answered %d %q), and the closed route answered it %d %q asking %d: want it refused exactly when the open route records checks of it",
					event, through.name, open.records.Load(), answer.Code, answer.Body.String(), refusal.Code, refusal.Body.String(), refused.records.Load())
			}
		}
	}
}

// A listener whose start found its CI evidence bucket not ready looks at it again
// (ciWebhookStore.recheck) until a look finds it ready. Started over no bucket, it logs its ERROR
// line naming the absent bucket once, and two more looks at the absent bucket log nothing more. A
// bucket made with a history of two is a new reason: the next look logs it once, and the route
// still refuses the events that record checks while it publishes the rest (requireRouteClosed).
// Once the bucket is made from its row, the next look finds it ready: it logs the ready line once at
// INFO and no ERROR, opens a CI store over the bucket in place of the one the start opened, whose
// watch of the CI state bucket it ends, so that bucket's stream keeps one consumer; it starts the
// revision loop and publishes it for the legacy guard gauges, hands the new store to the start of
// the CI summary loop (whenReady), and /healthz answers healthy. The route then takes a check run's
// delivery and records it through the new store into the evidence bucket. A later look finds
// nothing to do.
func TestAListenerLooksAtItsEvidenceBucketAgainUntilItIsReady(t *testing.T) {
	t.Parallel()
	healthy := healthyListenerDeps(t, "listener-ci-evidence-recheck")
	client := setupPublishTestClient(t)
	js, err := jetstream.New(client.Conn)
	if err != nil {
		t.Fatal(err)
	}
	start := startCIRoute(t, client, nil)
	original := start.ci.ciStore()
	var summarized atomic.Pointer[cistore.Store]
	start.ci.whenReady(testwait.Context(t), func(store *cistore.Store) { summarized.Store(store) })
	notReady := func() int { return strings.Count(start.logs.Lines(ciEvidenceNotReadyLine), "\n") }
	look := func(want bool) {
		t.Helper()
		if ready := start.ci.recheck(testwait.Context(t)); ready != want {
			t.Fatalf("a look at the CI evidence bucket answered ready %t, want %t (refusal %v):\n%s", ready, want, start.ci.refusal(), start.logs.String())
		}
	}

	requireRouteClosed(t, healthy, start.webhooks, client, start.logs, start.ci, cistore.ErrEvidenceBucketAbsent, "envoy_ci_evidence does not exist")
	look(false)
	look(false)
	if lines := notReady(); lines != 1 {
		t.Fatalf("the start and two looks at an absent bucket logged %d ERROR lines %q, want one, since the reason did not change:\n%s", lines, ciEvidenceNotReadyLine, start.logs.String())
	}

	differing := testEvidenceBucketConfig()
	differing.History = 2
	if _, err := js.CreateKeyValue(testwait.Context(t), differing); err != nil {
		t.Fatalf("make the evidence bucket with a history of two: %v", err)
	}
	look(false)
	look(false)
	requireRouteClosed(t, healthy, start.webhooks, client, start.logs, start.ci, cistore.ErrEvidenceBucketDiffers, "history 2, want 1")
	if lines := notReady(); lines != 2 {
		t.Fatalf("after the bucket was made with a history of two, the looks logged %d ERROR lines %q in all, want two, one for each reason:\n%s", lines, ciEvidenceNotReadyLine, start.logs.String())
	}
	if summarized.Load() != nil {
		t.Fatal("the CI summary loop was started over a bucket that is not ready")
	}

	deleteEvidenceBucket(t, client)
	provisionCIEvidence(t, client.Conn)
	look(true)
	if lines := notReady(); lines != 2 {
		t.Fatalf("the look that found the bucket ready logged an ERROR %q: %d in all, want two:\n%s", ciEvidenceNotReadyLine, lines, start.logs.String())
	}
	if lines := start.logs.Lines(ciEvidenceReadyLine); strings.Count(lines, "\n") != 1 || !strings.Contains(lines, `"level":"INFO"`) {
		t.Fatalf("the look that found the bucket ready logged %q, want one INFO line %q", lines, ciEvidenceReadyLine)
	}
	replacement := start.ci.ciStore()
	if replacement == original {
		t.Fatal("the look that found the bucket ready kept the store the start opened without it")
	}
	if start.ci.revisionLoop() == nil || start.loops.Load() != start.ci.revisionLoop() {
		t.Fatalf("the revision loop over the bucket is %p and the look published %p for the legacy guard gauges, want one loop, published", start.ci.revisionLoop(), start.loops.Load())
	}
	testwait.Until(t, "the CI summary loop's start to be handed the store opened over the bucket", func() (*cistore.Store, bool) {
		return summarized.Load(), summarized.Load() == replacement
	})
	testwait.Until(t, "the CI state bucket's stream to keep the one consumer of the store opened over the evidence bucket", func() ([]string, bool) {
		var consumers []string
		for name := range client.JS().ConsumerNames("KV_" + bus.CIStateBucket) {
			consumers = append(consumers, name)
		}
		return consumers, len(consumers) == 1
	})
	if code, health := ciEvidenceHealth(t, healthy, start.ci); code != http.StatusOK || health.Status != listenerwire.HealthHealthy || health.Error != "" {
		t.Fatalf("/healthz once the bucket is ready: %d %+v, want 200 healthy", code, health)
	}

	recorder := httptest.NewRecorder()
	request := githubDelivery("check_run", "ci-evidence-recheck-recorded", lateEvidenceCheckRun).WithContext(testwait.Context(t))
	testwait.Returns(t, "the check run's delivery to answer", func() { start.webhooks.ServeHTTP(recorder, request) })
	if recorder.Code != http.StatusOK {
		t.Fatalf("a check run's delivery once the bucket is ready: %d %q, want 200", recorder.Code, recorder.Body.String())
	}
	evidence, err := js.KeyValue(testwait.Context(t), cievidence.EvidenceBucketName)
	if err != nil {
		t.Fatal(err)
	}
	keys, err := evidence.ListKeys(testwait.Context(t))
	if err != nil {
		t.Fatal(err)
	}
	var heads []string
	for key := range keys.Keys() {
		if strings.Contains(key, lateEvidenceSHA) {
			heads = append(heads, key)
		}
	}
	if len(heads) == 0 {
		t.Fatalf("the check run of %s the route answered 200 left no key of its head in the evidence bucket: the route recorded it through a store without the bucket", lateEvidenceSHA)
	}
	look(true)
	if replaced := start.ci.ciStore(); replaced != replacement {
		t.Fatal("a look after the bucket was found ready opened another store")
	}
}

// A look that opens a CI store over the evidence bucket while the main connection is lost tells the
// new store of the loss. The bus's disconnect hook tells the listener's CI cache
// (ciStoreCache.Disconnected), which reaches only the store the look is about to replace, so
// without this the new store would serve a copy that stopped following the CI state bucket and no
// self-health check would see it. The loss is planted between the look's open and its swap
// (ciWebhookStore.swapping), once the new store's first scan has completed and it follows its
// bucket, so a scan that began after the loss cannot make the copy current again. After the look
// the new store needs a read, which the reconnect's rewatch or the self-health rebuild makes. Before
// the loss it needed none.
func TestALookThatOpensAStoreAcrossALostConnectionTellsTheNewStore(t *testing.T) {
	t.Parallel()
	client := setupPublishTestClient(t)
	start := startCIRoute(t, client, nil)
	original := start.ci.ciStore()
	provisionCIEvidence(t, client.Conn)
	var opened *cistore.Store
	start.ci.swapping = func(store *cistore.Store) {
		opened = store
		if err := store.WaitForCacheReady(testwait.Context(t)); err != nil {
			t.Fatalf("the store the look opened did not complete its first scan: %v", err)
		}
		if store.NeedsRead() {
			t.Fatal("the store the look opened needs a read before any loss of the connection")
		}
		start.ci.cache().Disconnected()
	}
	if !start.ci.recheck(testwait.Context(t)) {
		t.Fatalf("the look over the bucket made from its row was refused: %v\n%s", start.ci.refusal(), start.logs.String())
	}
	replacement := start.ci.ciStore()
	if replacement == original || replacement != opened {
		t.Fatal("the look that found the bucket ready did not put the store it opened in place of the start's")
	}
	if !replacement.NeedsRead() {
		t.Fatal("the connection was lost while the look opened its store, and that store needs no read: it was not told of the loss")
	}
}

// withoutEvidenceAccess is grant with each entry that reaches the CI evidence bucket taken out: a
// call or subject naming envoy_ci_evidence or its stream, and the fold's reply prefix. The missing
// grant is planted here, so the case keeps refusing the lookup once the grant itself holds them.
func withoutEvidenceAccess(grant natsgrant.Permissions) natsgrant.Permissions {
	evidence := func(entry string) bool {
		return strings.Contains(entry, cievidence.EvidenceBucketName) || strings.HasPrefix(entry, natsgrant.ListenerCIEvidenceInbox)
	}
	grant.Publish = slices.DeleteFunc(slices.Clone(grant.Publish), evidence)
	grant.Subscribe = slices.DeleteFunc(slices.Clone(grant.Subscribe), evidence)
	return grant
}

// retainedFailureSHA is the head of acme/widgets#7 that seedRetainedFailureUnderALegacyPass leaves;
// its settlements go to ciChecksSubject.
const retainedFailureSHA = "0123456789abcdef0123456789abcdef01234567"

// seedRetainedFailureUnderALegacyPass leaves on admin's server, over the CI evidence bucket the
// caller provisioned, a head of acme/widgets#7 whose checks would settle and whose evidence fails:
// its lint check ran under two Apps, App 1's run failing and App 2's passing. A store of this build
// records both (Store.Record), so the evidence keeps App 1's failure beside App 2's pass; then a
// writer of the release before writes the pull request's record last, as such a writer does, with
// only the primary run, App 2's pass, no Ext and schema 1, its last event a minute old, so that a
// summary loop holding the record settles it at its next pass. Read alone that record passes; read
// with the evidence the head fails. It returns the CI bucket, the record's key and the revision of
// that last write.
func seedRetainedFailureUnderALegacyPass(t *testing.T, admin *bus.Client) (natsgo.KeyValue, string, uint64) {
	t.Helper()
	ctx := testwait.Context(t)
	evidence, err := cistore.OpenEvidenceBucket(ctx, admin.Conn, admin.JS())
	if err != nil {
		t.Fatalf("open the CI evidence bucket: %v", err)
	}
	store, err := cistore.Open(ctx, admin.Conn, logging.New("test"), cistore.WithReplicas(1), cistore.WithEvidenceBucket(evidence))
	if err != nil {
		t.Fatalf("open the CI store: %v", err)
	}
	defer store.EndWatch(ctx)
	for _, run := range []struct {
		id              uint64
		app, conclusion string
	}{{100, "1", "failure"}, {200, "2", "success"}} {
		if err := store.Record(ctx, contracts.CIObservation{
			Owner: "acme", Repo: "widgets", Number: "7", SHA: retainedFailureSHA, CheckName: "lint", CheckRunID: run.id,
			AppID: run.app, AppSlug: "app" + run.app, CheckSuiteID: "9001", WorkflowEvent: "pull_request",
			Status: "completed", Conclusion: run.conclusion, URL: fmt.Sprintf("https://github.com/acme/widgets/runs/%d", run.id),
			StartedAt: "2026-12-01T09:51:00Z", CompletedAt: "2026-12-01T09:56:00Z", ObservedAt: "2026-12-01T09:56:00Z",
		}); err != nil {
			t.Fatalf("record App %s's lint run: %v", run.app, err)
		}
	}
	kv, err := admin.JS().KeyValue(bus.CIStateBucket)
	if err != nil {
		t.Fatalf("bind the CI bucket: %v", err)
	}
	key := cistore.Key("acme", "widgets", "7", retainedFailureSHA)
	entry, err := kv.Get(key)
	if err != nil {
		t.Fatalf("read the head's CI record: %v", err)
	}
	var record cistore.State
	if err := json.Unmarshal(entry.Value(), &record); err != nil {
		t.Fatalf("decode the head's CI record: %v", err)
	}
	if record.Ext == nil || len(record.Ext.OtherRuns) != 1 || cistore.SummaryOf(record).Failed.Count != 1 {
		t.Fatalf("this build's record of the head does not keep App 1's failure beside App 2's pass: %s", entry.Value())
	}
	record.Ext, record.Schema, record.LastEventAt = nil, 1, time.Now().Add(-time.Minute).UnixMilli()
	if summary := cistore.SummaryOf(record); summary.Passed.Count != 1 || summary.Failed.Count != 0 {
		t.Fatalf("the older writer's record of the head reads %d passed and %d failed alone, want one pass and no failure", summary.Passed.Count, summary.Failed.Count)
	}
	legacy, err := json.Marshal(record)
	if err != nil {
		t.Fatal(err)
	}
	revision, err := kv.Update(key, legacy, entry.Revision())
	if err != nil {
		t.Fatalf("write the older writer's record of the head: %v", err)
	}
	return kv, key, revision
}

// ciSettlementServer starts a NATS server of the test's own for a listener started as machineID,
// provisioned with every bucket a listener copies (provisionListenerServer), and answers an admin
// client on it that holds every permission, owns the notification stream and makes buckets
// (bustest.Fixture). With grant the listener's user is held to natsgrant.WebhookListener less the
// evidence bucket's entries (withoutEvidenceAccess), and env carries that user's seed; without it
// every client connects with no credential and env is empty.
func ciSettlementServer(t *testing.T, machineID string, grant bool) (admin *bus.Client, uri string, env []string) {
	t.Helper()
	if !grant {
		admin = setupTestNATS(t)
		uri = admin.Conn.ConnectedUrl()
		provisionListenerServer(t, uri, nil)
		return admin, uri, nil
	}
	listenerSeed, listenerPublic := testnats.User(t)
	adminSeed, adminPublic := testnats.User(t)
	permissions := withoutEvidenceAccess(natsgrant.WebhookListener(machineID))
	_, uri = testnats.StartConfig(t, testnats.GrantedUsersConfig(
		testnats.StaticUser{NKey: listenerPublic, Publish: permissions.Publish, Subscribe: permissions.Subscribe},
		testnats.StaticUser{NKey: adminPublic, Publish: []string{">"}, Subscribe: []string{">"}},
	), []string{"-js"}, false)
	ready, err := testnats.AwaitConnectSeed(t, uri, adminSeed)
	if err != nil {
		t.Fatalf("connect as the admin: %v", err)
	}
	ready.Close()
	admin, err = bus.ConnectOwningStream([]string{uri}, bus.WithReplicas(1), bus.WithEnvironment(testnats.SeedOnly(adminSeed)))
	if err != nil {
		t.Fatalf("connect the admin's bus client: %v", err)
	}
	t.Cleanup(func() { bustest.Close(t, admin) })
	bustest.Fixture(admin.Conn)
	provisionListenerServer(t, uri, []string{bus.NkeySeedEnvVar + "=" + adminSeed})
	return admin, uri, []string{bus.NkeySeedEnvVar + "=" + listenerSeed}
}

// deleteEvidenceBucket takes the CI evidence bucket off admin's server, which then holds none, as a
// server never provisioned with it.
func deleteEvidenceBucket(t *testing.T, admin *bus.Client) {
	t.Helper()
	js, err := jetstream.New(admin.Conn)
	if err != nil {
		t.Fatal(err)
	}
	if err := js.DeleteKeyValue(testwait.Context(t), cievidence.EvidenceBucketName); err != nil {
		t.Fatalf("delete the CI evidence bucket: %v", err)
	}
}

// shortenEvidenceMaxAge takes an hour off the MaxAge of the CI evidence bucket's stream on admin's
// server, one of the settings its row decides (cistore.EvidenceBucketReady).
func shortenEvidenceMaxAge(t *testing.T, admin *bus.Client) {
	t.Helper()
	js, err := jetstream.New(admin.Conn)
	if err != nil {
		t.Fatal(err)
	}
	stream, err := js.Stream(testwait.Context(t), "KV_"+cievidence.EvidenceBucketName)
	if err != nil {
		t.Fatalf("read the CI evidence bucket's stream: %v", err)
	}
	config := stream.CachedInfo().Config
	config.MaxAge -= time.Hour
	if _, err := js.UpdateStream(testwait.Context(t), config); err != nil {
		t.Fatalf("shorten the CI evidence bucket's MaxAge: %v", err)
	}
}

// The subscription is in place on the server before subscribeSettlements returns, so a listener
// started after it cannot publish a settlement past it.
func subscribeSettlements(t *testing.T, conn *natsgo.Conn) <-chan string {
	t.Helper()
	settlements := make(chan string, 16)
	subscription, err := conn.Subscribe(ciChecksSubject, func(msg *natsgo.Msg) {
		select {
		case settlements <- string(msg.Data):
		default:
		}
	})
	if err != nil {
		t.Fatalf("subscribe to %s: %v", ciChecksSubject, err)
	}
	t.Cleanup(func() { _ = subscription.Unsubscribe() })
	if err := conn.FlushWithContext(testwait.Context(t)); err != nil {
		t.Fatalf("flush the subscription to %s: %v", ciChecksSubject, err)
	}
	return settlements
}

func awaitCIEvidenceDegraded(t *testing.T, listener *listenerProcess, words string) {
	t.Helper()
	url := "http://127.0.0.1:" + strconv.Itoa(listener.port) + "/healthz"
	testwait.Until(t, "/healthz to answer degraded naming the CI evidence bucket and "+words, func() (string, bool) {
		status, answer := do(t, mustRequest(t, http.MethodGet, url))
		var health listenerwire.Health
		if err := json.Unmarshal([]byte(answer), &health); err != nil {
			return fmt.Sprintf("%d %s", status, answer), false
		}
		return fmt.Sprintf("%d %s", status, answer), status == http.StatusOK && health.Status == listenerwire.HealthDegraded &&
			strings.Contains(health.Error, "CI evidence bucket") && strings.Contains(health.Error, words)
	})
}

// A listener whose CI evidence bucket is not ready publishes no CI settlement: it runs no summary
// loop, so its CI store, which holds no evidence, settles no head from the pull request's record
// alone. The head seedRetainedFailureUnderALegacyPass leaves is why: its record, which the release
// before wrote last, passes, while the evidence holds another App's failure. Each reason the start
// refuses the bucket for (openCIWebhookStore), an absent bucket, a lookup the listener's grant
// refuses and a bucket that differs from its row (its MaxAge an hour short), is planted on a real
// NATS server under a built listener of the GitHub webhook route whose summary loop ticks every
// 10 ms (promptListenerBinary). That listener names the reason on /healthz, passes the point of its
// start where the loop would start (Phase 6b2, then its legacy-subjects line), warms its CI cache
// with the record, and then publishes nothing on the head's checks topic and leaves the record as
// the older writer wrote it. The ready bucket is the positive control: the same head under the same
// build settles, failed, as the evidence says.
func TestAListenerWhoseEvidenceBucketIsNotReadyPublishesNoSettlement(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name, machine string
		// grant holds the listener's user to its grant less the evidence bucket's entries.
		grant bool
		// plant makes the provisioned bucket not ready once the head is seeded.
		plant func(t *testing.T, admin *bus.Client)
		// words name the refusal the start reports; empty for the ready bucket.
		words string
	}{
		{name: "a ready bucket", machine: "ci-settles-ready"},
		{name: "an absent bucket", machine: "ci-unready-absent", plant: deleteEvidenceBucket, words: "envoy_ci_evidence does not exist"},
		{name: "a missing grant", machine: "ci-unready-grant", grant: true, words: "$JS.API.STREAM.INFO.KV_envoy_ci_evidence"},
		{name: "a MaxAge an hour short", machine: "ci-unready-max-age", plant: shortenEvidenceMaxAge, words: "MaxAge 191h0m0s, want 192h0m0s"},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			admin, uri, env := ciSettlementServer(t, row.machine, row.grant)
			provisionCIEvidence(t, admin.Conn)
			kv, key, seeded := seedRetainedFailureUnderALegacyPass(t, admin)
			if row.plant != nil {
				row.plant(t, admin)
			}
			settlements := subscribeSettlements(t, admin.Conn)
			listener := startListenerProcessAsIs(t, promptListenerBinary(t), uri, row.machine, append(env, githubWebhookEnv...)...)
			t.Cleanup(func() {
				if t.Failed() {
					t.Logf("the listener's output:\n%s", listener.Output.String())
				}
			})

			if row.words == "" {
				listener.waitHealthy(t)
				published := testwait.Receive(t, "the listener over a ready bucket to settle the head on "+ciChecksSubject, settlements)
				var envelope contracts.Envelope
				if err := json.Unmarshal([]byte(published), &envelope); err != nil {
					t.Fatalf("decode the settlement %s: %v", published, err)
				}
				var summary cistore.Summary
				if err := json.Unmarshal([]byte(envelope.Payload), &summary); err != nil {
					t.Fatalf("decode the settlement's summary %s: %v", envelope.Payload, err)
				}
				if summary.Failed.Count != 1 || summary.Passed.Count != 0 {
					t.Fatalf("the listener over a ready bucket settled the head %d passed and %d failed, want App 1's failure the evidence keeps: %s",
						summary.Passed.Count, summary.Failed.Count, envelope.Payload)
				}
				return
			}

			awaitCIEvidenceDegraded(t, listener, row.words)
			listener.WaitForOutput(t, `"msg":"`+legacySubjectsLogLine+`"`, `"msg":"cistore cache warm-up"`)
			if warmUp := listenerJSONRecord(t, listener, "cistore cache warm-up"); warmUp == nil || warmUp["entries"] == float64(0) {
				t.Fatalf("the listener's CI cache warmed up as %v, want it holding the head's record a summary loop would settle", warmUp)
			}
			testwait.Quiet(t, "a settlement on "+ciChecksSubject, settlements, 5*time.Second,
				"a listener that runs no summary loop leaves no state to wait on, and none of its later actions is ordered after a pass that never comes; a loop of this build passes every 10 ms and settles a due record at its first pass once its cache holds it")
			if message, settled := ciSettlement(t, admin); settled {
				t.Fatalf("a listener whose CI evidence bucket is not ready (%s) stored a settlement on %s: %s", row.words, ciChecksSubject, message.Data)
			}
			entry, err := kv.Get(key)
			if err != nil {
				t.Fatalf("read the head's CI record: %v", err)
			}
			if entry.Revision() != seeded {
				t.Fatalf("the head's CI record is at revision %d, want %d as the older writer left it: a listener whose CI evidence bucket is not ready (%s) wrote it: %s",
					entry.Revision(), seeded, row.words, entry.Value())
			}
		})
	}
}

// lateEvidenceSHA is the head of acme/widgets#7 lateEvidenceCheckRun reports, whose settlement goes
// to ciChecksSubject.
const lateEvidenceSHA = "89abcdef0123456789abcdef0123456789abcdef"

// lateEvidenceCheckRun is the body of GitHub Actions' check run build of acme/widgets#7 at
// lateEvidenceSHA, completed with success: a delivery the GitHub route records in the CI store.
const lateEvidenceCheckRun = `{"action":"completed",` +
	`"check_run":{"id":4242,"name":"build","head_sha":"` + lateEvidenceSHA + `","status":"completed","conclusion":"success",` +
	`"started_at":"2026-12-15T10:00:00Z","completed_at":"2026-12-15T10:01:00Z","html_url":"https://github.com/acme/widgets/runs/4242",` +
	`"app":{"id":15368,"slug":"github-actions"},"check_suite":{"id":420,"head_branch":"feature"},"pull_requests":[{"number":7}]},` +
	`"repository":{"name":"widgets","owner":{"login":"acme"},"full_name":"acme/widgets"},` +
	`"sender":{"login":"github-actions[bot]","type":"Bot"}}`

// deliverToListener posts one GitHub delivery of event, signed with secret, to listener's
// /webhook/github route, and answers its status and body.
func deliverToListener(t *testing.T, listener *listenerProcess, secret, event, delivery, body string) (int, string) {
	t.Helper()
	request, err := http.NewRequest(http.MethodPost, "http://127.0.0.1:"+strconv.Itoa(listener.port)+"/webhook/github", strings.NewReader(body))
	if err != nil {
		t.Fatalf("build the %s delivery %s: %v", event, delivery, err)
	}
	request.Header.Set("X-GitHub-Delivery", delivery)
	request.Header.Set("X-GitHub-Event", event)
	request.Header.Set("X-Hub-Signature-256", "sha256="+hmacHex(secret, body))
	return do(t, request)
}

// A listener whose CI evidence bucket was absent at its start takes the bucket up once it is made,
// with no restart. Before it is made, the built listener of the GitHub webhook route answers
// /healthz degraded naming the absent bucket and a check run's delivery 503. Once the bucket is made
// from its row (provisionCIEvidence), the same process, which looks at the bucket every 100 ms in a
// test build, turns /healthz healthy, logs its ready line, having logged its ERROR line for the
// absent bucket once however many looks found it so, answers the same check run 200, and its CI
// summary loop publishes the head's settlement on its checks topic, passed as the run says: the
// route records checks, and the loop runs, over the bucket made after the start. A listener that
// exits on the way fails waitHealthy at once, and the process is still running at the end. The
// control is a listener that never looks at the bucket again: its /healthz stays degraded.
func TestAListenerTakesUpAnEvidenceBucketMadeAfterItsStart(t *testing.T) {
	t.Parallel()
	const (
		machine = "ci-evidence-made-late"
		secret  = "ci-evidence-made-late-secret"
	)
	admin, uri, env := ciSettlementServer(t, machine, false)
	settlements := subscribeSettlements(t, admin.Conn)
	listener := startListenerProcessAsIs(t, promptListenerBinary(t), uri, machine, append(env,
		"ENVOY_WEBHOOKS=github", "ENVOY_GITHUB_WEBHOOK_SECRET="+secret, "ENVOY_REVIEWER_APP_ID=1", "ENVOY_CI_DEBOUNCE=10ms")...)
	t.Cleanup(func() {
		if t.Failed() {
			t.Logf("the listener's output:\n%s", listener.Output.String())
		}
	})

	awaitCIEvidenceDegraded(t, listener, "envoy_ci_evidence does not exist")
	if code, answer := deliverToListener(t, listener, secret, "check_run", "ci-evidence-made-late-refused", lateEvidenceCheckRun); code != http.StatusServiceUnavailable || !strings.Contains(answer, "service starting") {
		t.Fatalf("a check run's delivery before the CI evidence bucket is made: %d %q, want 503 service starting", code, answer)
	}

	provisionCIEvidence(t, admin.Conn)
	listener.waitHealthy(t)
	listener.WaitForOutput(t, `"msg":"`+ciEvidenceReadyLine+`"`)
	if lines := strings.Count(listener.Output.String(), `"msg":"`+ciEvidenceNotReadyLine+`"`); lines != 1 {
		t.Fatalf("the listener logged %d ERROR lines %q while the bucket was absent, want one, since each look found the same reason", lines, ciEvidenceNotReadyLine)
	}
	if code, answer := deliverToListener(t, listener, secret, "check_run", "ci-evidence-made-late-recorded", lateEvidenceCheckRun); code != http.StatusOK {
		t.Fatalf("a check run's delivery once the CI evidence bucket is made: %d %q, want 200", code, answer)
	}
	published := testwait.Receive(t, "the listener to settle the head on "+ciChecksSubject+" over the bucket made after its start", settlements)
	var envelope contracts.Envelope
	if err := json.Unmarshal([]byte(published), &envelope); err != nil {
		t.Fatalf("decode the settlement %s: %v", published, err)
	}
	var summary cistore.Summary
	if err := json.Unmarshal([]byte(envelope.Payload), &summary); err != nil {
		t.Fatalf("decode the settlement's summary %s: %v", envelope.Payload, err)
	}
	if summary.Passed.Count != 1 || summary.Failed.Count != 0 {
		t.Fatalf("the listener settled the head %d passed and %d failed, want the one passed run it recorded: %s", summary.Passed.Count, summary.Failed.Count, envelope.Payload)
	}
	select {
	case <-listener.Exited:
		t.Fatalf("the listener exited: %s", listener.Cmd.ProcessState)
	default:
	}
}

// The revision loop reads the bucket's existing values through its leader lookups and watch.
// Neither reply may disclose the value to a holder of the default reply inboxes.
func TestTheWebhookEvidenceConnectionUsesItsPrivateReplyPrefix(t *testing.T) {
	t.Parallel()
	client := setupPublishTestClient(t)
	provisionCIEvidence(t, client.Conn)
	streams, err := jetstream.New(client.Conn)
	if err != nil {
		t.Fatal(err)
	}
	kv, err := streams.KeyValue(testwait.Context(t), cievidence.EvidenceBucketName)
	if err != nil {
		t.Fatal(err)
	}
	const secret = "listener-evidence-payload"
	if _, err := kv.Put(testwait.Context(t), "isolation", []byte(secret)); err != nil {
		t.Fatal(err)
	}
	observer := testnats.Connect(t, client.Conn.ConnectedUrl())
	defaultReplies, err := observer.SubscribeSync("_INBOX.>")
	if err != nil {
		t.Fatal(err)
	}
	privateReplies, err := observer.SubscribeSync("_INBOX_envoy._listener_ci_evidence.>")
	if err != nil {
		t.Fatal(err)
	}
	if err := observer.FlushWithContext(testwait.Context(t)); err != nil {
		t.Fatal(err)
	}
	start := startCIRoute(t, client, nil)
	if err := start.ci.refusal(); err != nil {
		t.Fatal(err)
	}
	evidence, err := cistore.OpenEvidenceBucket(testwait.Context(t), start.ci.evidence.Conn, start.ci.evidence.JS())
	if err != nil {
		t.Fatal(err)
	}
	entry, err := evidence.GetFromLeader(testwait.Context(t), "isolation")
	if err != nil || string(entry.Value()) != secret {
		t.Fatalf("the evidence leader read: %v, %v", entry, err)
	}
	leaderSeen, watchSeen := false, false
	payload := func(msg *natsgo.Msg) (leader, watch bool) {
		var response struct {
			Message struct {
				Data []byte `json:"data"`
			} `json:"message"`
		}
		_ = json.Unmarshal(msg.Data, &response)
		return string(response.Message.Data) == secret, string(msg.Data) == secret
	}
	// A watcher sends the raw value; a leader get wraps it as base64 in a JSON message.
	testwait.Until(t, "the evidence watch to deliver its payload on the private prefix", func() (string, bool) {
		if err := observer.FlushWithContext(testwait.Context(t)); err != nil {
			t.Fatal(err)
		}
		for {
			pending, _, err := defaultReplies.Pending()
			if err != nil {
				t.Fatal(err)
			}
			if pending == 0 {
				break
			}
			msg, err := defaultReplies.NextMsgWithContext(testwait.Context(t))
			if err != nil {
				t.Fatal(err)
			}
			if leader, watch := payload(msg); leader || watch {
				t.Fatalf("_INBOX.> received an evidence payload: %q", msg.Data)
			}
		}
		pending, _, err := privateReplies.Pending()
		if err != nil {
			t.Fatal(err)
		}
		for range pending {
			msg, err := privateReplies.NextMsgWithContext(testwait.Context(t))
			if err != nil {
				t.Fatal(err)
			}
			leader, watch := payload(msg)
			leaderSeen, watchSeen = leaderSeen || leader, watchSeen || watch
		}
		return "waiting for the private evidence leader reply and watch delivery", leaderSeen && watchSeen
	})
}
