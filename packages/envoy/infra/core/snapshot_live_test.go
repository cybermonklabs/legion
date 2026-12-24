package core_test

import (
	"encoding/json"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	natsserver "github.com/nats-io/nats-server/v2/server"
	natsgo "github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"
	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/infra/core"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/natsgrant"
	"github.com/sjawhar/envoy/natslayout"
	"github.com/sjawhar/envoy/natslayout/reviewed"
)

// grantSnapshotVariable names the file of a snapshot the tester took read-only of every applied
// hub stack; without it the harness reads the fixture testdata/grant-snapshot.json, written apart
// from the builders with placeholder identities only.
const grantSnapshotVariable = "LAYOUTLIVE_GRANT_SNAPSHOT"

// hostWithheld are the listener's reviewed requests a host's user does not run: a host's listener,
// whose user every session on the host shares, gives no session a consumer, purges no merge state,
// keeps no consumer-repair claims, resolves no CI copy reference for a session's relay and lists
// no consumer of the stream.
var hostWithheld = []string{
	"$JS.API.CONSUMER.CREATE.ENVOY_NOTIFICATIONS.s-s1",
	"$JS.API.CONSUMER.INFO.ENVOY_NOTIFICATIONS.s-s1",
	"$JS.API.CONSUMER.PAUSE.ENVOY_NOTIFICATIONS.s-s1",
	"$JS.API.CONSUMER.RESET.ENVOY_NOTIFICATIONS.s-s1",
	"$JS.API.CONSUMER.MSG.NEXT.ENVOY_NOTIFICATIONS.s-s1",
	"$JS.API.STREAM.PURGE.KV_envoy_merge_state",
	"$JS.API.STREAM.INFO.KV_envoy_consumer_repairs",
	"$JS.API.STREAM.MSG.GET.KV_envoy_consumer_repairs",
	"$JS.API.STREAM.MSG.GET.ENVOY_CI_COPIES",
	"$JS.API.CONSUMER.NAMES.ENVOY_NOTIFICATIONS",
}

// snapshotRequests are the reviewed requests a snapshot user of kind runs: a listener's own and a
// listener's host user run the listener's, a host's those but hostWithheld, the webhook listener's
// host user the webhook listener's, a clickHouse user ClickHouse's reader's; none for a kind with
// no reviewed operations, explicit permissions and the session user among them. A snapshot user is
// static, so it runs none that staticRequestsOfKind leaves out.
func snapshotRequests(t *testing.T, kind core.UserKind, githubWebhook bool) []apiRequest {
	t.Helper()
	switch {
	case kind == core.KindListenerHost && githubWebhook:
		return staticRequestsOfKind(t, natsgrant.KindWebhookListener)
	case kind == core.KindListenerHost, kind == core.KindListener:
		return staticRequestsOfKind(t, natsgrant.KindListener)
	case kind == core.KindHost:
		listener := staticRequestsOfKind(t, natsgrant.KindListener)
		host := slices.DeleteFunc(slices.Clone(listener), func(r apiRequest) bool { return slices.Contains(hostWithheld, r.subject) })
		require.Len(t, host, len(listener)-len(hostWithheld), "a request hostWithheld names is no reviewed request of the listener's")
		return host
	case kind == core.KindDispatch:
		return staticRequestsOfKind(t, natsgrant.KindDispatch)
	case kind == core.KindDaemon:
		return staticRequestsOfKind(t, natsgrant.KindDaemon)
	case kind == core.KindClickHouse:
		return staticRequestsOfKind(t, natsgrant.KindClickHouse)
	}
	return nil
}

// staticRequestsOfKind are kind's reviewed requests (reviewedRequestsOfKind) but those on the
// private-projects bucket's stream, KV_envoy_private_projects: the auth service alone adds the
// bucket's calls to an answer, and no static grant holds them. The stream is named here, not read
// from natsgrant's calls, so a call there that reaches past the bucket takes no request out of
// what a static user is held to.
func staticRequestsOfKind(t *testing.T, kind string) []apiRequest {
	t.Helper()
	return slices.DeleteFunc(reviewedRequestsOfKind(t, kind), func(r apiRequest) bool { return r.stream == "KV_envoy_private_projects" })
}

