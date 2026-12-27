//go:build natslive

package realhub_test

import (
	"bytes"
	"crypto/rand"
	"encoding/json"
	"flag"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"testing"
	"testing/synctest"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/stretchr/testify/require"

	command "github.com/sjawhar/envoy/infra/topology"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testnats/processhub"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/natscred"
	"github.com/sjawhar/envoy/natsgrant"
	"github.com/sjawhar/envoy/testcheckout"
	"github.com/sjawhar/envoy/topology"
)

var (
	serverPath   = flag.String("nats-server", "", "Bazel data path of nats-server 2.15.4")
	infraPath    = flag.String("envoy-infra", "", "Bazel data path of envoy-infra")
	calloutPath  = flag.String("calloutd", "", "Bazel data path of calloutd")
	receiverPath = flag.String("envoy-intake-receiver", "", "Bazel data path of envoy-intake-receiver")
)

type binaries struct{ server, infra, callout string }

func bazelBinary(t *testing.T, flagName, path string) string {
	t.Helper()
	require.NotEmpty(t, path, "this test runs only under Bazel: -%s must name its data binary", flagName)
	path = testcheckout.Runfile(path)
	info, err := os.Stat(path)
	require.NoError(t, err, "this test runs only under Bazel: -%s data binary %s", flagName, path)
	require.False(t, info.IsDir(), "-%s names a directory", flagName)
	require.NotZero(t, info.Mode()&0o111, "-%s data binary is not executable", flagName)
	return path
}

type identity struct {
	name   string
	seeded bool
}

func service(name string) identity { return identity{name: name} }
func user(name string) identity    { return identity{name: name, seeded: true} }
func (id identity) String() string {
	if id.seeded {
		return "static user " + id.name
	}
	return id.name + " service"
}

var serviceKinds = []string{"topology", "jsread", "listener", "webhook-listener", "dispatch", "daemon"}

const (
	jsAPI         = "$JS.API."
	dispatchHost  = "realhub-dispatch"
	webhookHost   = "realhub-webhook-listener"
	createSubject = jsAPI + "CONSUMER.CREATE." + topology.CIEventsStream + "." + topology.ClickHouseCIDurable + "." + topology.CIEventsSubjects
	pullSubject   = jsAPI + "CONSUMER.MSG.NEXT." + topology.CIEventsStream + "." + topology.ClickHouseCIDurable
	directSubject = jsAPI + "DIRECT.GET." + topology.CIEventsStream
	getSubject    = jsAPI + "STREAM.MSG.GET." + topology.CIEventsStream
	deleteSubject = jsAPI + "CONSUMER.DELETE." + topology.CIEventsStream + "." + topology.ClickHouseCIDurable
)

type hub struct {
	*processhub.Hub
	infra  string
	dir    string
	seeds  map[string]string
	tokens map[string]string
}

func newHub(t *testing.T, bin binaries, cutConsumerCreate bool) *hub {
	t.Helper()
	h := &hub{infra: bin.infra, dir: t.TempDir(), seeds: map[string]string{}, tokens: map[string]string{}}
	keys := testnats.NewCalloutKeys(t)
	seededGrant := natsgrant.Topology()
	if cutConsumerCreate {
		before := len(seededGrant.Publish)
		seededGrant.Publish = slices.DeleteFunc(seededGrant.Publish, func(subject string) bool {
			return strings.HasPrefix(subject, jsAPI+"CONSUMER.CREATE.")
		})
		require.Less(t, len(seededGrant.Publish), before, "the seeded-user control must actually cut CONSUMER.CREATE")
	}
	grants := []struct {
		name  string
		grant natsgrant.Permissions
	}{
		{"admin", natsgrant.Permissions{Publish: []string{">"}, Subscribe: []string{">"}}},
		{"topology", seededGrant},
	}
	var users []testnats.StaticUser
	var adminSeed string
	for _, row := range grants {
		require.Empty(t, row.grant.PublishDeny, "StaticUser cannot render a deny list")
		require.Empty(t, row.grant.SubscribeDeny, "StaticUser cannot render a deny list")
		seed, public := testnats.User(t)
		path := filepath.Join(h.dir, row.name+".seed")
		require.NoError(t, os.WriteFile(path, []byte(seed), 0o600))
		h.seeds[row.name] = path
		if row.name == "admin" {
			adminSeed = seed
		}
		users = append(users, testnats.StaticUser{NKey: public, Publish: row.grant.Publish, Subscribe: row.grant.Subscribe})
	}
	require.NoError(t, os.Mkdir(filepath.Join(h.dir, "tokens"), 0o700))
	for _, kind := range append(slices.Clone(serviceKinds), "unlisted") {
		path := filepath.Join(h.dir, "tokens", account(kind))
		require.NoError(t, os.WriteFile(path, []byte(rand.Text()+"\n"), 0o600))
		h.tokens[kind] = path
	}
	h.Hub = processhub.Start(t, processhub.Config{
		Binaries:      processhub.Binaries{Server: bin.server, Calloutd: bin.callout},
		Name:          "realhub",
		Keys:          keys,
		Authorization: testnats.CalloutAuthorization(keys, users...),
		AdminSeed:     adminSeed,
	})
	return h
}

