package githubevents

import (
	"bufio"
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/url"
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

	"github.com/sjawhar/envoy/internal/cipher/config"
	"github.com/sjawhar/envoy/internal/cipher/identity"
	"github.com/sjawhar/envoy/internal/cipher/identity/boot"
	"github.com/sjawhar/envoy/internal/cipher/natscallout"
	"github.com/sjawhar/envoy/internal/clock/clocktest"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/logtest"
	"github.com/sjawhar/envoy/internal/metrics"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/natscred"
)

// cipherAccount is the account the rig's reader presents a platform token for, which the rig's
// auth service lists as a cipher entry, as the deployment lists envoy-broker's.
const cipherAccount = "system:serviceaccount:dispatch:envoy-broker"

// base is where every rig's clock starts.
var base = time.Date(2026, 12, 20, 6, 0, 0, 0, time.UTC)

// rig is a hub behind the real NATS auth service, which admits the reader as kind cipher with
// natsgrant.Cipher(), a static admin user that publishes GitHub's CI events as the webhook
// listener does, and a reader started on a fake clock.
type rig struct {
	server *testnats.Server
	url    string
	// admin is the static admin user's connection, and adminSeed its seed, which restart dials
	// again with: the fixture's connection does not outlive a server restart.
	admin     *nats.Conn
	adminSeed string
	clock     *clocktest.Fake
	registry  *metrics.Registry
	log       *logtest.Buffer
	reader    *Reader
	// gate is the relay the reader dials the hub through, which the test can shut, or nil where
	// the reader dials the hub itself (startRigOn).
	gate *gate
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

// startRigOn is startRig, whose reader dials the hub through a gate of the rig's own where gated
// (startGate), and the hub itself otherwise.
func startRigOn(t *testing.T, limit time.Duration, gated bool) *rig {
	t.Helper()
	keys := testnats.NewCalloutKeys(t)
	adminSeed, adminKey := testnats.User(t)
	server, url := testnats.StartWithCalloutServer(t, keys, testnats.StaticUser{NKey: adminKey, Publish: []string{">"}, Subscribe: []string{">"}})
	startAuthService(t, url, keys)
	admin, err := testnats.ConnectSeed(t, url, adminSeed)
	require.NoError(t, err)
	t.Cleanup(admin.Close)

	tokenFile := filepath.Join(t.TempDir(), "token")
	require.NoError(t, os.WriteFile(tokenFile, []byte(platformToken(cipherAccount, time.Now().Add(time.Hour))+"\n"), 0o600))
	credential, keeper := natscred.Service(natscred.ServiceFile(tokenFile, "BROKER_CIPHER_NATS_TOKEN_FILE"))
	r := &rig{server: server, url: url, admin: admin, adminSeed: adminSeed, clock: clocktest.New(base), registry: metrics.New(), log: &logtest.Buffer{},
		changes: make(chan Object, 1<<15)}
	dial := url
	if gated {
		r.gate = startGate(t, url)
		dial = r.gate.url
	}
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	r.reader, err = Start(ctx, Settings{
		URLs: []string{dial}, Credential: credential, Keeper: keeper, Name: "cipher/test",
		Limit: limit, Clock: r.clock, Metrics: r.registry, Log: slog.New(slog.NewTextHandler(r.log, nil)),
	})
	require.NoError(t, err)
	r.reader.OnChange(func(o Object) { r.changes <- o })
	r.awaitConnected(t)
	return r
}

// restarted waits for the reader to connect again after the test started the server again, and
// dials the admin user anew.
func (r *rig) restarted(t *testing.T) {
	t.Helper()
	r.awaitConnected(t)
	admin, err := testnats.ConnectSeed(t, r.url, r.adminSeed)
	require.NoError(t, err)
	t.Cleanup(admin.Close)
	r.admin = admin
}

// awaitConnected waits until the reader's own handlers say it is connected (Reader.connected), so
// the epoch of that connect has moved, and the hub has taken every subscription it sent before a
// flush: the server answers a PING after the SUBs before it.
func (r *rig) awaitConnected(t *testing.T) {
	t.Helper()
	testwait.Until(t, "the reader connected, its subscriptions taken", func() (string, bool) {
		if !r.reader.connected.Load() {
			return "the reader's handlers have not said it is connected; nats.go reads " + r.reader.Conn().Status().String(), false
		}
		if err := r.reader.Conn().Flush(); err != nil {
			return err.Error(), false
		}
		return "", true
	})
}

// gate is a TCP relay of the test's own between the reader and the hub. Open, it joins each
// connection it accepts to the hub. Shut (shutNow), it cuts every connection it joined, and holds
// each one it accepts from then on open, sending nothing, as a hub that took the connection and
// never sends its INFO; it names each such connection on held. A nats.go client that dials it then
// waits for that INFO under its connection's lock until its connect timeout, 2 s (nats.go's
// doReconnect holds the lock through createConn and processConnectInit).
type gate struct {
	url      string
	hub      string
	listener net.Listener
	held     chan struct{}

	mu    sync.Mutex
	shut  bool
	conns []net.Conn
}

// startGate starts a gate in front of the hub at hubURL, open, until the test ends.
func startGate(t *testing.T, hubURL string) *gate {
	t.Helper()
	hub, err := url.Parse(hubURL)
	require.NoError(t, err)
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	require.NoError(t, err)
	g := &gate{url: "nats://" + listener.Addr().String(), hub: hub.Host, listener: listener, held: make(chan struct{}, 64)}
	t.Cleanup(g.close)
	go g.serve()
	return g
}

func (g *gate) serve() {
	for {
		client, err := g.listener.Accept()
		if err != nil {
			return
		}
		go g.join(client)
	}
}

// join holds client open, sending nothing, where the gate is shut, and joins it to the hub
// otherwise, until either side ends.
func (g *gate) join(client net.Conn) {
	g.mu.Lock()
	shut := g.shut
	g.conns = append(g.conns, client)
	g.mu.Unlock()
	if shut {
		select {
		case g.held <- struct{}{}:
		default:
		}
		return
	}
	upstream, err := net.Dial("tcp", g.hub)
	if err != nil {
		_ = client.Close()
		return
	}
	g.mu.Lock()
	g.conns = append(g.conns, upstream)
	g.mu.Unlock()
	ended := sync.OnceFunc(func() {
		_ = upstream.Close()
		_ = client.Close()
	})
	go func() {
		defer ended()
		_, _ = io.Copy(upstream, client)
	}()
	defer ended()
	_, _ = io.Copy(client, upstream)
}

// shutNow shuts the gate: it cuts every connection it joined, and holds each it accepts from now.
func (g *gate) shutNow() {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.shut = true
	for _, conn := range g.conns {
		_ = conn.Close()
	}
	g.conns = nil
}

func (g *gate) close() {
	_ = g.listener.Close()
	g.mu.Lock()
	defer g.mu.Unlock()
	for _, conn := range g.conns {
		_ = conn.Close()
	}
	g.conns = nil
}

// startAuthService starts the real auth service in front of the hub at url, on keys, listing the
// reader's account as a cipher entry and reading each platform token unverified
// (readPlatformToken).
func startAuthService(t *testing.T, url string, keys testnats.CalloutKeys) {
	t.Helper()
	dir := t.TempDir()
	write := func(name, seed string) string {
		path := filepath.Join(dir, name)
		require.NoError(t, os.WriteFile(path, []byte(seed), 0o600))
		return path
	}
	listed, err := config.ParseNATSServices("cipher/-/*="+cipherAccount, boot.Settings{})
	require.NoError(t, err)
	service, err := natscallout.Start(t.Context(), natscallout.Settings{
		URLs:     []string{url},
		SeedFile: write("service.seed", keys.ServiceSeed), IssuerSeedFile: write("issuer.seed", keys.IssuerSeed),
		XKeySeedFile: write("xkey.seed", keys.XKeySeed), Services: listed,
	}, natscallout.Deps{
		ServiceToken: func(_ context.Context, raw string) (identity.Caller, error) { return readPlatformToken(raw) },
		Log:          slog.New(slog.NewTextHandler(&logtest.Buffer{}, nil)),
		Metrics:      natscallout.NewMetrics(metrics.New()),
	})
	require.NoError(t, err)
	t.Cleanup(service.Close)
	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
	defer cancel()
	require.NoError(t, service.Ready(ctx))
}

// platformToken is an unsigned JWT naming account, issued now and lapsing at expiry: the stub
// ServiceToken reads it, and natscred reads its expiry, neither verifying it.
func platformToken(account string, expiry time.Time) string {
	encode := func(v any) string {
		raw, _ := json.Marshal(v)
		return base64.RawURLEncoding.EncodeToString(raw)
	}
	return encode(map[string]string{"alg": "none"}) + "." +
		encode(map[string]any{"sub": account, "iat": time.Now().Unix(), "exp": expiry.Unix()}) + ".unsigned"
}

// readPlatformToken is the stub ServiceToken: the account, issue and expiry raw names, unverified.
func readPlatformToken(raw string) (identity.Caller, error) {
	parts := strings.Split(raw, ".")
	if len(parts) != 3 {
		return identity.Caller{}, errors.New("no JWT")
	}
	payload, err := base64.RawURLEncoding.DecodeString(parts[1])
	if err != nil {
		return identity.Caller{}, err
	}
	var claims struct {
		Sub      string `json:"sub"`
		Iat, Exp int64
	}
	if err := json.Unmarshal(payload, &claims); err != nil {
		return identity.Caller{}, fmt.Errorf("claims: %w", err)
	}
	account, err := config.ParseAccount("the platform token", claims.Sub, claims.Sub)
	if err != nil {
		return identity.Caller{}, err
	}
	return identity.Caller{Account: account, IssuedAt: time.Unix(claims.Iat, 0), Expiry: time.Unix(claims.Exp, 0)}, nil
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

// copyOf is GitHub's lane's copy of a delivery, its body whole, on
// notifications.github.<owner>.<repo>.ci.<event>.<token>, where token is the delivery's action, or
// a status's state, as cybermonklabs/legion#10994's contracts.GithubCICopy publishes it.
func copyOf(t *testing.T, eventName, token string, body map[string]any) event {
	t.Helper()
	item := lane(t, eventName, body).item
	owner, repo, _ := strings.Cut(nestedRepo(body), "/")
	item.Topic = contracts.GithubSubject(owner, repo, "ci."+eventName+"."+token)
	item.DedupeKey = "github-ci." + item.SourceEventID
	return event{subject: item.Topic, item: item}
}

// copyMarker is GitHub's lane's marker of a delivery whose copy the hub cannot take whole: marker
// is its payload.
func copyMarker(t *testing.T, eventName, token string, marker contracts.GithubCIMarker) event {
	t.Helper()
	payload, err := json.Marshal(marker)
	require.NoError(t, err)
	owner, repo, _ := strings.Cut(marker.Repository, "/")
	subject := contracts.GithubSubject(owner, repo, "ci."+eventName+"."+token)
	return event{subject: subject, item: contracts.Envelope{EventID: "event-id", Source: "github", SourceEventID: marker.Delivery,
		Topic: subject, DedupeKey: "github-ci." + marker.Delivery, IssuedAt: contracts.NowMillis(), PayloadSummary: "marker", Payload: string(payload), TraceID: "trace-id"}}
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

// stall blocks the delivery of the CI lane's workflow_run subscription in a change hook, on run 1
// of acme/stall, and returns once it is blocked, with the release, which may run more than once.
// While it holds, every workflow_run the CI lane carries waits in nats.go's pending list, which
// counts the stalled delivery until its callback returns (nats.go's waitForMsgs), so the
// pendingMessages-th message published after the stall is the first nats.go drops.
func (r *rig) stall(t *testing.T) (release func()) {
	t.Helper()
	held, blocked := make(chan struct{}), make(chan struct{})
	r.reader.OnChange(func(o Object) {
		if o == (Object{Repo: "acme/stall", Kind: KindRun, ID: "1"}) {
			close(blocked)
			<-held
		}
	})
	r.publish(t, lane(t, contracts.GithubWorkflowRun, runBody("acme/stall", 1, 1, "requested", base)))
	testwait.Receive(t, "the stalled delivery", blocked)
	var once sync.Once
	release = func() { once.Do(func() { close(held) }) }
	t.Cleanup(release)
	return release
}

// flood publishes n workflow_run deliveries of acme/flood on the CI lane, runs 1 to n.
func (r *rig) flood(t *testing.T, n int) {
	t.Helper()
	for id := int64(1); id <= int64(n); id++ {
		e := lane(t, contracts.GithubWorkflowRun, runBody("acme/flood", id, 1, "requested", base))
		data, err := json.Marshal(e.item)
		require.NoError(t, err)
		require.NoError(t, r.admin.Publish(e.subject, data))
	}
	require.NoError(t, r.admin.Flush())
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
	cid, err := r.reader.Conn().GetClientID()
	require.NoError(t, err)
	response, err := http.Get(r.server.MonitorURL() + "/connz?auth=1&subs=1&cid=" + strconv.FormatUint(cid, 10))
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