// reviewedRequestsOfKind are kind's reviewed request operations that apply with no layout step, in
// the reviewed order.
func reviewedRequestsOfKind(t *testing.T, kind string) []apiRequest {
	t.Helper()
	var requests []apiRequest
	for _, operation := range reviewed.SupportedOperations() {
		if operation.Kind == kind && operation.Operation == reviewed.OperationRequest && operation.AppliesTo(string(natslayout.StepNone)) {
			requests = append(requests, parseAPIRequest(t, operation.Subject))
		}
	}
	require.NotEmpty(t, requests, "reviewed lists no request of %s", kind)
	return requests
}

// apiRequest is a JetStream API request subject read by its verb: the stream it names, the
// consumer a consumer verb names after it, and what follows, a create's filter subject or the
// subject a direct get reads.
type apiRequest struct {
	subject, verb, stream, consumer, rest string
}

// apiVerbs are the JetStream API verbs of the reviewed requests: each that names a stream ends in a
// dot, the stream's name following it.
var apiVerbs = []string{
	"INFO", "STREAM.NAMES", "STREAM.LIST",
	"STREAM.INFO.", "STREAM.MSG.GET.", "STREAM.PURGE.", "STREAM.CREATE.", "STREAM.LEADER.STEPDOWN.",
	"CONSUMER.CREATE.", "CONSUMER.INFO.", "CONSUMER.DELETE.", "CONSUMER.PAUSE.", "CONSUMER.RESET.", "CONSUMER.MSG.NEXT.",
	"CONSUMER.LEADER.STEPDOWN.", "CONSUMER.NAMES.", "CONSUMER.LIST.", "DIRECT.GET.",
}

// parseAPIRequest reads subject by its verb.
func parseAPIRequest(t *testing.T, subject string) apiRequest {
	t.Helper()
	rest, ok := strings.CutPrefix(subject, "$JS.API.")
	require.True(t, ok, "%s is no JetStream API request", subject)
	for _, verb := range apiVerbs {
		if rest == verb && !strings.HasSuffix(verb, ".") {
			return apiRequest{subject: subject, verb: verb}
		}
		after, ok := strings.CutPrefix(rest, verb)
		if !ok || !strings.HasSuffix(verb, ".") {
			continue
		}
		r := apiRequest{subject: subject, verb: verb}
		r.stream, after, _ = strings.Cut(after, ".")
		switch verb {
		case "DIRECT.GET.":
			r.rest = after
		case "CONSUMER.CREATE.", "CONSUMER.INFO.", "CONSUMER.DELETE.", "CONSUMER.PAUSE.", "CONSUMER.RESET.", "CONSUMER.MSG.NEXT.", "CONSUMER.LEADER.STEPDOWN.":
			r.consumer, r.rest, _ = strings.Cut(after, ".")
		}
		return r
	}
	t.Fatalf("the test reads no verb of %s", subject)
	return apiRequest{}
}

// body is the body r is sent with: a stored-message get of the first message, a pull of one
// message that does not wait, and a create of a durable pull consumer on the filter subject the
// create's subject names; nothing for every other verb.
func (r apiRequest) body() []byte {
	switch r.verb {
	case "STREAM.MSG.GET.":
		return []byte(`{"seq":1}`)
	case "CONSUMER.MSG.NEXT.":
		return []byte(`{"batch":1,"no_wait":true}`)
	case "CONSUMER.CREATE.":
		filter := ""
		if r.rest != "" {
			filter = fmt.Sprintf(`,"filter_subject":%q`, r.rest)
		}
		return fmt.Appendf(nil, `{"stream_name":%q,"config":{"durable_name":%q,"ack_policy":"explicit"%s}}`, r.stream, r.consumer, filter)
	}
	return nil
}

