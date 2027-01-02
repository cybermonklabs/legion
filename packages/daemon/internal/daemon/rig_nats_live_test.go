//go:build e2e

package daemon

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/envoy/natsgrant"
	"github.com/sjawhar/envoy/topology"
	"github.com/sjawhar/legion/daemon/internal/natsauth"
	"github.com/sjawhar/legion/daemon/internal/testbuild"
	"github.com/sjawhar/legion/daemon/internal/testenvoy"
	"github.com/sjawhar/legion/daemon/internal/testlog"
	"github.com/sjawhar/legion/daemon/internal/testnkeys"
	"github.com/sjawhar/legion/daemon/internal/testport"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

const (
	rigGrantsEnv  = "LEGION_E2E_RIG_GRANTS"
	rigNATSBinEnv = "LEGION_E2E_NATS_BIN"
)

type rigGrants struct {
	Machine  string    `json:"machine"`
	Listener natsGrant `json:"listener"`
	Sessions natsGrant `json:"sessions"`
	Dispatch natsGrant `json:"dispatch"`
	Revision string    `json:"revision"`
}

type natsGrant struct {
	Publish   natsRules `json:"publish"`
	Subscribe natsRules `json:"subscribe"`
}

type natsRules struct {
	Allow []string `json:"allow"`
	Deny  []string `json:"deny,omitempty"`
}

func readRigGrants(t *testing.T, path string) rigGrants {
	t.Helper()
	body, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("%s names the rig's grants %s, which cannot be read: %v", rigGrantsEnv, path, err)
	}
	var grants rigGrants
	if err := json.Unmarshal(body, &grants); err != nil {
		t.Fatalf("%s names the rig's grants %s, which is not their JSON: %v", rigGrantsEnv, path, err)
	}
	want, release := testenvoy.PinnedGrantsRevision, testenvoy.PinnedGrantsRelease
	if os.Getenv("LIVE_RIG_GRANTS") == "checkout" {
		// scripts/e2e/lib/live-rig.sh rendered the checkout's own grants for a candidate whose Dispatch
		// needs rights no released envoy-infra grants yet.
		want, release = os.Getenv("LEGION_E2E_RIG_GRANTS_REVISION"), "the checkout's own grants"
		if len(want) != 40 {
			t.Fatalf("LIVE_RIG_GRANTS=checkout names no full grants revision in LEGION_E2E_RIG_GRANTS_REVISION (%q)", want)
		}
	}
	if grants.Revision != want {
		t.Fatalf("%s names the rig's grants %s, read at revision %q, not at %s (%s), the release production renders its users with",
			rigGrantsEnv, path, grants.Revision, want, release)
	}
	if grants.Machine == "" {
		t.Fatalf("%s names the rig's grants %s, which name no machine for the listener's set", rigGrantsEnv, path)
	}
	for _, set := range []struct {
		name  string
		grant natsGrant
	}{{"listener", grants.Listener}, {"sessions", grants.Sessions}, {"dispatch", grants.Dispatch}} {
		if len(set.grant.Publish.Allow) == 0 || len(set.grant.Subscribe.Allow) == 0 {
			t.Fatalf("%s names the rig's grants %s, which give the %s user no publish or no subscribe entry; nats-server reads an empty allow list as every subject",
				rigGrantsEnv, path, set.name)
		}
	}
	return grants
}

func (g rigGrants) outboxMachine() string {
	if slices.Contains(g.Dispatch.Subscribe.Allow, natsgrant.DispatchReplyPrefix(g.Machine)+".>") {
		return g.Machine
	}
	return ""
}

func daemonGrant() natsGrant {
	grant := natsgrant.Daemon()
	return natsGrant{
		Publish:   natsRules{Allow: grant.Publish, Deny: grant.PublishDeny},
		Subscribe: natsRules{Allow: grant.Subscribe, Deny: grant.SubscribeDeny},
	}
}

var everything = natsGrant{Publish: natsRules{Allow: []string{">"}}, Subscribe: natsRules{Allow: []string{">"}}}

type rigNATS struct {
	t      *testing.T
	binary string
	dir    string
	grants rigGrants

	host                         string
	monitorPort                  int
	url, dispatchURL, fixtureURL string

	listenerSeedFile, daemonSeedFile string
	adminSeed                        string
	dispatchPassword                 string
	fixturePassword                  string
	sessionPublic                    string
	listenerPublic, daemonPublic     string
	adminPublic                      string

	log    string
	cmd    *exec.Cmd
	exited chan struct{}

	js jetstream.JetStream
}

