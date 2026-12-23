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
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/envoy/natsgrant"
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
	Machine           string                         `json:"machine"`
	Listener          natsGrant                      `json:"listener"`
	Sessions          natsGrant                      `json:"sessions"`
	Dispatch          natsGrant                      `json:"dispatch"`
	EngineMonitor     natsGrant                      `json:"engine_monitor"`
	EngineCredentials map[string]rigEngineCredential `json:"engine_credentials"`
	Revision          string                         `json:"revision"`
}

type rigEngineCredential struct {
	Session string `json:"session"`
	Scope   string `json:"scope"`
}

type natsGrant struct {
	Publish   natsRules `json:"publish"`
	Subscribe natsRules `json:"subscribe"`
}

type natsRules struct {
	Allow []string `json:"allow,omitempty"`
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
	if grants.Revision != testenvoy.PinnedGrantsRevision {
		t.Fatalf("%s names the rig's grants %s, read at revision %q, not at %s (%s), the release production renders its users with",
			rigGrantsEnv, path, grants.Revision, testenvoy.PinnedGrantsRevision, testenvoy.PinnedGrantsRelease)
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

func daemonGrant(grant natsgrant.Permissions) natsGrant {
	return natsGrant{
		Publish:   natsRules{Allow: grant.Publish, Deny: grant.PublishDeny},
		Subscribe: natsRules{Allow: grant.Subscribe, Deny: grant.SubscribeDeny},
	}
}

var everything = natsGrant{Publish: natsRules{Allow: []string{">"}}, Subscribe: natsRules{Allow: []string{">"}}}

type rigNATS struct {
	t                 *testing.T
	binary            string
	dir               string
	grants            rigGrants
	daemonPermissions natsGrant

	host             string
	monitorPort      int
	url, dispatchURL string

	listenerSeedFile, daemonSeedFile           string
	adminSeed                                  string
	dispatchPassword                           string
	fixturePassword                            string
	sessionPublic                              string
	listenerPublic, daemonPublic               string
	adminPublic                                string
	engineMonitorSeedFile, engineMonitorPublic string

	log    string
	cmd    *exec.Cmd
	exited chan struct{}

	js jetstream.JetStream
}

func startRigNATS(t *testing.T, binary string, grants rigGrants, logDir string) *rigNATS {
	return startRigNATSWithDaemonGrant(t, binary, grants, logDir, natsgrant.Daemon())
}

func startRigNATSWithDaemonGrant(t *testing.T, binary string, grants rigGrants, logDir string, permissions natsgrant.Permissions) *rigNATS {
	t.Helper()
	n := &rigNATS{t: t, binary: binary, dir: t.TempDir(), grants: grants, log: filepath.Join(logDir, "nats.log"), daemonPermissions: daemonGrant(permissions),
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
	if len(grants.EngineMonitor.Subscribe.Allow) > 0 {
		var seed string
		seed, n.engineMonitorPublic = testnkeys.User(t)
		n.engineMonitorSeedFile = filepath.Join(n.dir, "engine-monitor.seed")
		writeProofFile(t, n.engineMonitorSeedFile, seed+"\n")
	}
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
	b.WriteString(user("the daemon's own user at this head", nkey(n.daemonPublic, n.daemonPermissions)))
	b.WriteString(user("Dispatch's user: core.DispatchPermissions("+n.grants.Machine+") at "+n.grants.Revision,
		map[string]any{"user": "dispatch", "password": n.dispatchPassword, "permissions": n.grants.Dispatch}))
	b.WriteString(user("the rig's own reads, which no process under test is handed", nkey(n.adminPublic, everything)))
	b.WriteString(user("the provisioning of the buckets a listener copies (provisionCopiedBuckets), which no process under test is handed",
		map[string]any{"user": "fixture", "password": n.fixturePassword, "permissions": everything}))
	b.WriteString(user("members: core.SessionPermissions at "+n.grants.Revision+", the no_auth_user every session that presents no credential is", nkey(n.sessionPublic, n.grants.Sessions)))
	if n.engineMonitorPublic != "" {
		b.WriteString(user("the engine tap's read-only monitor", nkey(n.engineMonitorPublic, n.grants.EngineMonitor)))
	}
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
	address := strings.TrimPrefix(n.url, "nats://")
	cmd := exec.Command(testbuild.EnvoyBinary(t, "./internal/testnats/cmd/fixturebuckets"))
	cmd.Env = []string{"PATH=" + os.Getenv("PATH"),
		"FIXTUREBUCKETS_URL=nats://fixture:" + url.QueryEscape(n.fixturePassword) + "@" + address}
	if output, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("fixturebuckets could not provision the rig's nats-server with the buckets a listener copies: %v\n%s", err, output)
	}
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
