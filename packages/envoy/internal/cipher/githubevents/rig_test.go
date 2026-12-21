package githubevents

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/internal/clock/clocktest"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/logtest"
	"github.com/sjawhar/envoy/internal/metrics"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/natscred"
	"github.com/sjawhar/envoy/testnatscallout"
	"github.com/sjawhar/envoy/topology"
)

// cipherAccount is the account the rig's reader presents a platform token for, which the rig's
// auth service lists as a cipher entry, as the deployment lists envoy-broker's.
const cipherAccount = "system:serviceaccount:dispatch:envoy-broker"

// base is where every rig's clock starts.
var base = time.Date(2026, 12, 20, 6, 0, 0, 0, time.UTC)

// rig is a hub behind the real NATS auth service (testnatscallout), which admits the reader as kind
// cipher with natsgrant.Cipher(), its admin, which publishes GitHub's CI events as the webhook
// listener does, and a reader started on a fake clock.
type rig struct {
	hub      *testnatscallout.Hub
	admin    *nats.Conn
	clock    *clocktest.Fake
	registry *metrics.Registry
	log      *logtest.Buffer
	reader   *Reader
	// hold is the handshake hold the reader dials the hub through, which the test can hold and
	// release, or nil where the reader dials the hub itself (startRigOn).
	hold    *testnats.HandshakeHold
	network *testnats.Proxy
	// changes receives each object the reader's change hook names, in order. Its room is past
	// every event a test publishes, a flood's included (flood), so the hook never waits on it.
	changes chan Object
}

// startRig starts a rig whose reader keeps answers fresh for limit, and returns once the reader
// is connected and the hub holds its subscriptions.
func startRig(t *testing.T, limit time.Duration) *rig {
	t.Helper()
	return startRigOn(t, limit, false)
}

// startRigOn is startRig, whose reader dials the hub through a handshake hold of the rig's own
// (testnats.StartHandshakeHold) where held, and the hub itself otherwise.
func startRigOn(t *testing.T, limit time.Duration, held bool) *rig {
	t.Helper()
	return startRigWithNetwork(t, limit, held, false)
}

// startRigWithNetwork can route only the reader through a controllable network proxy.
func startRigWithNetwork(t *testing.T, limit time.Duration, held, proxied bool) *rig {
	t.Helper()
	hub := testnatscallout.Start(t, "cipher/-/*="+cipherAccount, testnatscallout.ReadUnsignedToken)
	tokenFile := filepath.Join(t.TempDir(), "token")
	now := time.Now()
	require.NoError(t, os.WriteFile(tokenFile, []byte(testnatscallout.UnsignedToken(cipherAccount, now, now.Add(time.Hour))+"\n"), 0o600))
	credential, keeper := natscred.Service(natscred.ServiceFile(tokenFile, "BROKER_CIPHER_NATS_TOKEN_FILE"))
	// The clock starts one settle before base, so the first connect's settle (awaitConnected)
	// leaves it at base.
	r := &rig{hub: hub, admin: hub.Admin(t), clock: clocktest.New(base.Add(-interestSettle)), registry: metrics.New(), log: &logtest.Buffer{},
		changes: make(chan Object, 1<<15)}
	js, err := r.admin.JetStream(nats.MaxWait(5 * time.Second))
	require.NoError(t, err)
	_, err = js.AddStream(&nats.StreamConfig{
		Name: topology.CIEventsStream, Subjects: []string{topology.CIEventsSubjects},
		Storage: nats.FileStorage,
	})
	require.NoError(t, err)
	dial := hub.URL()
	if proxied {
		r.network = testnats.StartProxy(t, hub.URL())
		dial = r.network.URL()
	}
	if held {
		r.hold = testnats.StartHandshakeHold(t, hub.URL())
		dial = r.hold.URL()
	}
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	r.reader, err = Start(ctx, Settings{
		URLs: []string{dial}, Credential: credential, Keeper: keeper, Name: "cipher/test",
		Limit: limit, Clock: r.clock, Metrics: r.registry,
		Log: slog.New(slog.NewTextHandler(r.log, &slog.HandlerOptions{Level: slog.LevelDebug})),
	})
	require.NoError(t, err)
	if held {
		// nats.go's Close waits for the connection lock a held handshake holds, so the hold ends
		// before the reader closes (cleanups run last registered, first run).
		t.Cleanup(r.hold.Restore)
		t.Cleanup(r.hold.Release)
	}
	if r.network != nil {
		t.Cleanup(r.network.Restore)
	}
	r.reader.OnChange(func(o Object) { r.changes <- o })
	r.awaitConnected(t)
	return r
}