// standaloneAnswers are the JetStream API errors a reviewed request draws, by its verb, from a
// server of its own, which runs no cluster: a leader step-down, which only a clustered stream or
// consumer takes. The step-downs' success on a cluster is the reader accounts' check.
var standaloneAnswers = map[string]natsserver.ErrorIdentifier{
	"STREAM.LEADER.STEPDOWN.":   natsserver.JSClusterRequiredErr,
	"CONSUMER.LEADER.STEPDOWN.": natsserver.JSClusterRequiredErr,
}

// requireSucceeded requires conn's request r to succeed: answered with no JetStream API error and
// no status, a pull's 404 or 408 and a direct get's 404 among them; or, for a verb
// standaloneAnswers names, answered with that error.
func requireSucceeded(t *testing.T, conn *natsgo.Conn, r apiRequest) {
	t.Helper()
	msg, err := jsRequest(t, conn, r.subject, r.body())
	if id, ok := standaloneAnswers[r.verb]; ok {
		var apiErr *jetstream.APIError
		require.ErrorAs(t, err, &apiErr, "%s was not answered by a JetStream API error", r.subject)
		require.Equal(t, apiErrorCode(id), apiErr.ErrorCode, "%s's JetStream API error", r.subject)
		return
	}
	require.NoError(t, err, "%s did not succeed", r.subject)
	require.Empty(t, msg.Header.Get("Status"), "%s was answered with the status %s %s", r.subject, msg.Header.Get("Status"), msg.Header.Get("Description"))
}

// provideReviewedStores makes through conn, a connection of the account that holds them, each
// stream and durable requests name: a bucket's stream as the bucket, holding each key a direct get
// reads and one more; the notification stream on its subjects and any other stream on a fixture
// subject of its own, each holding pulls messages, so each of up to pulls pulls of a durable gets
// one; and each durable as a create of requests makes it, or a create with no filter where none
// does.
func provideReviewedStores(t *testing.T, conn *natsgo.Conn, requests []apiRequest, pulls int) {
	t.Helper()
	js := rigJetStream(t, conn)
	keys := map[string][]string{}
	creates := map[string]apiRequest{}
	for _, r := range requests {
		if r.stream == "" {
			continue
		}
		bucket, isBucket := strings.CutPrefix(r.stream, "KV_")
		if _, ok := keys[r.stream]; !ok {
			keys[r.stream] = nil
		}
		if r.verb == "DIRECT.GET." && isBucket {
			key, ok := strings.CutPrefix(r.rest, "$KV."+bucket+".")
			require.True(t, ok, "%s reads no key of %s", r.subject, bucket)
			keys[r.stream] = append(keys[r.stream], key)
		}
		if r.consumer == "" {
			continue
		}
		name := r.stream + "." + r.consumer
		if r.verb == "CONSUMER.CREATE." {
			creates[name] = r
		} else if _, ok := creates[name]; !ok {
			creates[name] = apiRequest{subject: "$JS.API.CONSUMER.CREATE." + name, verb: "CONSUMER.CREATE.", stream: r.stream, consumer: r.consumer}
		}
	}
	ctx := rigContext(t)
	for _, stream := range slices.Sorted(maps.Keys(keys)) {
		if bucket, ok := strings.CutPrefix(stream, "KV_"); ok {
			kv, err := js.CreateKeyValue(ctx, jetstream.KeyValueConfig{Bucket: bucket, Storage: jetstream.MemoryStorage})
			require.NoError(t, err, "the bucket %s", bucket)
			for _, key := range append([]string{"fixture"}, keys[stream]...) {
				_, err := kv.Put(ctx, key, []byte("value of "+key))
				require.NoError(t, err, "the key %s of %s", key, bucket)
			}
			continue
		}
		subjects, subject := []string{"layout.snapshot." + stream + ".>"}, "layout.snapshot."+stream+".m"
		if stream == bus.Stream {
			subjects, subject = bus.StreamCarriedSubjects(), "notifications.agent.p1.s1"
		}
		_, err := js.CreateStream(ctx, jetstream.StreamConfig{Name: stream, Subjects: subjects, Storage: jetstream.MemoryStorage})
		require.NoError(t, err, "the stream %s", stream)
		for range pulls {
			_, err := js.Publish(ctx, subject, []byte("stored"))
			require.NoError(t, err, "a message of %s", stream)
		}
	}
	for _, name := range slices.Sorted(maps.Keys(creates)) {
		requireSucceeded(t, conn, creates[name])
	}
}