func startRigNATS(t *testing.T, binary string, grants rigGrants, logDir string) *rigNATS {
	t.Helper()
	n := &rigNATS{t: t, binary: binary, dir: t.TempDir(), grants: grants, log: filepath.Join(logDir, "nats.log"),
		host: testport.LoopbackIP().String()}
	var listenerSeed, daemonSeed string
	listenerSeed, n.listenerPublic = testnkeys.User(t)
	daemonSeed, n.daemonPublic = testnkeys.User(t)
	n.adminSeed, n.adminPublic = testnkeys.User(t)
	_, n.sessionPublic = testnkeys.User(t)
	n.dispatchPassword = strings.ToLower(randomSuffix(t)) + strings.ToLower(randomSuffix(t))
	n.fixturePassword = strings.ToLower(randomSuffix(t)) + strings.ToLower(randomSuffix(t))
	n.listenerSeedFile = filepath.Join(n.dir, "listener.seed")
	n.daemonSeedFile = filepath.Join(n.dir, "daemon.seed")
	writeProofFile(t, n.listenerSeedFile, listenerSeed+"\n")
	writeProofFile(t, n.daemonSeedFile, daemonSeed+"\n")
	if err := os.MkdirAll(filepath.Join(n.dir, "store"), 0o700); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(n.end)
	n.start()
	return n
}

func (n *rigNATS) configuration() string {
	user := func(comment string, entry map[string]any) string {
		body, err := marshalNoEscape(entry)
		if err != nil {
			n.t.Fatalf("encode the %s user: %v", comment, err)
		}
		return "    # " + comment + "\n    " + body + "\n"
	}
	nkey := func(key string, grant natsGrant) map[string]any {
		return map[string]any{"nkey": key, "permissions": grant}
	}
	var b strings.Builder
	b.WriteString("# Written by packages/daemon/internal/daemon/rig_nats_live_test.go.\n")
	fmt.Fprintf(&b, "server_name: legion-rig\nlisten: %s\nhttp: %s\n", net.JoinHostPort(n.host, "-1"), net.JoinHostPort(n.host, "-1"))
	fmt.Fprintf(&b, "jetstream {\n  store_dir: %q\n}\n", filepath.Join(n.dir, "store"))
	b.WriteString("authorization {\n  users = [\n")
	b.WriteString(user("the listener's own user: core.ListenerHostPermissions("+n.grants.Machine+") at "+n.grants.Revision, nkey(n.listenerPublic, n.grants.Listener)))
	b.WriteString(user("the daemon's own user: natsgrant.Daemon at this head", nkey(n.daemonPublic, daemonGrant())))
	b.WriteString(user("Dispatch's user: core.DispatchPermissions("+n.grants.Machine+") at "+n.grants.Revision,
		map[string]any{"user": "dispatch", "password": n.dispatchPassword, "permissions": n.grants.Dispatch}))
	b.WriteString(user("the rig's own reads, which no process under test is handed", nkey(n.adminPublic, everything)))
	b.WriteString(user("the fixture login provisions the operator-managed buckets (provisionCopiedBuckets) and ClickHouse's durable. No process under test receives it",
		map[string]any{"user": "fixture", "password": n.fixturePassword, "permissions": everything}))
	b.WriteString(user("members: core.SessionPermissions at "+n.grants.Revision+", the no_auth_user every session that presents no credential is", nkey(n.sessionPublic, n.grants.Sessions)))
	b.WriteString("  ]\n}\n")
	fmt.Fprintf(&b, "no_auth_user: %q\n", n.sessionPublic)
	return b.String()
}

func marshalNoEscape(value any) (string, error) {
	var b strings.Builder
	encoder := json.NewEncoder(&b)
	encoder.SetEscapeHTML(false)
	if err := encoder.Encode(value); err != nil {
		return "", err
	}
	return strings.TrimSpace(b.String()), nil
}

var (
	natsClientPort  = regexp.MustCompile(`Listening for client connections on \S+:(\d+)`)
	natsMonitorPort = regexp.MustCompile(`Starting http monitor on \S+:(\d+)`)
)