// awaitConnected waits until the connection's settle is armed on the rig's clock (Reader.settle:
// the server answered its flush behind the subscriptions), moves the clock past interestSettle to
// end it, and waits until the settle has committed: the reader is connected and the epoch of its
// connect has moved. The clock is then interestSettle later than when awaitConnected was called.
func (r *rig) awaitConnected(t *testing.T) {
	t.Helper()
	settled := r.clock.Now().Add(interestSettle)
	r.clock.AwaitArmedAt(t, "the connection's settle", settled)
	r.clock.Set(settled)
	testwait.Until(t, "the reader's settle to commit", func() (string, bool) {
		if !r.reader.connected.Load() {
			return "the reader is not connected; nats.go reads " + r.reader.nc.Status().String(), false
		}
		return "", true
	})
}

// awaitEpoch waits until the reader's epoch is epoch.
func (r *rig) awaitEpoch(t *testing.T, what string, epoch uint64) {
	t.Helper()
	testwait.Until(t, what, func() (uint64, bool) {
		now := r.reader.epoch.Load()
		return now, now == epoch
	})
}

// lines is each line the reader logged of its connection whose event is event, as its text
// handler writes it.
func (r *rig) lines(event string) []string {
	var found []string
	for line := range strings.SplitSeq(r.log.String(), "\n") {
		if strings.Contains(line, "msg="+strconv.Quote(connectionMessage)) && strings.Contains(line+" ", " event="+event+" ") {
			found = append(found, line)
		}
	}
	return found
}

// event is one GitHub CI delivery as the webhook listener publishes it: its subject and its
// envelope.
type event struct {
	subject string
	item    contracts.Envelope
}

// deliveries numbers each delivery a test makes, so each has a GUID of its own.
var deliveries atomic.Uint64

func nextDelivery() string {
	return fmt.Sprintf("00000000-0000-4000-8000-%012d", deliveries.Add(1))
}

// input is the listener's reading of a delivery of eventName whose body is body: the body
// encoded as GitHub sends it, and decoded as the webhook route decodes it, its numbers float64.
func input(t *testing.T, eventName string, body map[string]any) (contracts.GithubEnvelopeInput, []byte) {
	t.Helper()
	raw, err := json.Marshal(body)
	require.NoError(t, err)
	var decoded map[string]any
	require.NoError(t, json.Unmarshal(raw, &decoded))
	return contracts.GithubEnvelopeInput{Event: eventName, Delivery: nextDelivery(), Body: decoded, EventID: "event-id", TraceID: "trace-id"}, raw
}

// lane is the CI lane's envelope of a delivery, its body whole (contracts.GithubCIEnvelope).
func lane(t *testing.T, eventName string, body map[string]any) event {
	t.Helper()
	in, raw := input(t, eventName, body)
	item := contracts.GithubCIEnvelope(in, raw)
	require.NoError(t, item.Validate())
	return event{subject: item.Topic, item: item}
}

// laneMarker is the CI lane's marker of a delivery whose body the hub cannot take whole
// (contracts.GithubCIMarkerEnvelope).
func laneMarker(t *testing.T, eventName string, body map[string]any) event {
	t.Helper()
	in, raw := input(t, eventName, body)
	item := contracts.GithubCIMarkerEnvelope(in, len(raw), "past the hub's max payload of 1048576 bytes")
	require.NoError(t, item.Validate())
	return event{subject: item.Topic, item: item}
}

// laneMarkerOf is the CI lane's marker whose payload is marker, written whole, so a test can give
// it fields no delivery would: a run id with a leading zero.
func laneMarkerOf(t *testing.T, marker contracts.GithubCIMarker) event {
	t.Helper()
	payload, err := json.Marshal(marker)
	require.NoError(t, err)
	owner, repo, _ := strings.Cut(marker.Repository, "/")
	subject := contracts.GithubCISubject(owner, repo, marker.Event)
	return event{subject: subject, item: contracts.Envelope{EventID: "event-id", Source: "github", SourceEventID: marker.Delivery,
		Topic: subject, DedupeKey: "github." + marker.Delivery, IssuedAt: contracts.NowMillis(), PayloadSummary: "marker", Payload: string(payload), TraceID: "trace-id"}}
}

// onGitHubLane is e moved onto GitHub's lane, as the webhook listener copies a CI delivery of
// eventName from repo, owner/name, there: notifications.github.<owner>.<repo>.ci.<event>.<token>,
// token the delivery's action or a status's state, deduplicated by its delivery.
func onGitHubLane(e event, repo, eventName, token string) event {
	owner, name, _ := strings.Cut(repo, "/")
	e.item.Topic = contracts.GithubSubject(owner, name, "ci."+eventName+"."+token)
	e.item.DedupeKey = "github-ci." + e.item.SourceEventID
	e.subject = e.item.Topic
	return e
}