// The barrier deny holds on a snapshot of every applied hub stack: the static comparison of each
// stack (compareSnapshotStack) runs before any server starts, so a stack left unread or a static
// user that admits a protected subject is reported as an error even where no server could start,
// and each deployed one that admits a role-lease key is logged and refused not; then, whatever the
// comparison found, for each stack, a server started with this tree's grants for its users and
// kinds, its own listener and session user, and the callout kinds it lists, refuses both barriers
// to every identity but the held operator, which stores them, and every reviewed request of each
// identity's kind succeeds.
func TestTheBarrierDenyHoldsOnASnapshot(t *testing.T) {
	t.Parallel()
	path := os.Getenv(grantSnapshotVariable)
	if path == "" {
		path = filepath.Join("testdata", "grant-snapshot.json")
	}
	raw, err := os.ReadFile(path)
	require.NoError(t, err)
	var snapshot grantSnapshot
	require.NoError(t, json.Unmarshal(raw, &snapshot))
	require.NotEmpty(t, snapshot.Stacks, "the snapshot lists no stack")
	var reports []snapshotFinding
	for i, stack := range snapshot.Stacks {
		refusals, stackReports := compareSnapshotStack(i, stack)
		for _, refusal := range refusals {
			t.Errorf("the snapshot's static users: %s", refusal)
		}
		reports = append(reports, stackReports...)
	}
	if len(reports) == 0 {
		t.Log("role-lease key reports: none")
	}
	for _, report := range reports {
		t.Log("role-lease key report: " + report.String())
	}

	for i, stack := range snapshot.Stacks {
		t.Run(fmt.Sprintf("stacks[%d]", i), func(t *testing.T) {
			t.Parallel()
			judgeSnapshotStack(t, stack)
		})
	}
}

// snapshotIdentity is one static user a stack's server renders with this tree's grant, its seed,
// and the reviewed requests it runs.
type snapshotIdentity struct {
	name, seed string
	requests   []apiRequest
}