func account(kind string) string { return "system:serviceaccount:realhub:" + kind }

func (h *hub) startCallout(t *testing.T, omitTopology bool) {
	t.Helper()
	var entries []string
	for _, kind := range serviceKinds {
		if omitTopology && kind == "topology" {
			continue
		}
		machine := "-"
		switch kind {
		case "listener":
			machine = "realhub-" + kind
		case "webhook-listener":
			machine = webhookHost
		case "dispatch":
			machine = dispatchHost
		}
		entries = append(entries, kind+"/"+machine+"/*="+account(kind))
	}
	args := []string{"-services", strings.Join(entries, " "), "-service-tokens", filepath.Join(h.dir, "tokens")}
	require.NoError(t, h.StartCallout(t, args...))
}

func (h *hub) metaLeader(t *testing.T, from int) string {
	t.Helper()
	var info struct {
		Meta struct {
			Leader string
		} `json:"meta_cluster"`
	}
	require.NoError(t, h.Monitor(from, "/jsz", &info))
	require.NotEmpty(t, info.Meta.Leader, "member n%d's /jsz names no meta leader", from+1)
	return info.Meta.Leader
}

func (h *hub) follower(t *testing.T) int {
	t.Helper()
	leader := h.metaLeader(t, 0)
	for i := range h.Monitors {
		if fmt.Sprintf("n%d", i+1) != leader {
			return i
		}
	}
	t.Fatalf("every member is the meta leader %s", leader)
	return -1
}

func (h *hub) stop(t *testing.T, i int) (continueAfter func(time.Duration)) {
	t.Helper()
	process := h.Members[i].Cmd.Process
	require.NoError(t, process.Signal(syscall.SIGSTOP))
	t.Logf("$ kill -STOP <member n%d>", i+1)
	var continued sync.Once
	resume := func() {
		continued.Do(func() {
			if err := process.Signal(syscall.SIGCONT); err != nil {
				t.Errorf("continue member n%d: %v", i+1, err)
				return
			}
			t.Logf("$ kill -CONT <member n%d>", i+1)
		})
	}
	var mu sync.Mutex
	var timer *time.Timer
	t.Cleanup(func() {
		mu.Lock()
		if timer != nil {
			timer.Stop()
		}
		mu.Unlock()
		resume()
	})
	return func(d time.Duration) {
		mu.Lock()
		defer mu.Unlock()
		if timer == nil {
			t.Logf("member n%d continues in %s", i+1, d)
			timer = time.AfterFunc(d, resume)
		}
	}
}

func (h *hub) reloadPoolSize(t *testing.T, i, size int) {
	t.Helper()
	pooled := func(member int) ([]uint64, error) {
		routes, err := h.Routes(member, "")
		var rids []uint64
		for _, route := range routes {
			if route.RemoteName == fmt.Sprintf("n%d", i+1) && route.Account == "" {
				rids = append(rids, route.Rid)
			}
		}
		return rids, err
	}
	before := map[int][]uint64{}
	for member := range h.Monitors {
		if member == i {
			continue
		}
		rids, err := pooled(member)
		require.NoError(t, err)
		before[member] = rids
	}
	held, err := os.ReadFile(h.Confs[i])
	require.NoError(t, err)
	conf := strings.Replace(string(held), "cluster {\n", fmt.Sprintf("cluster {\n  pool_size: %d\n", size), 1)
	require.NotEqual(t, string(held), conf, "member n%d's configuration holds no cluster block", i+1)
	require.NoError(t, os.WriteFile(h.Confs[i], []byte(conf), 0o600))
	t.Logf("$ kill -HUP <member n%d>, its cluster block now naming pool_size: %d", i+1, size)
	require.NoError(t, h.Members[i].Cmd.Process.Signal(syscall.SIGHUP))
	h.Members[i].WaitForOutput(t, "Reloaded server configuration")
	for member := range before {
		testwait.Until(t, fmt.Sprintf("member n%d's %d pooled routes to n%d registered again", member+1, size, i+1), func() (string, bool) {
			rids, err := pooled(member)
			if err != nil {
				return err.Error(), false
			}
			again := len(rids) == size && !slices.ContainsFunc(rids, func(rid uint64) bool { return slices.Contains(before[member], rid) })
			return fmt.Sprintf("pooled routes %v, %v before the reload", rids, before[member]), again
		})
	}
}