// copyOf is GitHub's lane's copy of a delivery, its body whole.
func copyOf(t *testing.T, eventName, token string, body map[string]any) event {
	t.Helper()
	return onGitHubLane(lane(t, eventName, body), nestedRepo(body), eventName, token)
}

// copyMarker is GitHub's lane's marker of a delivery whose copy the hub cannot take whole: marker
// is its payload.
func copyMarker(t *testing.T, token string, marker contracts.GithubCIMarker) event {
	t.Helper()
	return onGitHubLane(laneMarkerOf(t, marker), marker.Repository, marker.Event, token)
}

func nestedRepo(body map[string]any) string {
	repository, _ := body["repository"].(map[string]any)
	name, _ := repository["full_name"].(string)
	return name
}

// repository is the repository object of a delivery from repo, owner/name.
func repository(repo string) map[string]any {
	owner, name, _ := strings.Cut(repo, "/")
	return map[string]any{"full_name": repo, "name": name, "owner": map[string]any{"login": owner}}
}

// stamp is how GitHub writes a time in a body.
func stamp(at time.Time) string { return at.UTC().Format(time.RFC3339) }

// runBody is a workflow_run delivery of run id, attempt attempt, of repo, with action, last
// updated at updated.
func runBody(repo string, id, attempt int64, action string, updated time.Time) map[string]any {
	status := map[string]string{"requested": "queued", "in_progress": "in_progress", "completed": "completed"}[action]
	return map[string]any{
		"action":     action,
		"repository": repository(repo),
		"workflow_run": map[string]any{
			"id": id, "run_attempt": attempt, "name": "ci", "event": "pull_request", "status": status,
			"head_sha": "4198cda5fd0ae76e055089846f40f7be0d10dcf4", "updated_at": stamp(updated),
		},
	}
}

// jobBody is a workflow_job delivery of job id of run runID, attempt attempt, of repo, with
// action, started at started and completed at completed, or with a null completed_at when
// completed is zero.
func jobBody(repo string, id, runID, attempt int64, action string, started, completed time.Time) map[string]any {
	job := map[string]any{
		"id": id, "run_id": runID, "run_attempt": attempt, "name": "test", "status": action,
		"head_sha": "4198cda5fd0ae76e055089846f40f7be0d10dcf4", "started_at": stamp(started), "completed_at": nil,
	}
	if !completed.IsZero() {
		job["completed_at"] = stamp(completed)
	}
	return map[string]any{"action": action, "repository": repository(repo), "workflow_job": job}
}

// statusBody is a status delivery for commit sha of repo, in state, last updated at updated: a
// status's fields are the body's own.
func statusBody(repo, sha, state string, updated time.Time) map[string]any {
	return map[string]any{
		"id": 31337, "sha": sha, "state": state, "context": "ci", "repository": repository(repo),
		"created_at": stamp(updated), "updated_at": stamp(updated),
	}
}

// publish publishes e as the webhook listener does and flushes it, so the hub has it before
// publish returns.
func (r *rig) publish(t *testing.T, e event) {
	t.Helper()
	data, err := json.Marshal(e.item)
	require.NoError(t, err)
	require.NoError(t, r.admin.Publish(e.subject, data))
	require.NoError(t, r.admin.Flush())
}

// next is the next object the reader's change hook names.
func (r *rig) next(t *testing.T) Object {
	t.Helper()
	return testwait.Receive(t, "the reader's next change", r.changes)
}

// stall publishes the event stalled makes, which moves the object stalled names, and blocks its
// delivery in a change hook, and returns once it is blocked, with the release, which may run more
// than once. While it holds, every message the subscription the event came on carries waits in
// nats.go's pending list, which counts the stalled delivery until its callback returns (nats.go's
// waitForMsgs), so the pendingLimitMessages-th message published on it after the stall is the
// first nats.go drops.
func (r *rig) stall(t *testing.T, stalled func(*testing.T) (event, Object)) (release func()) {
	t.Helper()
	e, held := stalled(t)
	unblock, blocked := make(chan struct{}), make(chan struct{})
	r.reader.OnChange(func(o Object) {
		if o == held {
			close(blocked)
			<-unblock
		}
	})
	r.publish(t, e)
	testwait.Receive(t, "the stalled delivery", blocked)
	var once sync.Once
	release = func() { once.Do(func() { close(unblock) }) }
	t.Cleanup(release)
	return release
}