// judgeSnapshotStack starts stack's server, with every store its identities' reviewed requests
// name (provideReviewedStores), and judges every identity of it: each but the held operator is
// refused both barriers, which the held operator stores, and each runs every reviewed request of
// its kind (snapshotRequests, reviewedRequestsOfKind) in the reviewed order, each succeeding
// (requireSucceeded).
func judgeSnapshotStack(t *testing.T, stack snapshotStack) {
	t.Helper()
	h := newRigHub(t, natslayout.StepNone)
	var identities []snapshotIdentity
	var requests []apiRequest
	auth := h.auth
	auth.Users = nil
	auth.NoAuthUser = ""
	for _, in := range stack.inputs() {
		require.NotEmpty(t, in.kind, "%s names no kind", in.label)
		grant, ok := in.grant()
		require.True(t, ok, "%s's kind %s has no grant", in.label, in.kind)
		seed, key := testnats.User(t)
		auth.Users = append(auth.Users, core.User{Name: in.label, NKey: key, Publish: &grant.Publish, Subscribe: &grant.Subscribe, HasSeed: in.kind != core.KindSession, Kind: in.kind})
		id := snapshotIdentity{name: in.label, seed: seed, requests: snapshotRequests(t, in.kind, in.webhook)}
		identities = append(identities, id)
		requests = append(requests, id.requests...)
		if in.kind == core.KindSession {
			auth.NoAuthUser = in.label
		}
	}
	for _, u := range h.auth.Users {
		if u.Name == rigAuth {
			auth.Users = append(auth.Users, u)
		}
	}
	var services []string
	kindRequests := map[string][]apiRequest{}
	if stack.Callout != nil {
		for _, entry := range stack.Callout.Services {
			kind, _, _ := strings.Cut(entry, "/")
			require.True(t, slices.ContainsFunc(rigServices, func(s rigServiceEntry) bool { return s.kind == kind }), "the harness admits no %s", kind)
			services = append(services, kind)
			if kind != natsgrant.KindProbe {
				kindRequests[kind] = reviewedRequestsOfKind(t, kind)
			}
		}
		if stack.Callout.ClickHouse {
			kindRequests[natsgrant.KindClickHouse] = reviewedRequestsOfKind(t, natsgrant.KindClickHouse)
		}
		for _, kind := range slices.Sorted(maps.Keys(kindRequests)) {
			requests = append(requests, kindRequests[kind]...)
		}
	}
	text, err := auth.Render(nil)
	require.NoError(t, err)
	admin := adminIn("")
	s := startRigServer(t, "layout-snapshot", "", withStatic(t, text, admin))
	store := static(t, s.url, admin.name, admin.seed)
	barriers := []string{bus.NotificationsHoldBarrier, bus.MailboxHoldBarrier}
	stream, err := rigJetStream(t, store.Conn).CreateStream(rigContext(t), jetstream.StreamConfig{Name: "LAYOUT_BARRIERS", Subjects: barriers, Storage: jetstream.MemoryStorage})
	require.NoError(t, err)
	provideReviewedStores(t, store.Conn, requests, len(identities)+len(services)+1)

	refusedBoth := func(t *testing.T, c *rigClient) {
		t.Helper()
		for _, barrier := range barriers {
			before := streamMsgs(t, stream)
			requireRefusedPublish(t, c, barrier, "", []byte("not a barrier"))
			require.Equal(t, before, streamMsgs(t, stream), "a refused publish of %s was stored", barrier)
		}
	}
	succeeded := func(t *testing.T, c *rigClient, requests []apiRequest) {
		t.Helper()
		for _, r := range requests {
			t.Run(r.subject, func(t *testing.T) { requireSucceeded(t, c.Conn, r) })
		}
	}
	for _, id := range identities {
		t.Run(id.name, func(t *testing.T) {
			var c *rigClient
			if id.name == "snapshot-sessions" {
				c = mustConnect(t, s.url, id.name)
			} else {
				c = static(t, s.url, id.name, id.seed)
			}
			refusedBoth(t, c)
			succeeded(t, c, id.requests)
		})
	}
	if stack.Callout == nil {
		return
	}
	callout := h.startCallout(t, []string{s.url}, "held")
	for _, kind := range services {
		t.Run(kind, func(t *testing.T) {
			c, err := service(t, s.url, kind, "", "")
			require.NoError(t, err)
			if kind == natsgrant.KindOperator {
				for _, barrier := range barriers {
					storeOn(t, c.Conn, barrier, "barrier")
				}
			} else {
				refusedBoth(t, c)
			}
			succeeded(t, c, kindRequests[kind])
		})
	}
	if stack.Callout.ClickHouse {
		t.Run(natsgrant.KindClickHouse, func(t *testing.T) {
			c, err := callout.clickHouseClient(t, s.url)
			require.NoError(t, err)
			refusedBoth(t, c)
			succeeded(t, c, kindRequests[natsgrant.KindClickHouse])
		})
	}
	info, err := stream.Info(rigContext(t))
	require.NoError(t, err)
	require.LessOrEqual(t, info.State.Msgs, uint64(len(barriers)), "a barrier publish other than the held operator's was stored")
}