type probe struct {
	conn   *nats.Conn
	id     identity
	inbox  string
	errors chan error
}

func (h *hub) open(t *testing.T, id identity) *probe {
	t.Helper()
	return h.connect(t, id, h.URLs[0])
}

func (h *hub) connect(t *testing.T, id identity, server string) *probe {
	t.Helper()
	p := &probe{id: id, inbox: "_INBOX", errors: make(chan error, 64)}
	switch id.name {
	case "topology":
		p.inbox = natsgrant.TopologyInbox
	case "jsread":
		p.inbox = natsgrant.JSReadInbox
	}
	opts := []nats.Option{nats.Name(t.Name() + "/" + id.String()),
		nats.CustomInboxPrefix(p.inbox), nats.ErrorHandler(func(_ *nats.Conn, _ *nats.Subscription, err error) { p.errors <- err })}
	if id.seeded {
		option, err := nats.NkeyOptionFromSeed(h.seeds[id.name])
		require.NoError(t, err)
		opts = append(opts, option)
	} else {
		token, err := os.ReadFile(h.tokens[id.name])
		require.NoError(t, err)
		opts = append(opts, nats.UserInfo(natscred.ServiceUser, strings.TrimSpace(string(token))))
	}
	var err error
	p.conn, err = testnats.ConnectSeed(t, server, "", opts...)
	require.NoError(t, err, "connect as %s with inbox %s", id, p.inbox)
	t.Cleanup(p.conn.Close)
	t.Logf("$ NATS connect %s as %s, inbox %s", server, id, p.inbox)
	return p
}

func body(t *testing.T, value any) []byte {
	t.Helper()
	if value == nil {
		return nil
	}
	if data, raw := value.([]byte); raw {
		return data
	}
	data, err := json.Marshal(value)
	require.NoError(t, err)
	return data
}

func (p *probe) request(t *testing.T, subject string, value any) *nats.Msg {
	t.Helper()
	data := body(t, value)
	t.Logf("$ NATS request as %s, inbox %s: %s %s", p.id, p.inbox, subject, data)
	msg, err := p.conn.RequestWithContext(testwait.Context(t), subject, data)
	require.NoError(t, err, "%s request to %s", p.id, subject)
	t.Logf("reply subject=%s reply=%s headers=%v\n%s", msg.Subject, msg.Reply, msg.Header, msg.Data)
	return msg
}

func (p *probe) api(t *testing.T, subject string, value, into any) {
	t.Helper()
	msg := p.request(t, subject, value)
	var answer struct {
		Error *json.RawMessage `json:"error"`
	}
	require.NoError(t, json.Unmarshal(msg.Data, &answer))
	require.Nil(t, answer.Error, "JetStream API refused %s: %s", subject, msg.Data)
	if into != nil {
		require.NoError(t, json.Unmarshal(msg.Data, into))
	}
}

func (p *probe) refused(t *testing.T, subject string, value any) {
	t.Helper()
	inbox := p.inbox + ".probe." + rand.Text()
	replies := make(chan *nats.Msg, 1)
	sub, err := p.conn.ChanSubscribe(inbox, replies)
	require.NoError(t, err)
	defer func() {
		if err := sub.Unsubscribe(); err != nil {
			t.Errorf("unsubscribe the probe's inbox %s: %v", inbox, err)
		}
	}()
	require.NoError(t, p.conn.FlushWithContext(testnats.Context(t)))
	data := body(t, value)
	t.Logf("$ NATS request as %s, inbox %s: %s %s", p.id, p.inbox, subject, data)
	require.NoError(t, p.conn.PublishRequest(subject, inbox, data))
	select {
	case err := <-p.errors:
		t.Logf("async error: %v", err)
		require.ErrorIs(t, err, nats.ErrPermissionViolation)
		require.Contains(t, err.Error(), "Publish to "+strconv.Quote(subject))
	case msg := <-replies:
		t.Fatalf("request was answered, not refused: headers=%v data=%s", msg.Header, msg.Data)
	case <-testwait.Context(t).Done():
		t.Fatal("no asynchronous permission violation was observed; a timeout proves no refusal")
	}
	require.NoError(t, p.conn.FlushWithContext(testnats.Context(t)))
	select {
	case msg := <-replies:
		t.Fatalf("refused request also received a reply: %s", msg.Data)
	default:
	}
}