func (n *rigNATS) start() {
	t := n.t
	t.Helper()
	config := filepath.Join(n.dir, "nats-server.conf")
	writeProofFile(t, config, n.configuration())
	logFile, err := os.OpenFile(n.log, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o600)
	if err != nil {
		t.Fatalf("open the nats-server's log %s: %v", n.log, err)
	}
	output := &testlog.Buffer{}
	cmd := exec.Command(n.binary, "-c", config)
	cmd.Stdout = io.MultiWriter(logFile, output)
	cmd.Stderr = cmd.Stdout
	if err := cmd.Start(); err != nil {
		logFile.Close()
		t.Fatalf("start %s: %v", n.binary, err)
	}
	exited := make(chan struct{})
	go func() {
		_ = cmd.Wait()
		logFile.Close()
		close(exited)
	}()
	n.cmd, n.exited = cmd, exited
	gone := false
	ready := testwait.Holds(60*time.Second, 100*time.Millisecond, func() bool {
		select {
		case <-exited:
			gone = true
			return true
		default:
		}
		return strings.Contains(output.String(), "Server is ready")
	})
	text := output.String()
	switch {
	case gone && !strings.Contains(text, "Server is ready"):
		t.Fatalf("the nats-server exited at startup; its log %s:\n%s", n.log, text)
	case !ready:
		t.Fatalf("the nats-server was not ready within 60s; its log %s:\n%s", n.log, text)
	}
	port := portIn(t, natsClientPort, text, n.log)
	n.monitorPort = portIn(t, natsMonitorPort, text, n.log)
	address := net.JoinHostPort(n.host, strconv.Itoa(port))
	n.url = "nats://" + address
	n.dispatchURL = "nats://dispatch:" + url.QueryEscape(n.dispatchPassword) + "@" + address
	n.fixtureURL = "nats://fixture:" + url.QueryEscape(n.fixturePassword) + "@" + address
	admin, err := natsauth.Connect([]string{n.url}, n.adminSeed, "legion-rig harness",
		nats.Timeout(10*time.Second), natsauth.ReconnectForever())
	if err != nil {
		t.Fatalf("connect the rig's harness user: %v", err)
	}
	t.Cleanup(admin.Close)
	if n.js, err = jetstream.New(admin); err != nil {
		t.Fatalf("open JetStream as the harness: %v", err)
	}
}

func (n *rigNATS) end() {
	if n.cmd == nil {
		return
	}
	select {
	case <-n.exited:
		return
	default:
	}
	_ = n.cmd.Process.Signal(os.Interrupt)
	select {
	case <-n.exited:
	case <-time.After(15 * time.Second):
		_ = n.cmd.Process.Kill()
		<-n.exited
	}
}

func (n *rigNATS) provisionCopiedBuckets() {
	t := n.t
	t.Helper()
	cmd := exec.Command(testbuild.EnvoyBinary(t, "./internal/testnats/cmd/fixturebuckets"))
	cmd.Env = []string{"PATH=" + os.Getenv("PATH"), "FIXTUREBUCKETS_URL=" + n.fixtureURL}
	if output, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("fixturebuckets could not provision the rig's nats-server with the operator-managed buckets: %v\n%s", err, output)
	}
	if os.Getenv("CONTROLLER_INBOUND_FEED_RECEIPTS") != "off" {
		n.provisionFeedReceipts()
	}
	n.readFeedReceiptProbe()
}

// provisionFeedReceipts creates the controller feed receipt stream from the topology declaration, as the topology
// job does in production (Task E, INFRA-9487 plan, production-intended settings: the receipt stream is present).
func (n *rigNATS) provisionFeedReceipts() {
	t := n.t
	t.Helper()
	for _, row := range topology.Declared() {
		if row.Name() != topology.ControllerFeedReceiptsStream {
			continue
		}
		declared := row.Config()
		declared.Replicas = 1
		body, err := json.Marshal(declared)
		if err != nil {
			t.Fatal(err)
		}
		var cfg jetstream.StreamConfig
		if err := json.Unmarshal(body, &cfg); err != nil {
			t.Fatal(err)
		}
		ctx, cancel := context.WithTimeout(testwait.Context(t), 10*time.Second)
		defer cancel()
		stream, err := n.js.CreateStream(ctx, cfg)
		if err != nil {
			t.Fatalf("create %s from its topology declaration: %v", topology.ControllerFeedReceiptsStream, err)
		}
		info, err := stream.Info(ctx)
		if err != nil {
			t.Fatalf("read back %s: %v", topology.ControllerFeedReceiptsStream, err)
		}
		t.Logf("production-intended settings: created %s subjects=%v max_msgs_per_subject=%d",
			info.Config.Name, info.Config.Subjects, info.Config.MaxMsgsPerSubject)
		return
	}
	t.Fatalf("the topology declares no %s", topology.ControllerFeedReceiptsStream)
}