// stalledRun is a workflow_run on the CI lane, the event a stall of that subscription holds, and
// the run it moves.
func stalledRun(t *testing.T) (event, Object) {
	t.Helper()
	return lane(t, contracts.GithubWorkflowRun, runBody("acme/stall", 1, 1, "requested", base)), Object{Repo: "acme/stall", Kind: KindRun, ID: "1"}
}

func stalledRunCopy(t *testing.T) (event, Object) {
	t.Helper()
	return copyOf(t, contracts.GithubWorkflowRun, "requested", runBody("acme/stall", 1, 1, "requested", base)), Object{Repo: "acme/stall", Kind: KindRun, ID: "1"}
}

// stalledStatus is a status copy on GitHub's lane, the event a stall of that subscription holds,
// and the commit it moves.
func stalledStatus(t *testing.T) (event, Object) {
	t.Helper()
	return copyOf(t, "status", "success", statusBody("acme/stall", sha, "success", base)), Object{Repo: "acme/stall", Kind: KindCommit, ID: sha}
}

// flood publishes n deliveries, the i-th of them nth(t, i) for i from 1 to n.
func (r *rig) flood(t *testing.T, n int, nth func(*testing.T, int64) event) {
	t.Helper()
	for i := int64(1); i <= int64(n); i++ {
		e := nth(t, i)
		data, err := json.Marshal(e.item)
		require.NoError(t, err)
		require.NoError(t, r.admin.Publish(e.subject, data))
	}
	require.NoError(t, r.admin.Flush())
}

// floodRunCopy is a workflow-run copy, and floodStatus a status copy.

func floodRunCopy(t *testing.T, i int64) event {
	return copyOf(t, contracts.GithubWorkflowRun, "requested", runBody("acme/flood", i, 1, "requested", base))
}

func floodStatus(t *testing.T, i int64) event {
	return copyOf(t, "status", "success", statusBody("acme/flood", fmt.Sprintf("%040x", i), "success", base))
}

// dropped is how many messages nats.go has dropped on the reader's subscription to subject, read
// from that subscription alone.
func (r *rig) dropped(t *testing.T, subject string) int {
	t.Helper()
	for _, sub := range r.reader.subs {
		if sub.Subject == subject {
			n, err := sub.Dropped()
			require.NoError(t, err)
			return n
		}
	}
	t.Fatalf("the reader holds no subscription to %s", subject)
	return 0
}

// samples is each sample of the series named name in the rig's exposition text, by the label text
// between its braces ("" for a sample with none): name is a counter's or a gauge's name, or a
// histogram's name with _sum, _count or _bucket.
func (r *rig) samples(t *testing.T, name string) map[string]float64 {
	t.Helper()
	metric := strings.TrimSuffix(strings.TrimSuffix(strings.TrimSuffix(name, "_sum"), "_count"), "_bucket")
	found := map[string]float64{}
	sc := bufio.NewScanner(bytes.NewReader(r.registry.Text(metric)))
	for sc.Scan() {
		line := sc.Text()
		cut := strings.LastIndexByte(line, ' ')
		if strings.HasPrefix(line, "#") || cut < 0 {
			continue
		}
		series, labels := line[:cut], ""
		if series != name {
			inner, ok := strings.CutPrefix(series, name+"{")
			if !ok {
				continue
			}
			labels = strings.TrimSuffix(inner, "}")
		}
		value, err := strconv.ParseFloat(line[cut+1:], 64)
		require.NoError(t, err, "the sample %q", line)
		found[labels] = value
	}
	return found
}

// connection is what the hub's /connz says of the reader's connection: the user the auth service
// admitted it as and the subjects it subscribes.
func (r *rig) connection(t *testing.T) (user string, subscriptions []string) {
	t.Helper()
	cid, err := r.reader.nc.GetClientID()
	require.NoError(t, err)
	response, err := http.Get(r.hub.MonitorURL() + "/connz?auth=1&subs=1&cid=" + strconv.FormatUint(cid, 10))
	require.NoError(t, err)
	defer response.Body.Close()
	require.Equal(t, http.StatusOK, response.StatusCode, "the hub's /connz")
	var connz struct {
		Connections []struct {
			CID            uint64   `json:"cid"`
			AuthorizedUser string   `json:"authorized_user"`
			Subscriptions  []string `json:"subscriptions_list"`
		} `json:"connections"`
	}
	require.NoError(t, json.NewDecoder(response.Body).Decode(&connz))
	require.Len(t, connz.Connections, 1, "the hub's open connection %d", cid)
	require.Equal(t, cid, connz.Connections[0].CID)
	return connz.Connections[0].AuthorizedUser, connz.Connections[0].Subscriptions
}