func webhookCreates() bool {
	grant := natsgrant.WebhookListener(webhookHost)
	admits := func(pattern string) bool { return bus.SubjectContains(pattern, createSubject) }
	return slices.ContainsFunc(grant.Publish, admits) && !slices.ContainsFunc(grant.PublishDeny, admits)
}

type result struct {
	stdout, stderr string
	exit           int
	elapsed        time.Duration
}

func runCommand(t *testing.T, path string, args, env []string, stderrLine func(string)) result {
	t.Helper()
	cmd := exec.CommandContext(testwait.Context(t), path, args...)
	cmd.Env = env
	var stdout bytes.Buffer
	stderr := &lineWriter{line: stderrLine}
	cmd.Stdout, cmd.Stderr = &stdout, stderr
	t.Logf("$ %s", cmd.String())
	start := time.Now()
	err := cmd.Run()
	got := result{stdout: stdout.String(), stderr: stderr.String(), elapsed: time.Since(start)}
	if err != nil {
		var exited *exec.ExitError
		require.ErrorAs(t, err, &exited, "run data binary")
		got.exit = exited.ExitCode()
	}
	t.Logf("stdout:\n%sstderr:\n%sexit status: %d; elapsed: %s", got.stdout, got.stderr, got.exit, got.elapsed)
	return got
}

type lineWriter struct {
	kept    bytes.Buffer
	line    func(string)
	partial []byte
}

func (w *lineWriter) String() string { return w.kept.String() }

func (w *lineWriter) Write(p []byte) (int, error) {
	w.kept.Write(p)
	if w.line == nil {
		return len(p), nil
	}
	w.partial = append(w.partial, p...)
	for {
		end := bytes.IndexByte(w.partial, '\n')
		if end < 0 {
			return len(p), nil
		}
		w.line(string(w.partial[:end]))
		w.partial = w.partial[end+1:]
	}
}

func calloutFlags(t *testing.T, path string) []string {
	t.Helper()
	help := runCommand(t, path, []string{"-h"}, processhub.CleanEnvironment(), nil)
	var names []string
	for line := range strings.Lines(help.stdout + help.stderr) {
		rest, ok := strings.CutPrefix(line, "  -")
		if fields := strings.Fields(rest); ok && len(fields) != 0 {
			names = append(names, fields[0])
		}
	}
	require.Contains(t, names, "services", "calloutd -h printed no flag list")
	return names
}

func (h *hub) topology(t *testing.T, word string, id identity, extra ...string) result {
	t.Helper()
	return h.topologyThrough(t, h.URLs, nil, word, id, extra...)
}

func (h *hub) topologyThrough(t *testing.T, servers []string, stderrLine func(string), word string, id identity, extra ...string) result {
	t.Helper()
	args := []string{"topology", word, "--servers", strings.Join(servers, ",")}
	if id.seeded {
		args = append(args, "--seed-file", h.seeds[id.name])
	} else {
		args = append(args, "--token-file", h.tokens[id.name])
	}
	return runCommand(t, h.infra, append(args, extra...), processhub.CleanEnvironment(), stderrLine)
}

func (h *hub) topologyAdmission(t *testing.T, word, tokenFile, wait string, stderrLine func(string)) result {
	t.Helper()
	args := []string{word, "--servers", strings.Join(h.URLs, ","), "--token-file", tokenFile, "--admit-wait", wait}
	var got result
	synctest.Test(t, func(t *testing.T) {
		var stdout bytes.Buffer
		stderr := &lineWriter{line: stderrLine}
		start := time.Now()
		code := command.Command(t.Context(), args, &stdout, stderr)
		got = result{stdout: stdout.String(), stderr: stderr.String(), exit: code, elapsed: time.Since(start)}
	})
	t.Logf("stdout:\n%sstderr:\n%sexit status: %d; elapsed (synthetic): %s", got.stdout, got.stderr, got.exit, got.elapsed)
	return got
}

func (got result) want(t *testing.T, exit int, lines ...string) {
	t.Helper()
	require.Equal(t, exit, got.exit)
	want := ""
	if len(lines) != 0 {
		want = strings.Join(lines, "\n") + "\n"
	}
	require.Equal(t, want, got.stdout)
}