// readFeedReceiptProbe reads the receipt stream back at rig start and round-trips one probe receipt through it, so a
// rig without ENVOY_CONTROLLER_FEED_RECEIPTS fails here (Task E gate-layer control: CONTROLLER_INBOUND_FEED_RECEIPTS=off
// must fail at this receipt read).
func (n *rigNATS) readFeedReceiptProbe() {
	t := n.t
	t.Helper()
	ctx, cancel := context.WithTimeout(testwait.Context(t), 10*time.Second)
	defer cancel()
	stream, err := n.js.Stream(ctx, topology.ControllerFeedReceiptsStream)
	if err != nil {
		t.Fatalf("receipt read: %s is not readable at rig start: %v", topology.ControllerFeedReceiptsStream, err)
	}
	subject := topology.ControllerFeedReceiptPrefix + "task-e-probe"
	ack, err := n.js.Publish(ctx, subject, []byte(`{"task_e":"receipt-stream-probe"}`), jetstream.WithExpectStream(topology.ControllerFeedReceiptsStream))
	if err != nil {
		t.Fatalf("receipt read: publish the probe receipt %s: %v", subject, err)
	}
	msg, err := stream.GetLastMsgForSubject(ctx, subject)
	if err != nil || msg.Sequence != ack.Sequence {
		t.Fatalf("receipt read: read back the probe receipt %s: sequence %d, published %d: %v", subject, msgSequence(msg), ack.Sequence, err)
	}
	t.Logf("production-intended settings: receipt read of %s returned probe sequence %d", topology.ControllerFeedReceiptsStream, msg.Sequence)
}

func msgSequence(msg *jetstream.RawStreamMsg) uint64 {
	if msg == nil {
		return 0
	}
	return msg.Sequence
}

type rigConnz struct {
	Name string `json:"name"`
	User string `json:"authorized_user"`
}

func (n *rigNATS) connections() []rigConnz {
	n.t.Helper()
	response, err := http.Get("http://" + net.JoinHostPort(n.host, strconv.Itoa(n.monitorPort)) + "/connz?auth=true&limit=1024")
	if err != nil {
		n.t.Fatalf("read /connz: %v", err)
	}
	defer response.Body.Close()
	if response.StatusCode != http.StatusOK {
		n.t.Fatalf("read /connz: %s", response.Status)
	}
	var connz struct {
		Connections []rigConnz `json:"connections"`
	}
	if err := json.NewDecoder(response.Body).Decode(&connz); err != nil {
		n.t.Fatalf("decode /connz: %v", err)
	}
	return connz.Connections
}

func (n *rigNATS) userOf(c rigConnz) string {
	switch c.User {
	case n.listenerPublic:
		return "listener"
	case n.daemonPublic:
		return "daemon"
	case n.adminPublic:
		return "harness"
	case n.sessionPublic:
		return "members"
	case "dispatch":
		return "dispatch"
	}
	return "unknown(" + c.User + ")"
}

func (n *rigNATS) storedOn(subject string) []storedMessage {
	n.t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	stream, err := n.js.Stream(ctx, "ENVOY_NOTIFICATIONS")
	if err != nil {
		n.t.Fatalf("open the stream: %v", err)
	}
	info, err := stream.Info(ctx, jetstream.WithSubjectFilter(subject))
	if err != nil {
		n.t.Fatalf("read the stream: %v", err)
	}
	var want uint64
	for _, count := range info.State.Subjects {
		want += count
	}
	if want == 0 {
		return nil
	}
	consumer, err := stream.OrderedConsumer(ctx, jetstream.OrderedConsumerConfig{
		FilterSubjects: []string{subject}, DeliverPolicy: jetstream.DeliverAllPolicy,
		InactiveThreshold: 30 * time.Second,
	})
	if err != nil {
		n.t.Fatalf("read %s: %v", subject, err)
	}
	var stored []storedMessage
	for uint64(len(stored)) < want {
		batch, err := consumer.Fetch(int(want)-len(stored), jetstream.FetchMaxWait(10*time.Second))
		if err != nil {
			n.t.Fatalf("fetch %s: %v", subject, err)
		}
		got := 0
		for msg := range batch.Messages() {
			got++
			meta, err := msg.Metadata()
			if err != nil {
				n.t.Fatalf("read a stored message's metadata: %v", err)
			}
			stored = append(stored, storedMessage{at: meta.Timestamp, seq: meta.Sequence.Stream, data: append([]byte(nil), msg.Data()...)})
		}
		if err := batch.Error(); err != nil && got == 0 {
			n.t.Fatalf("fetch %s: %v", subject, err)
		}
	}
	return stored
}

type storedMessage struct {
	at   time.Time
	seq  uint64
	data []byte
}

func portIn(t *testing.T, pattern *regexp.Regexp, text, log string) int {
	t.Helper()
	match := pattern.FindStringSubmatch(text)
	if match == nil {
		t.Fatalf("the nats-server's log %s names no port matching %s:\n%s", log, pattern, text)
	}
	port, err := strconv.Atoi(match[1])
	if err != nil {
		t.Fatal(err)
	}
	return port
}
