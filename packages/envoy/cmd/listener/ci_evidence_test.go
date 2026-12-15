package main

import (
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"slices"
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
// (startCIRoute): the CI store openCIWebhookStore opened, the webhook routes main opens behind the
// webhook gate, and what the start logged.
type ciRouteStart struct {
	ci       *ciWebhookStore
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
	ci, err := openCIWebhookStore(testwait.Context(t), client, logger, func(name string) string { return env[name] }, "", 1, []string{client.Conn.ConnectedUrl()}, append(heldClient(t), options...)...)
	if err != nil {
		t.Fatalf("the start ended at the CI store's open, where the listener exits: %v\n%s", err, logs.String())
	}
	t.Cleanup(func() {
		if !ci.stop(testwait.Context(t)) {
			t.Errorf("the revision loop did not stop")
		}
		ci.store.StopWatch()
	})
	return &ciRouteStart{ci: ci, webhooks: ciRouteWebhooks(ci, client, logger), logs: logs}
}

// ciRouteWebhooks is the webhook gate main opens over ci: the GitHub and Slack routes, the GitHub
// route closed while ci's evidence bucket is not ready.
func ciRouteWebhooks(ci *ciWebhookStore, client *bus.Client, logger *logging.Logger) http.Handler {
	hooks := webhookRoutes(&webhook.WebhookConfig{
		GitHub:     &webhook.GitHubWebhook{Secret: webhookSecret, MentionTrigger: "@legion"},
		Slack:      &webhook.SlackWebhook{Secret: webhookSecret},
		BodyBudget: webhook.DefaultBodyBudget,
	}, nil)
	gate := newStartingGate("webhook", logger)
	openWebhooks(gate, ci.routes(hooks, logger), client, ci.ciStore())
	return gate
}

// post answers an unsigned delivery to path through webhooks: a route that serves refuses its
// signature, and a closed one answers 503 "service starting".
func post(t *testing.T, webhooks http.Handler, path string) (int, string) {
	t.Helper()
	recorder := httptest.NewRecorder()
	request := httptest.NewRequest(http.MethodPost, path, strings.NewReader(`{"zen":"unsigned"}`)).WithContext(testwait.Context(t))
	request.Header.Set("X-GitHub-Event", "ping")
	request.Header.Set("X-GitHub-Delivery", "ci-evidence-readiness")
	testwait.Returns(t, "POST "+path+" to answer", func() { webhooks.ServeHTTP(recorder, request) })
	return recorder.Code, recorder.Body.String()
}

// ciEvidenceHealth answers /healthz, as the listener mounts it, over healthy, with the CI evidence
// refusal refused, which openCIWebhookStore's start hands it (listenerDeps.ciEvidence).
func ciEvidenceHealth(t *testing.T, healthy *listenerDeps, refused error) (int, listenerwire.Health) {
	t.Helper()
	deps := *healthy
	deps.ciEvidence = refused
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

// requireRouteClosed fails unless refused is a refusal of the CI evidence bucket that names reason
// and is one of the three reasons a listener keeps its GitHub route closed for; unless that route
// answers 503 "service starting" through the webhook gate while the Slack route serves; and unless
// /healthz over healthy, given the refusal, answers 200 "degraded" naming the CI evidence bucket and
// reason. logs, where not nil, is what the start logged, which must carry its ERROR line with the
// reason.
func requireRouteClosed(t *testing.T, healthy *listenerDeps, webhooks http.Handler, logs *cmdtest.LockedBuffer, refused, reason error, words string) {
	t.Helper()
	if refused == nil || !errors.Is(refused, reason) || !evidenceNotReady(refused) || !strings.Contains(refused.Error(), words) {
		t.Fatalf("the start's refusal of the CI evidence bucket is %v, want %v naming %q", refused, reason, words)
	}
	if code, answer := post(t, webhooks, "/webhook/github"); code != http.StatusServiceUnavailable || !strings.Contains(answer, "service starting") {
		t.Fatalf("POST /webhook/github while the CI evidence bucket is not ready: %d %q, want the closed gate's 503 service starting", code, answer)
	}
	if code, answer := post(t, webhooks, "/webhook/slack"); code == http.StatusServiceUnavailable {
		t.Fatalf("POST /webhook/slack while the CI evidence bucket is not ready: %d %q, want the Slack route served, since it records no check", code, answer)
	}
	if logs != nil {
		line := logs.Lines(ciEvidenceNotReadyLine)
		if line == "" || !strings.Contains(line, words) || !strings.Contains(line, `"level":"ERROR"`) {
			t.Fatalf("the start logged no ERROR %q naming %q:\n%s", ciEvidenceNotReadyLine, words, logs.String())
		}
	}
	code, health := ciEvidenceHealth(t, healthy, refused)
	if code != http.StatusOK || health.Status != listenerwire.HealthDegraded || !strings.Contains(health.Error, "CI evidence bucket unavailable: ") || !strings.Contains(health.Error, words) {
		t.Fatalf("/healthz while the CI evidence bucket is not ready: %d %+v, want 200 degraded naming the CI evidence bucket and %q", code, health, words)
	}
	if health.SessionCache == nil || health.DurableLag == nil {
		t.Fatalf("/healthz while the CI evidence bucket is not ready dropped the healthy answer's fields: %+v", health)
	}
}

// A listener with the GitHub webhook route opens the CI evidence bucket by name and never makes it,
// and takes in no delivery on that route until the bucket is there, granted, and holds the
// settings that decide how the store behaves (cistore.EvidenceBucketConfig, EvidenceBucketReady).
// An absent bucket, a lookup the listener's grant refuses (natsgrant.WebhookListener less its
// evidence entries, withoutEvidenceAccess) and a bucket that differs from its row in one such setting each
// leave the start going, with no exit, its GitHub route answering the closed gate's 503 while the
// Slack route serves, the reason logged at ERROR and named by /healthz, which answers 200
// degraded. So the row's settings can make no store anywhere: a listener only reads them. Each row
// plants one fault on a real NATS server, one setting at a time, from the row's own reduced copies
// and byte limit, which are capacity and do not decide readiness: the bucket the topology service
// makes from the row in topology.Declared(), with only those reduced (provisionCIEvidence), is
// ready, and its route serves and its revision loop sends as ENVOY_CI_REVISIONS says. A backing
// stream of another name and a bucket of no copy cannot be made, since the lookup
// names the stream and NATS stores at least one copy, so those two rows hand the comparison the
// ready bucket's configuration with that one difference.
func TestEvidenceStorageMustExistBeforeWebhookReadiness(t *testing.T) {
	t.Parallel()
	healthy := healthyListenerDeps(t, "listener-ci-evidence-readiness")
	if code, health := ciEvidenceHealth(t, healthy, nil); code != http.StatusOK || health.Status != listenerwire.HealthHealthy {
		t.Fatalf("control: /healthz over the rig with no CI evidence refusal: %d %+v, want 200 healthy", code, health)
	}

	t.Run("an absent bucket", func(t *testing.T) {
		t.Parallel()
		client := setupPublishTestClient(t)
		start := startCIRoute(t, client, nil)
		requireRouteClosed(t, healthy, start.webhooks, start.logs, start.ci.refusal(), cistore.ErrEvidenceBucketAbsent, "envoy_ci_evidence does not exist")
		if start.ci.loop != nil {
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
		// needs to make neither.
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
		client, err := bus.Connect([]string{uri}, bus.WithEnvironment(testnats.SeedOnly(listenerSeed)), answeredRequests(t))
		if err != nil {
			t.Fatalf("connect as the webhook listener's user: %v", err)
		}
		t.Cleanup(func() { bustest.Close(t, client) })
		start := startCIRoute(t, client, nil, bus.WithEnvironment(testnats.SeedOnly(listenerSeed)))
		requireRouteClosed(t, healthy, start.webhooks, start.logs, start.ci.refusal(), cistore.ErrEvidenceBucketRefused, "$JS.API.STREAM.INFO.KV_envoy_ci_evidence")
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
			requireRouteClosed(t, healthy, start.webhooks, start.logs, start.ci.refusal(), cistore.ErrEvidenceBucketDiffers, row.words)
			if start.ci.loop != nil {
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
			requireRouteClosed(t, healthy, ciRouteWebhooks(ci, client, logging.New("test")), nil, ci.refusal(), cistore.ErrEvidenceBucketDiffers, row.words)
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
		}, "", 1, []string{client.Conn.ConnectedUrl()})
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
		if code, answer := post(t, start.webhooks, "/webhook/github"); code != http.StatusUnauthorized {
			t.Fatalf("POST /webhook/github unsigned over a ready bucket: %d %q, want the open route's 401 for its signature", code, answer)
		}
		if code, health := ciEvidenceHealth(t, healthy, start.ci.refusal()); code != http.StatusOK || health.Status != listenerwire.HealthHealthy || health.Error != "" {
			t.Fatalf("/healthz over a ready bucket: %d %+v, want 200 healthy", code, health)
		}
		if start.ci.loop == nil {
			t.Fatal("no revision loop runs over the ready bucket")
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
