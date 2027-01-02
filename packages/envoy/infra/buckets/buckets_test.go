package buckets

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/infra/core"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/natsgrant"
)

type world struct {
	pods        string
	nodes       string
	running     map[string]string
	runningErr  map[string]error
	hostAnswers map[string][]string
	hostErr     map[string]error
	calls       []string
}

const noPods = `{"items":[]}`

const here = "this machine"

func clean(processes int) string {
	return fmt.Sprintf("processes=%d\n%s\n", processes, hostQueryDone)
}

func (w *world) run(_ context.Context, name string, args ...string) ([]byte, error) {
	w.calls = append(w.calls, name+" "+strings.Join(args, " "))
	if name == "kubectl" {
		if args[0] == "--context" {
			if !strings.HasPrefix(args[2], "--request-timeout=") {
				return nil, fmt.Errorf("kubectl called without its request timeout: %v", args)
			}
			args = args[3:]
		}
		switch {
		case args[0] == "get" && args[1] == "pods":
			return []byte(w.pods), nil
		case args[0] == "get" && args[1] == "nodes":
			return []byte(w.nodes), nil
		case args[0] == "get" && args[1] == "--raw":
			node := strings.Split(args[2], "/")[4]
			if err := w.runningErr[node]; err != nil {
				return nil, err
			}
			return []byte(w.running[node]), nil
		}
		return nil, fmt.Errorf("unexpected kubectl %v", args)
	}
	host := args[len(args)-2]
	if name == "sh" && len(args) == 2 && args[0] == "-c" {
		host = here
	}
	if err := w.hostErr[host]; err != nil {
		return nil, err
	}
	answers := w.hostAnswers[host]
	if len(answers) == 0 {
		return nil, fmt.Errorf("no answer left for host %s", host)
	}
	w.hostAnswers[host] = answers[1:]
	return []byte(answers[0]), nil
}

func TestACallThatStopsAnsweringBlocksTheProofWithinItsBound(t *testing.T) {
	uri, _ := server(t)
	for _, c := range []struct {
		program string
		args    []string
		blocked string
	}{
		{"kubectl", []string{"--kube-context", "prod"}, "kubernetes prod: list pods: kubectl did not finish within 1m0s"},
		{"ssh", []string{"--host", "box-1"}, "host box-1: unreachable or the query failed: ssh did not finish within 1m0s"},
	} {
		t.Run(c.program, func(t *testing.T) {
			fake := clocktest.New(time.Time{})
			entered := make(chan string, 1)
			run := func(ctx context.Context, name string, _ ...string) ([]byte, error) {
				entered <- name
				<-ctx.Done()
				return nil, ctx.Err()
			}
			var stdout, stderr bytes.Buffer
			answered := make(chan int, 1)
			go func() {
				answered <- command(t.Context(), fake, os.LookupEnv, append([]string{"check", "--nats", uri}, c.args...), &stdout, &stderr, run, http.DefaultClient)
			}()
			if got := testwait.Receive(t, "the proof to run "+c.program, entered); got != c.program {
				t.Fatalf("the proof ran %s, want %s", got, c.program)
			}
			fake.AwaitArmedAt(t, "the blocked proof call's deadline", fake.Now().Add(subprocessTimeout))
			fake.Advance(subprocessTimeout)
			if code := testwait.Receive(t, "the check to refuse after the deadline", answered); code != 1 || !strings.Contains(stderr.String(), c.blocked) {
				t.Fatalf("check with a %s call that never answers = %d, want refused naming %q\n%s%s", c.program, code, c.blocked, &stdout, &stderr)
			}
		})
	}
}

func podJSON(namespace, name, uid, node, container string, terminated bool) string {
	state := `{"running":{}}`
	if terminated {
		state = `{"terminated":{}}`
	}
	return fmt.Sprintf(`{"items":[{"metadata":{"name":%q,"namespace":%q,"uid":%q},"spec":{"nodeName":%q,"containers":[{"name":%q}]},"status":{"containerStatuses":[{"name":%q,"state":%s}]}}]}`,
		name, namespace, uid, node, container, container, state)
}

func server(t *testing.T) (string, natsgo.JetStreamContext) {
	t.Helper()
	_, uri := testnats.Start(t)
	_, js := jetStream(t, uri)
	return uri, js
}

func testEnv(replicas, seed string) func(string) (string, bool) {
	seeded := testnats.SeedOnly(seed)
	return func(name string) (string, bool) {
		if name == bus.ReplicasEnvVar {
			return replicas, true
		}
		return seeded(name)
	}
}

func runCommand(t *testing.T, w *world, client *http.Client, args ...string) (int, string, string) {
	t.Helper()
	return runCommandOn(t, clock.Real(), os.LookupEnv, w, client, args...)
}

func runCommandOn(t *testing.T, clk clock.Clock, env func(string) (string, bool), w *world, client *http.Client, args ...string) (int, string, string) {
	t.Helper()
	var stdout, stderr bytes.Buffer
	if client == nil {
		client = http.DefaultClient
	}
	code := command(t.Context(), clk, env, args, &stdout, &stderr, w.run, client)
	return code, stdout.String(), stderr.String()
}

func created(t *testing.T, js natsgo.JetStreamContext, bucket string) time.Time {
	t.Helper()
	return streamOf(t, js, bucket).Created
}

type brokenStdout struct {
	remaining int
}

func (w *brokenStdout) Write(p []byte) (int, error) {
	if w.remaining == 0 {
		return 0, io.ErrClosedPipe
	}
	w.remaining--
	return len(p), nil
}

func TestCheckOnceEveryWriterIsProvenEnded(t *testing.T) {
	uri, js := server(t)
	config, _ := bus.CopiedBucketConfig(bus.SessionBucket, 1)
	if _, err := js.CreateKeyValue(&config); err != nil {
		t.Fatalf("create the bucket: %v", err)
	}
	before := created(t, js, bus.SessionBucket)
	w := &world{pods: noPods, nodes: "node-a node-b", running: map[string]string{"node-a": noPods, "node-b": noPods},
		hostAnswers: map[string][]string{"box-1": {clean(212)}}}
	code, stdout, stderr := runCommand(t, w, nil, "check", "--nats", uri, "--bucket", bus.SessionBucket, "--kube-context", "prod", "--host", "box-1")
	if code != 0 || !strings.Contains(stdout, "proven: no writer of the buckets runs") {
		t.Fatalf("check = %d\n%s%s", code, stdout, stderr)
	}
	if after := created(t, js, bus.SessionBucket); !after.Equal(before) {
		t.Fatalf("check changed the bucket: created %s, was %s", after, before)
	}
	for _, call := range []string{"kubectl --context prod --request-timeout=45s get --raw /api/v1/nodes/node-a/proxy/runningpods/", "kubectl --context prod --request-timeout=45s get --raw /api/v1/nodes/node-b/proxy/runningpods/"} {
		if !strings.Contains(strings.Join(w.calls, "\n"), call) {
			t.Fatalf("the proof never read %q; calls:\n%s", call, strings.Join(w.calls, "\n"))
		}
	}
	if len(w.hostAnswers["box-1"]) != 0 {
		t.Fatal("the host was never queried")
	}
	unnamed := &world{pods: noPods, nodes: "node-a", running: map[string]string{"node-a": noPods}}
	code, stdout, stderr = runCommand(t, unnamed, nil, "check", "--nats", uri, "--bucket", bus.SessionBucket, "--kube-context", "")
	if code != 0 || !strings.HasPrefix(unnamed.calls[0], "kubectl get pods ") {
		t.Fatalf("check of the current context = %d, calls %q\n%s%s", code, unnamed.calls, stdout, stderr)
	}
	for _, c := range []struct {
		name      string
		remaining int
	}{
		{"the proof", 0},
		{"the verdict", 1},
	} {
		t.Run("stdout refuses "+c.name, func(t *testing.T) {
			w := &world{hostAnswers: map[string][]string{"box-1": {clean(212)}}}
			var stderr bytes.Buffer
			code := command(context.Background(), clock.Real(), os.LookupEnv, []string{"check", "--nats", uri, "--bucket", bus.SessionBucket, "--host", "box-1"},
				&brokenStdout{remaining: c.remaining}, &stderr, w.run, http.DefaultClient)
			if code != 1 || !strings.Contains(stderr.String(), io.ErrClosedPipe.Error()) {
				t.Fatalf("check with stdout refusing %s = %d, want 1 naming the write failure:\n%s", c.name, code, stderr.String())
			}
			if len(w.hostAnswers["box-1"]) != 0 {
				t.Fatalf("stdout refused %s before the host was queried", c.name)
			}
			if after := created(t, js, bus.SessionBucket); !after.Equal(before) {
				t.Fatalf("check changed the bucket: created %s, was %s", after, before)
			}
		})
	}
}

func TestEveryWriterNotProvenEndedRefuses(t *testing.T) {
	census := func(name string) *httptest.Server {
		return httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			_ = json.NewEncoder(w).Encode(map[string]any{"total": 1, "offset": 0, "connections": []map[string]any{{"name": name, "ip": "100.64.0.9", "port": 41000, "authorized_user": "UABC"}}})
		}))
	}
	for _, c := range []struct {
		name    string
		world   world
		connz   string
		blocked string
	}{
		{"a listener pod the API lists", world{pods: podJSON("hub", "hub-listener-0", "uid-1", "node-a", "listener", false), nodes: "node-a", running: map[string]string{"node-a": noPods}},
			"", "pod hub/hub-listener-0 (uid uid-1, node node-a) runs container listener"},
		{"a force-deleted pod its runtime still runs", world{pods: noPods, nodes: "node-a", running: map[string]string{"node-a": podJSON("dispatch", "dispatch-7", "uid-2", "node-a", "envoy-listener", false)}},
			"", "node node-a's runtime still runs pod dispatch/dispatch-7 (uid uid-2) container envoy-listener"},
		{"a runtime list that does not answer", world{pods: noPods, nodes: "node-a", runningErr: map[string]error{"node-a": errors.New("Error from server (Forbidden)")}},
			"", "node node-a: read its runtime's running pods: Error from server (Forbidden)"},
		{"no node to read", world{pods: noPods, nodes: ""}, "", "the node list is empty"},
		{"a host running envoy-listener", world{pods: noPods, nodes: "node-a", running: map[string]string{"node-a": noPods}, hostAnswers: map[string][]string{"box-1": {"4242 envoy-listener\nprocesses=180\n" + hostQueryDone + "\n"}}},
			"", "host box-1: process 4242 envoy-listener runs"},
		{"an unreachable host", world{pods: noPods, nodes: "node-a", running: map[string]string{"node-a": noPods}, hostErr: map[string]error{"box-1": errors.New("ssh: connect to host box-1 port 22: Connection timed out")}},
			"", "host box-1: unreachable or the query failed"},
		{"a host query cut short", world{pods: noPods, nodes: "node-a", running: map[string]string{"node-a": noPods}, hostAnswers: map[string][]string{"box-1": {"processes=12\n"}}},
			"", "host box-1: the query did not run to its end"},
		{"a host query that read no process", world{pods: noPods, nodes: "node-a", running: map[string]string{"node-a": noPods}, hostAnswers: map[string][]string{"box-1": {clean(0)}}},
			"", "host box-1: the query read no process at all"},
		{"an open listener connection", world{pods: noPods, nodes: "node-a", running: map[string]string{"node-a": noPods}, hostAnswers: map[string][]string{"box-1": {clean(150)}}},
			"envoy-role-lane", `connection "envoy-role-lane" from 100.64.0.9:41000 as "UABC" is open`},
	} {
		t.Run(c.name, func(t *testing.T) {
			uri, js := server(t)
			config, _ := bus.CopiedBucketConfig(bus.InterestBucket, 1)
			if _, err := js.CreateKeyValue(&config); err != nil {
				t.Fatalf("create the bucket: %v", err)
			}
			before := created(t, js, bus.InterestBucket)
			args := []string{"check", "--nats", uri, "--bucket", bus.InterestBucket, "--kube-context", "prod", "--host", "box-1"}
			if c.connz != "" {
				monitor := census(c.connz)
				t.Cleanup(monitor.Close)
				args = append(args, "--connz", monitor.URL)
			}
			if c.world.hostAnswers == nil && c.world.hostErr == nil {
				c.world.hostAnswers = map[string][]string{"box-1": {clean(150)}}
			}
			code, stdout, stderr := runCommand(t, &c.world, nil, args...)
			if code != 1 || !strings.Contains(stderr, "refused") || !strings.Contains(stderr, c.blocked) {
				t.Fatalf("check = %d, want 1 refused naming %q\n%s%s", code, c.blocked, stdout, stderr)
			}
			if after := created(t, js, bus.InterestBucket); !after.Equal(before) {
				t.Fatalf("a refused check changed the bucket: created %s, was %s", after, before)
			}
		})
	}
}

func TestFirstDeploymentProvesOnlyAServerNoWriterReached(t *testing.T) {
	uri, js := server(t)
	w := &world{hostAnswers: map[string][]string{"box-1": {clean(150), clean(150)}}}
	code, stdout, stderr := runCommand(t, w, nil, "check", "--nats", uri, "--first-deployment", "--host", "box-1")
	if code != 0 || !strings.Contains(stdout, "proven: the server holds no notification stream and no copied bucket") {
		t.Fatalf("check --first-deployment = %d\n%s%s", code, stdout, stderr)
	}
	code, stdout, stderr = runCommand(t, &world{}, nil, "create", "--nats", uri, "--replicas", "1")
	if code != 0 {
		t.Fatalf("create after the proof = %d\n%s%s", code, stdout, stderr)
	}
	for _, bucket := range bus.CopiedBuckets() {
		want, _ := bus.CopiedBucketConfig(bucket, 1)
		info, err := js.StreamInfo("KV_" + bucket)
		if err != nil || info.Config.MaxAge != want.TTL || info.Config.Storage != natsgo.FileStorage {
			t.Fatalf("%s after create: %v, %+v; want file storage and max age %s", bucket, err, info, want.TTL)
		}
	}

	if _, err := js.AddStream(&natsgo.StreamConfig{Name: bus.Stream, Subjects: []string{"notifications.>"}}); err != nil {
		t.Fatalf("add the notification stream, as a listener's first connect does: %v", err)
	}
	code, stdout, stderr = runCommand(t, w, nil, "check", "--nats", uri, "--first-deployment", "--host", "box-1")
	if code != 1 || !strings.Contains(stderr, "the server holds "+bus.Stream) {
		t.Fatalf("check --first-deployment on a server a writer reached = %d\n%s%s", code, stdout, stderr)
	}
}

func makeBuckets(t *testing.T, js natsgo.JetStreamContext, buckets ...string) {
	t.Helper()
	for _, bucket := range buckets {
		config, _ := bus.CopiedBucketConfig(bucket, 1)
		if _, err := js.CreateKeyValue(&config); err != nil {
			t.Fatalf("create %s: %v", bucket, err)
		}
	}
}

func bucketFlags(buckets ...string) []string {
	var flags []string
	for _, bucket := range buckets {
		flags = append(flags, "--bucket", bucket)
	}
	return flags
}

// If this test fails because it is brittle, delete it.
func TestACreateWithEveryBucketThereTakesNoProof(t *testing.T) {
	t.Setenv(bus.ReplicasEnvVar, "")
	uri, js := server(t)
	single := []string{bus.InterestBucket, bus.RoleClaimBucket, bus.SessionBucket, bus.KnownSessionBucket}
	makeBuckets(t, js, single...)
	for _, c := range []struct {
		name    string
		make    []string
		buckets []string
		flags   []string
	}{
		{"the four a listener with no GitHub route copies", nil, single, bucketFlags(single...)},
		{"every copied bucket", []string{bus.CIStateBucket}, bus.CopiedBuckets(), nil},
	} {
		t.Run(c.name, func(t *testing.T) {
			makeBuckets(t, js, c.make...)
			before := map[string]time.Time{}
			want := ""
			for _, bucket := range c.buckets {
				before[bucket] = created(t, js, bucket)
				want += bucket + " present at 1 copies with its own configuration: left as it is\n"
			}
			code, stdout, stderr := runCreate(t, append([]string{"create", "--nats", uri}, c.flags...)...)
			if code != 0 || stdout != want {
				t.Fatalf("create with every bucket there = %d, want 0 and\n%s\nstdout: %s\nstderr: %s", code, want, stdout, stderr)
			}
			for bucket, at := range before {
				if after := created(t, js, bucket); !after.Equal(at) {
					t.Fatalf("the create changed %s: created %s, was %s", bucket, after, at)
				}
			}
		})
	}
}

func TestACreateWhoseStdoutRefusesALine(t *testing.T) {
	t.Setenv(bus.ReplicasEnvVar, "")
	for _, c := range []struct {
		name      string
		remaining int
		created   bool
	}{
		{"the present line before the first create", 0, false},
		{"the first create's line", 1, true},
	} {
		t.Run("stdout refuses "+c.name, func(t *testing.T) {
			uri, js := server(t)
			makeBuckets(t, js, bus.SessionBucket)
			before := created(t, js, bus.SessionBucket)
			run, client := noProof(t)
			var stderr bytes.Buffer
			args := append([]string{"create", "--nats", uri}, bucketFlags(bus.SessionBucket, bus.RoleClaimBucket, bus.InterestBucket)...)
			code := command(context.Background(), clock.Real(), os.LookupEnv, args, &brokenStdout{remaining: c.remaining}, &stderr, run, client)
			if code != 1 || !strings.Contains(stderr.String(), io.ErrClosedPipe.Error()) {
				t.Fatalf("create with stdout refusing %s = %d, want 1 naming the write failure:\n%s", c.name, code, stderr.String())
			}
			if after := created(t, js, bus.SessionBucket); !after.Equal(before) {
				t.Fatalf("create changed an existing bucket: created %s, was %s", after, before)
			}
			for _, bucket := range []string{bus.RoleClaimBucket, bus.InterestBucket} {
				_, err := js.StreamInfo("KV_" + bucket)
				if c.created && err != nil {
					t.Fatalf("stdout refusal interrupted the create of %s: %v", bucket, err)
				}
				if !c.created && !errors.Is(err, natsgo.ErrStreamNotFound) {
					t.Fatalf("stdout refusal before the first create left %s: %v, want it still missing", bucket, err)
				}
			}
		})
	}
}

func TestTheCommandNeedsAnInventory(t *testing.T) {
	uri, _ := server(t)
	for _, args := range [][]string{
		{"check", "--nats", uri},
		{"check", "--nats", uri, "--first-deployment"},
	} {
		code, _, stderr := runCommand(t, &world{}, nil, args...)
		if code != 2 || !strings.Contains(stderr, "name every place a writer of the deployment runs") {
			t.Fatalf("%v with no inventory = %d: %s", args, code, stderr)
		}
	}
	const rejected = "legion_agents"
	rejectedInventory := &world{}
	code, stdout, stderr := runCommand(t, rejectedInventory, nil, "check", "--nats", uri, "--host", "box-1", "--bucket", rejected)
	if code != 2 || stdout != "" || len(rejectedInventory.calls) != 0 {
		t.Fatalf("check --bucket %s = %d, stdout %q, inventory calls %v, stderr %q", rejected, code, stdout, rejectedInventory.calls, stderr)
	}
	_, diagnostic, found := strings.Cut(stderr, strconv.Quote(rejected))
	diagnostic, _, _ = strings.Cut(diagnostic, "\n")
	open := strings.LastIndexByte(diagnostic, '(')
	names, closed := strings.CutSuffix(diagnostic[open+1:], ")")
	if !found || open < 0 || !closed || names == "" {
		t.Fatalf("check --bucket %s did not identify the input and offer bucket names: %s", rejected, stderr)
	}
	args := []string{"check", "--nats", uri, "--this-machine"}
	for _, name := range strings.Split(names, ",") {
		name = strings.TrimSpace(name)
		if name == "" {
			t.Fatalf("check --bucket %s offered an empty bucket name: %s", rejected, stderr)
		}
		args = append(args, "--bucket", name)
	}
	w := &world{hostAnswers: map[string][]string{here: {clean(150)}}}
	code, stdout, stderr = runCommand(t, w, nil, args...)
	if code != 0 || len(w.hostAnswers[here]) != 0 {
		t.Fatalf("check with the offered buckets %q = %d, want a proof from the local inventory:\n%s%s", names, code, stdout, stderr)
	}
}

func fixtureSecret(tag string) string {
	return tag + "+" + rand.Text()
}

func TestAConnectToAURLThatDoesNotParsePrintsNoPartOfIt(t *testing.T) {
	at := string(rune(64))
	user, head, tail := fixtureSecret("user"), fixtureSecret("head"), fixtureSecret("tail")
	const unreadable = "envoy-infra buckets: connect: the --nats URL does not parse as user info and a server, so no part of it is printed: percent-encode every character of its user and its password but letters, digits and `-._~` (`/`, `?`, `#`, `@` and `:` among them)\n"
	const padded = "envoy-infra buckets: connect: the --nats URL starts or ends with white space (a space, a tab or a line break), so it is not dialed and no part of it is printed: give it with none\n"
	for _, c := range []struct {
		name, url, want string
		secrets         []string
	}{
		{"a password holding a slash, which does not parse", "nats://" + user + ":" + head + "/" + tail + at + "db.example:4222", unreadable, []string{user, head, tail}},
		{"a token holding a slash, its head read as the host", "nats://" + head + "/" + tail + at + "db.example:4222", unreadable, []string{head, tail}},
		{"a password holding a slash after digits, the user read as the host", "nats://" + user + ":2024/" + tail + at + "db.example:4222", unreadable, []string{user, tail}},
		{"a space before the URL, which nats.go does not trim", " nats://" + user + ":" + tail + at + "db.example:4222", padded, []string{user, tail}},
		{"a tab after the URL, which nats.go does not trim", "nats://" + user + ":" + tail + at + "db.example:4222\t", padded, []string{user, tail}},
		{"no user info and a port that is no number, which nats.go's parse refuses", "nats://db.example:4x22", unreadable, nil},
	} {
		for _, args := range [][]string{
			{"check", "--nats", c.url, "--this-machine"},
			{"create", "--nats", c.url},
			{"create", "--break-glass", "--operator", "op", "--bucket", bus.SessionBucket, "--nats", c.url},
		} {
			code, stdout, stderr := runCommand(t, &world{}, nil, args...)
			if code != 1 || !strings.Contains(stderr, c.want) {
				t.Errorf("%s, %s %s = %d, want 1 and %q\n%s%s", c.name, args[0], args[1], code, c.want, stdout, stderr)
			}
			for _, part := range append(c.secrets, "db.example") {
				if strings.Contains(stdout+stderr, part) {
					tag, _, _ := strings.Cut(part, "+")
					t.Errorf("%s, %s %s printed the URL's %s:\n%s%s", c.name, args[0], args[1], tag, stdout, stderr)
				}
			}
		}
	}
}

func TestThisMachineIsQueriedHereWithNoSSH(t *testing.T) {
	uri, _ := server(t)
	query := "sh -c " + hostQuery(fence{}.writerProcesses())
	for _, c := range []struct {
		name    string
		answer  string
		err     error
		code    int
		printed string
	}{
		{"a writer runs", "4242 envoy-listener\nprocesses=180\n" + hostQueryDone + "\n", nil, 1, "blocked: this machine: process 4242 envoy-listener runs"},
		{"no writer runs", clean(180), nil, 0, "proven: this machine: none of its 180 processes is envoy-listener or envoy-listener-* or listener"},
		{"the query failed", "", errors.New("sh: exit status 2"), 1, "blocked: this machine: the query failed: sh: exit status 2"},
		{"the query cut short", "processes=12\n", nil, 1, "blocked: this machine: the query did not run to its end"},
		{"the query read no process", clean(0), nil, 1, "blocked: this machine: the query read no process at all"},
	} {
		t.Run(c.name, func(t *testing.T) {
			w := &world{hostAnswers: map[string][]string{here: {c.answer}}}
			if c.err != nil {
				w.hostErr = map[string]error{here: c.err}
			}
			code, stdout, stderr := runCommand(t, w, nil, "check", "--nats", uri, "--this-machine", "--bucket", bus.SessionBucket)
			if code != c.code || !strings.Contains(stdout+stderr, c.printed) {
				t.Fatalf("check --this-machine = %d, want %d printing %q\n%s%s", code, c.code, c.printed, stdout, stderr)
			}
			if !slices.Equal(w.calls, []string{query}) {
				t.Fatalf("check --this-machine ran %q, want the host query through sh alone: %q", w.calls, query)
			}
		})
	}
}

func TestThisMachineBlocksAsProcessOneOfItsNamespace(t *testing.T) {
	for _, c := range []struct {
		pid     int
		blocked bool
		calls   int
	}{{1, true, 0}, {4242, false, 1}} {
		w := &world{hostAnswers: map[string][]string{here: {clean(180)}}}
		f := fence{thisMachine: true, pid: c.pid, run: w.run, clock: clock.Real()}
		var out bytes.Buffer
		blockers, err := f.proveThisMachine(context.Background(), &out)
		if err != nil {
			t.Fatalf("print the proof: %v", err)
		}
		if blocked := len(blockers) > 0; blocked != c.blocked || len(w.calls) != c.calls {
			t.Fatalf("pid %d: blockers %q, calls %q; want blocked %t and %d calls", c.pid, blockers, w.calls, c.blocked, c.calls)
		}
		if c.blocked && !strings.Contains(blockers[0], "process 1 of its PID namespace") {
			t.Fatalf("pid 1 blocked with %q, want it to name process 1 of its PID namespace", blockers[0])
		}
	}
}

func TestThisMachineRefusesARealWriterProcessUntilItEnds(t *testing.T) {
	uri, _ := server(t)
	writer := startStandIn(t, "envoy-listener")
	judged := ownProcesses(func() []*exec.Cmd { return []*exec.Cmd{writer} })
	var stdout, stderr bytes.Buffer
	code := command(context.Background(), clock.Real(), os.LookupEnv, []string{"check", "--nats", uri, "--this-machine"}, &stdout, &stderr, judged, http.DefaultClient)
	if want := fmt.Sprintf("this machine: process %d envoy-listener runs", writer.Process.Pid); code != 1 || !strings.Contains(stderr.String(), want) {
		t.Fatalf("check --this-machine while the stand-in runs = %d, want refused naming %q\n%s%s", code, want, stdout.String(), stderr.String())
	}
	_ = writer.Process.Kill()
	_ = writer.Wait()
	stdout.Reset()
	stderr.Reset()
	if code := command(context.Background(), clock.Real(), os.LookupEnv, []string{"check", "--nats", uri, "--this-machine"}, &stdout, &stderr, judged, http.DefaultClient); code != 0 || !strings.Contains(stdout.String(), "proven: this machine: none of its") {
		t.Fatalf("check --this-machine once the stand-in ended = %d, want proven\n%s%s", code, stdout.String(), stderr.String())
	}
}

func TestTheCommandReachesAServerOnAnotherMachine(t *testing.T) {
	const remote = "nats://192.0.2.1:65536"
	t.Setenv(bus.AllowRemoteEnvVar, "")
	if _, err := bus.Connect([]string{remote}); !errors.Is(err, bus.ErrRemoteNATS) {
		t.Fatalf("control: bus.Connect(%s) = %v, want the remote refusal", remote, err)
	}
	w := &world{hostAnswers: map[string][]string{"box-1": {clean(150)}}}
	fake := clocktest.New(time.Time{})
	fake.MoveAtEachArm(t)
	code, stdout, stderr := runCommandOn(t, fake, os.LookupEnv, w, nil, "check", "--nats", remote, "--host", "box-1")
	if code != 1 || fake.Arms() == 0 || strings.Contains(stderr, bus.ErrRemoteNATS.Error()) || !strings.Contains(stderr, "connect to "+remote) {
		t.Fatalf("check against a server on another machine = %d, want a connect attempt, not the remote refusal\n%s%s", code, stdout, stderr)
	}
}

func TestCommandReadsTheOperatorsReplicaCount(t *testing.T) {
	t.Setenv(bus.ReplicasEnvVar, "6")
	var stdout, stderr bytes.Buffer
	code := Command(t.Context(), []string{"create", "--nats", "nats://127.0.0.1:1"}, &stdout, &stderr)
	if code != 2 || !strings.Contains(stderr.String(), bus.ReplicasEnvVar+` "6"`) {
		t.Fatalf("Command with %s=6 = %d, want the usage error that names it\n%s%s", bus.ReplicasEnvVar, code, &stdout, &stderr)
	}
}

func TestAUserGrantedOnlyTheCommandsInboxRunsIt(t *testing.T) {
	seed, public := testnats.User(t)
	_, uri := testnats.StartConfig(t, testnats.SubscribeGrantConfig(public, InboxPrefix+".>"), []string{"-js"}, false)
	t.Setenv("NATS_NKEY_SEED", seed)

	ctx, refused := context.WithCancelCause(testwait.Context(t))
	defer refused(nil)
	control, err := testnats.ConnectSeed(t, uri, seed, natsgo.ErrorHandler(func(_ *natsgo.Conn, _ *natsgo.Subscription, err error) {
		refused(err)
	}))
	if err != nil {
		t.Fatalf("control: connect as the user: %v", err)
	}
	defer control.Close()
	_, err = control.RequestWithContext(ctx, "$JS.API.INFO", nil)
	cause := context.Cause(ctx)
	if !errors.Is(err, context.Canceled) || !errors.Is(cause, natsgo.ErrPermissionViolation) ||
		!strings.Contains(cause.Error(), `Permissions Violation for Subscription to "`+natsgo.InboxPrefix) {
		t.Fatalf("control: the default inbox request returned %v, want the server's subscription refusal; cause: %v", err, cause)
	}

	code, stdout, stderr := runCreate(t, "create", "--nats", uri, "--bucket", bus.SessionBucket)
	if code != 0 || !strings.Contains(stdout, "created "+bus.SessionBucket+" (1 copies)"+uncertainCreateSuffix) {
		t.Fatalf("create as a user granted only %s.> = %d\n%s%s", InboxPrefix, code, stdout, stderr)
	}

	var shippedOut, shippedErr bytes.Buffer
	code = Command(t.Context(), []string{"create", "--nats", uri, "--bucket", bus.KnownSessionBucket}, &shippedOut, &shippedErr)
	if code != 0 || !strings.Contains(shippedOut.String(), "created "+bus.KnownSessionBucket+" (1 copies)"+uncertainCreateSuffix) {
		t.Fatalf("the shipped Command's create as that user = %d\n%s%s", code, &shippedOut, &shippedErr)
	}
}

func grantConfig(t *testing.T, public string, publish, subscribe []string, unrestricted ...string) string {
	t.Helper()
	users := []core.User{{Name: "granted", NKey: public, Publish: &core.Rules{Allow: publish}, Subscribe: &core.Rules{Allow: subscribe}}}
	everything := core.Rules{Allow: []string{">"}}
	for i, key := range unrestricted {
		users = append(users, core.User{Name: fmt.Sprintf("unrestricted-%d", i), NKey: key, Publish: &everything, Subscribe: &everything})
	}
	config, err := core.Authorization{Users: users}.Render(nil)
	if err != nil {
		t.Fatalf("render the server's users: %v", err)
	}
	return config
}

func TestAUserGrantedExactlyTheCommandsGrantRunsEveryStep(t *testing.T) {
	t.Setenv(bus.ReplicasEnvVar, "")
	publish, subscribe := Grant()
	withInventory := func(args ...string) []string {
		if args[0] == "create" {
			return args
		}
		return append(args, "--host", "box-1")
	}
	run := func(t *testing.T, publish []string, args ...string) (int, string) {
		t.Helper()
		seed, public := testnats.User(t)
		_, uri := testnats.StartConfig(t, grantConfig(t, public, publish, subscribe), []string{"-js"}, false)
		t.Setenv("NATS_NKEY_SEED", seed)
		answers := []string{}
		for range 8 {
			answers = append(answers, clean(150))
		}
		w := &world{hostAnswers: map[string][]string{"box-1": answers}}
		args = withInventory(append(slices.Clone(args), "--nats", uri)...)
		if args[0] == "create" {
			fake := clocktest.New(time.Time{})
			stdout, stderr := &syncBuffer{}, &syncBuffer{}
			done := startCreate(t, t.Context(), fake, os.LookupEnv, stdout, stderr, args...)
			advanceRefusalWait(t, fake)
			code := testwait.Receive(t, "the create with an incomplete grant to fail", done)
			return code, stdout.String() + stderr.String()
		}
		code, stdout, stderr := runCommand(t, w, nil, args...)
		return code, stdout + stderr
	}
	var sent []string
	t.Run("every step with the whole grant", func(t *testing.T) {
		seed, public := testnats.User(t)
		operatorSeed, operator := testnats.User(t)
		server, uri := testnats.StartConfig(t, grantConfig(t, public, publish, subscribe, operator), []string{"-js"}, false)
		watcher, err := testnats.ConnectSeed(t, uri, operatorSeed, natsgo.NoEcho())
		if err != nil {
			t.Fatalf("connect as the operator: %v", err)
		}
		defer watcher.Close()
		var watches []*natsgo.Subscription
		for _, subjects := range []string{"$JS.API.>", "$JS.SNAPSHOT.>"} {
			watch, err := watcher.SubscribeSync(subjects)
			if err != nil {
				t.Fatalf("watch %s: %v", subjects, err)
			}
			watches = append(watches, watch)
		}
		if err := watcher.Flush(); err != nil {
			t.Fatalf("flush the operator's watch: %v", err)
		}
		t.Setenv("NATS_NKEY_SEED", seed)
		step := func(args ...string) {
			t.Helper()
			w := &world{hostAnswers: map[string][]string{"box-1": {clean(150), clean(150)}}}
			code, stdout, stderr := runCommand(t, w, nil, withInventory(append(append([]string{}, args...), "--nats", uri)...)...)
			if code != 0 {
				t.Fatalf("%v as a user granted exactly Grant() = %d:\n%s%s", args, code, stdout, stderr)
			}
		}
		step("check", "--first-deployment")
		step("create")
		step("check")
		operatorJS, err := watcher.JetStream(testnats.MaxWait(t))
		if err != nil {
			t.Fatalf("the operator's jetstream: %v", err)
		}
		user, err := testnats.ConnectSeed(t, uri, seed, natsgo.CustomInboxPrefix(InboxPrefix))
		if err != nil {
			t.Fatalf("connect as the granted user: %v", err)
		}
		defer user.Close()
		for _, bucket := range bus.CopiedBuckets() {
			stream := "KV_" + bucket
			config, state, data := snapshotOf(t, watcher, stream)
			if err := operatorJS.DeleteStream(stream); err != nil {
				t.Fatalf("delete %s before its restore: %v", stream, err)
			}
			if _, err := restoreAs(testwait.Context(t), user, stream, config, state, data); err != nil {
				t.Fatalf("the restore of %s as a user granted exactly Grant(): %v", stream, err)
			}
		}
		step("create")
		if err := user.Flush(); err != nil {
			t.Fatalf("flush the granted user: %v", err)
		}
		awaitCommandConnectionsClosed(t, server)
		if err := watcher.Flush(); err != nil {
			t.Fatalf("flush the operator's watch: %v", err)
		}
		ctx := testwait.Context(t)
		for _, watch := range watches {
			count, _, err := watch.Pending()
			if err != nil {
				t.Fatalf("count the queued JetStream requests: %v", err)
			}
			for range count {
				msg, err := watch.NextMsgWithContext(ctx)
				if err != nil {
					t.Fatalf("read a queued JetStream request: %v", err)
				}
				sent = append(sent, msg.Subject)
			}
		}
	})
	t.Run("every subject of the grant is one a step sends", func(t *testing.T) {
		if len(sent) == 0 {
			t.Fatal("UNKNOWN: the watch saw no request of the steps, so nothing was compared")
		}
		for _, granted := range publish {
			if !slices.ContainsFunc(sent, func(subject string) bool { return bus.SubjectContains(granted, subject) }) {
				t.Errorf("Grant() holds %s, which no step sends", granted)
			}
		}
		t.Logf("compared the %d subjects Grant() publishes to with the %d requests the steps sent", len(publish), len(sent))
	})
	for _, c := range []struct {
		subject string
		args    []string
	}{
		{"$JS.API.STREAM.CREATE.KV_" + bus.SessionBucket, []string{"create", "--bucket", bus.SessionBucket}},
		{"$JS.API.STREAM.INFO.KV_" + bus.SessionBucket, []string{"create", "--bucket", bus.SessionBucket}},
		{"$JS.API.STREAM.INFO." + bus.Stream, []string{"check", "--first-deployment", "--bucket", bus.SessionBucket}},
	} {
		t.Run("control without "+c.subject, func(t *testing.T) {
			without := slices.DeleteFunc(slices.Clone(publish), func(subject string) bool { return subject == c.subject })
			if len(without) != len(publish)-1 {
				t.Fatalf("%s is not in Grant()", c.subject)
			}
			if code, output := run(t, without, c.args...); code != 1 {
				t.Fatalf("%v as a user granted Grant() without %s = %d, want refused, 1:\n%s", c.args, c.subject, code, output)
			}
		})
	}
}

func TestTheHostQuerySeesARealWriterProcessUnderEachOfItsNamesUntilItEnds(t *testing.T) {
	ssh := localSSH(t)
	uri, _ := server(t)
	for _, name := range []string{"envoy-listener", "listener", "envoy-listener-heldport", "envoy-dispatch", "dispatch", "dispatch-e2e"} {
		t.Run(name, func(t *testing.T) {
			process := startStandIn(t, name)
			comm := name[:min(len(name), 15)]
			line := strconv.Itoa(process.Process.Pid) + " " + comm
			query := func() string {
				out, err := exec.Command("sh", "-c", hostQuery(fence{dispatch: true}.writerProcesses())).Output()
				if err != nil {
					t.Fatalf("run the host query: %v", err)
				}
				return string(out)
			}
			if out := query(); !strings.Contains(out, line+"\n") || !strings.HasSuffix(strings.TrimSpace(out), hostQueryDone) {
				t.Fatalf("the host query did not list the running stand-in %q:\n%s", line, out)
			}
			var stdout, stderr bytes.Buffer
			code := command(context.Background(), clock.Real(), os.LookupEnv, []string{"check", "--nats", uri, "--host", "this-machine", "--ssh", ssh}, &stdout, &stderr, execRunner, http.DefaultClient)
			if code != 1 || !strings.Contains(stderr.String(), "host this-machine: process "+line+" runs") {
				t.Fatalf("check while the stand-in runs = %d\n%s%s", code, stdout.String(), stderr.String())
			}
			_ = process.Process.Kill()
			_ = process.Wait()
			if out := query(); strings.Contains(out, line+"\n") {
				t.Fatalf("the host query still lists the ended stand-in %q:\n%s", line, out)
			}
		})
	}
}

func TestTheHostQueryReadsAProcessTheListingRepeatsOnce(t *testing.T) {
	process := startStandIn(t, "envoy-listener")
	dir := "/proc/" + strconv.Itoa(process.Process.Pid)
	query := hostQuery(fence{}.writerProcesses())
	if !strings.Contains(query, "/proc/[0-9]*") {
		t.Fatalf("the host query lists no /proc/[0-9]*: %s", query)
	}
	out, err := exec.Command("sh", "-c", strings.Replace(query, "/proc/[0-9]*", dir+" "+dir, 1)).Output()
	if err != nil {
		t.Fatalf("run the host query: %v", err)
	}
	want := strconv.Itoa(process.Process.Pid) + " envoy-listener\nprocesses=1\n" + hostQueryDone + "\n"
	if string(out) != want {
		t.Fatalf("the host query over a listing that names pid %d twice printed %q, want %q", process.Process.Pid, out, want)
	}
}

func startStandIn(t *testing.T, name string) *exec.Cmd {
	t.Helper()
	sleep, err := exec.LookPath("sleep")
	if err != nil {
		t.Fatalf("no sleep binary to run as a stand-in writer: %v", err)
	}
	raw, err := os.ReadFile(sleep)
	if err != nil {
		t.Fatalf("read sleep: %v", err)
	}
	binary := filepath.Join(t.TempDir(), name)
	if err := os.WriteFile(binary, raw, 0o755); err != nil {
		t.Fatalf("write the stand-in: %v", err)
	}
	process := exec.Command(binary, "300")
	if err := process.Start(); err != nil {
		t.Fatalf("start the stand-in: %v", err)
	}
	t.Cleanup(func() { _ = process.Process.Kill(); _ = process.Wait() })
	return process
}

func localSSH(t *testing.T) string {
	t.Helper()
	ssh := filepath.Join(t.TempDir(), "local-ssh")
	if err := os.WriteFile(ssh, []byte("#!/bin/sh\nfor last; do :; done\nexec sh -c \"$last\"\n"), 0o755); err != nil {
		t.Fatalf("write the local ssh: %v", err)
	}
	return ssh
}

func running(process *exec.Cmd, name string) bool {
	comm, err := os.ReadFile(fmt.Sprintf("/proc/%d/comm", process.Process.Pid))
	return err == nil && strings.TrimSpace(string(comm)) == name[:min(len(name), 15)]
}

func ownProcesses(own func() []*exec.Cmd) Runner {
	return func(ctx context.Context, name string, args ...string) ([]byte, error) {
		out, err := execRunner(ctx, name, args...)
		if err != nil {
			return out, err
		}
		var kept []string
		for _, line := range strings.Split(strings.TrimSpace(string(out)), "\n") {
			pid, _, isWriter := strings.Cut(line, " ")
			if isWriter && !slices.ContainsFunc(own(), func(p *exec.Cmd) bool { return p != nil && strconv.Itoa(p.Process.Pid) == pid }) {
				continue
			}
			kept = append(kept, line)
		}
		return []byte(strings.Join(kept, "\n") + "\n"), nil
	}
}

// If this test fails because it is brittle, delete it.
func TestEveryCheckPrintsTheBestEffortWarning(t *testing.T) {
	uri, _ := server(t)
	for _, c := range []struct {
		name  string
		world *world
		args  []string
		code  int
	}{
		{"a proof that holds", &world{hostAnswers: map[string][]string{"box-1": {clean(150)}}}, []string{"check", "--nats", uri, "--host", "box-1"}, 0},
		{"a refused run", &world{hostAnswers: map[string][]string{"box-1": {"7 envoy-listener\nprocesses=150\n" + hostQueryDone + "\n"}}}, []string{"check", "--nats", uri, "--host", "box-1"}, 1},
		{"a usage error", &world{}, []string{"check", "--nats", uri, "--bucket", bus.SessionBucket}, 2},
	} {
		t.Run(c.name, func(t *testing.T) {
			code, _, stderr := runCommand(t, c.world, nil, c.args...)
			if code != c.code || !strings.HasPrefix(stderr, bestEffortWarning) {
				t.Fatalf("%v = %d, want %d with the warning first on standard error:\n%s", c.args, code, c.code, stderr)
			}
			for _, way := range []string{"an omitted host or dev box", "a renamed binary", "an unheld restore", "confirm on each host that it has ended"} {
				if !strings.Contains(stderr, way) {
					t.Fatalf("the warning does not name %q:\n%s", way, stderr)
				}
			}
		})
	}
	for _, args := range [][]string{
		{"create", "--nats", uri, "--bucket", bus.SessionBucket},
		{"create", "--nats", uri, "--host", "box-1"},
		{"recreate", "--nats", uri, "--host", "box-1", "--bucket", bus.SessionBucket},
	} {
		if _, _, stderr := runCreate(t, args...); strings.Contains(stderr, "WARNING: this proof is best effort") {
			t.Errorf("%v printed the best-effort warning, which tells the operator to stop every listener:\n%s", args, stderr)
		}
	}
}

func TestBestEffortProofMissesAWriterOnAnOmittedHostUntilTheServerSideHoldLands(t *testing.T) {
	uri, _ := server(t)
	writer := "4242 envoy-listener\nprocesses=180\n" + hostQueryDone + "\n"
	named := &world{hostAnswers: map[string][]string{"box-1": {clean(150)}, "dev-box": {writer}}}
	if code, _, stderr := runCommand(t, named, nil, "check", "--nats", uri, "--host", "box-1", "--host", "dev-box", "--bucket", bus.SessionBucket); code != 1 || !strings.Contains(stderr, "host dev-box: process 4242 envoy-listener runs") {
		t.Fatalf("control: check with the writer's host named = %d, want refused naming it:\n%s", code, stderr)
	}
	omitted := &world{hostAnswers: map[string][]string{"box-1": {clean(150)}, "dev-box": {writer}}}
	code, stdout, stderr := runCommand(t, omitted, nil, "check", "--nats", uri, "--host", "box-1", "--bucket", bus.SessionBucket)
	if code != 0 || !strings.Contains(stdout, "proven: no writer of the buckets runs") {
		t.Fatalf("check with the writer's host omitted = %d, want today's best-effort outcome, proven:\n%s%s", code, stdout, stderr)
	}
}

func TestBestEffortProofMissesARenamedBinaryUntilTheServerSideHoldLands(t *testing.T) {
	uri, _ := server(t)
	renamed := startStandIn(t, "renamed-writer")
	var stdout, stderr bytes.Buffer
	code := command(context.Background(), clock.Real(), os.LookupEnv, []string{"check", "--nats", uri, "--host", "this-machine", "--ssh", localSSH(t), "--bucket", bus.SessionBucket}, &stdout, &stderr,
		ownProcesses(func() []*exec.Cmd { return []*exec.Cmd{renamed} }), http.DefaultClient)
	if !running(renamed, "renamed-writer") {
		t.Fatal("the renamed stand-in ended during the proof, so the test proves nothing")
	}
	if code != 0 || !strings.Contains(stdout.String(), "proven: no writer of the buckets runs") {
		t.Fatalf("check while a renamed writer runs = %d, want today's best-effort outcome, proven:\n%s%s", code, stdout.String(), stderr.String())
	}
}

func TestBestEffortCheckHoldsNothingThroughARestoreUntilTheServerSideHoldLands(t *testing.T) {
	uri, js := server(t)
	ssh := localSSH(t)
	var writer *exec.Cmd
	judged := ownProcesses(func() []*exec.Cmd { return []*exec.Cmd{writer} })
	var stdout, stderr bytes.Buffer
	if code := command(context.Background(), clock.Real(), os.LookupEnv, []string{"check", "--nats", uri, "--host", "this-machine", "--ssh", ssh}, &stdout, &stderr, judged, http.DefaultClient); code != 0 {
		t.Fatalf("check before the writer starts = %d:\n%s%s", code, stdout.String(), stderr.String())
	}
	writer = startStandIn(t, "envoy-listener")
	config, _ := bus.CopiedBucketConfig(bus.SessionBucket, 1)
	if _, err := js.CreateKeyValue(&config); err != nil {
		t.Fatalf("the restore after check, under a writer = %v, want today's best-effort outcome, nothing refusing it", err)
	}
	stdout.Reset()
	stderr.Reset()
	if code := command(context.Background(), clock.Real(), os.LookupEnv, []string{"check", "--nats", uri, "--host", "this-machine", "--ssh", ssh}, &stdout, &stderr, judged, http.DefaultClient); code != 1 ||
		!strings.Contains(stderr.String(), fmt.Sprintf("process %d envoy-listener runs", writer.Process.Pid)) {
		t.Fatalf("control: check with the writer running = %d, want refused naming it:\n%s", code, stderr.String())
	}
}

func listenerUsers(t *testing.T) (config, seed string) {
	t.Helper()
	seed, public := testnats.User(t)
	_, watcher := testnats.User(t)
	return gkeUsers(t, public, watcher), seed
}

func listenerUserServer(t *testing.T) (server *testnats.Server, uri, seed string) {
	t.Helper()
	config, seed := listenerUsers(t)
	server, uri = testnats.StartConfig(t, config, []string{"-js"}, true)
	return server, uri, seed
}

func jetStream(t *testing.T, uri string) (*natsgo.Conn, natsgo.JetStreamContext) {
	t.Helper()
	conn := testnats.Connect(t, uri)
	t.Cleanup(conn.Close)
	js, err := conn.JetStream(testnats.MaxWait(t))
	if err != nil {
		t.Fatalf("jetstream: %v", err)
	}
	return conn, js
}

type streamRequests struct {
	server *testnats.Server
	conn   *natsgo.Conn
	sub    *natsgo.Subscription
}

func watchStreamRequests(t *testing.T, server *testnats.Server, conn *natsgo.Conn) *streamRequests {
	t.Helper()
	sub, err := conn.SubscribeSync("$JS.API.STREAM.>")
	if err != nil {
		t.Fatalf("watch the stream requests: %v", err)
	}
	if err := conn.Flush(); err != nil {
		t.Fatalf("watch the stream requests: %v", err)
	}
	return &streamRequests{server: server, conn: conn, sub: sub}
}

const runConnection = "envoy-infra-buckets"

func (r *streamRequests) take(t *testing.T) []string {
	t.Helper()
	awaitCommandConnectionsClosed(t, r.server)
	if err := r.conn.Flush(); err != nil {
		t.Fatalf("flush the stream request watch: %v", err)
	}
	queued, _, err := r.sub.Pending()
	if err != nil {
		t.Fatalf("count the queued stream requests: %v", err)
	}
	var requests []string
	for range queued {
		msg, err := r.sub.NextMsg(50 * time.Millisecond)
		if err != nil {
			t.Fatalf("read a queued stream request: %v", err)
		}
		if strings.HasPrefix(msg.Reply, racerInbox+".") {
			continue
		}
		if request := strings.TrimPrefix(msg.Subject, "$JS.API.STREAM."); !strings.HasSuffix(request, "."+bus.Stream) {
			requests = append(requests, request)
		}
	}
	return requests
}

func awaitCommandConnectionsClosed(t *testing.T, server *testnats.Server) {
	t.Helper()
	testwait.Until(t, "the server to read the end of each connection a run of the command made", func() (string, bool) {
		for _, connection := range server.Connections(t) {
			switch {
			case !strings.HasPrefix(connection.Name, runConnection):
			case connection.Stop == nil:
				return fmt.Sprintf("connection %d (%s) is open", connection.Cid, connection.Name), false
			case connection.Reason != "Client Closed":
				t.Fatalf("the server closed connection %d (%s) itself (%s), so its read loop may not have handled all it sent", connection.Cid, connection.Name, connection.Reason)
			}
		}
		return "", true
	})
}

func TestNoLineTheCommandWritesCarriesTheURLsCredential(t *testing.T) {
	t.Setenv(bus.ReplicasEnvVar, "")
	for _, name := range []string{"NATS_NKEY_SEED", "NATS_NKEY_SEED_FILE"} {
		t.Setenv(name, "")
		if err := os.Unsetenv(name); err != nil {
			t.Fatalf("unset %s: %v", name, err)
		}
	}
	const secret = "s3cret-token"
	uri, js := server(t)
	hub := strings.TrimPrefix(uri, "nats://")
	code, stdout, stderr := runCommand(t, &world{}, nil, "create", "--break-glass", "--operator", "op", "--bucket", bus.SessionBucket, "--nats", "user:"+secret+"@"+hub)
	if code != 0 || !strings.Contains(stderr, " on nats://"+hub+",") {
		t.Fatalf("create --break-glass over a scheme-less URL with a credential = %d, want 0 and a line naming the hub nats://%s\n%s%s", code, hub, stdout, stderr)
	}
	if strings.Contains(stdout+stderr, secret) {
		t.Fatalf("create --break-glass wrote the URL's credential:\n%s%s", stdout, stderr)
	}
	if _, err := js.StreamInfo("KV_" + bus.SessionBucket); err != nil {
		t.Fatalf("control: the break-glass run made no bucket, so its line was never written: %v", err)
	}
	_, user := testnats.User(t)
	refusing := strings.TrimPrefix(testnats.StartNkeyAuthorized(t, user), "nats://")
	fake := clocktest.New(time.Time{})
	fake.MoveAtEachArm(t)
	for _, args := range [][]string{
		{"create", "--break-glass", "--operator", "op", "--bucket", bus.SessionBucket},
		{"create"},
	} {
		code, stdout, stderr := runCommandOn(t, fake, os.LookupEnv, &world{}, nil, append(args, "--nats", "user:"+secret+"@"+refusing)...)
		if code != 1 || !strings.Contains(stderr, "connect to nats://"+refusing+":") {
			t.Fatalf("%q with a refused credential = %d, want 1 naming the server nats://%s without the credential\n%s%s", args, code, refusing, stdout, stderr)
		}
		if strings.Contains(stdout+stderr, secret) {
			t.Fatalf("%q wrote the URL's credential in its connect failure:\n%s%s", args, stdout, stderr)
		}
	}
}

func TestNoWordTheCommandCannotReadIsEchoed(t *testing.T) {
	seed, _ := testnats.User(t)
	const nowhere = "nats://127.0.0.1:1"
	for _, c := range []struct {
		name string
		args []string
		says string
	}{
		{"a stray argument", []string{"create", "--nats", nowhere, "--host", "box-1", seed}, `word 6 after "buckets" is no flag and no flag's value`},
		{"a stray argument after --", []string{"check", "--host", "box-1", "--", seed}, `word 5 after "buckets" is no flag and no flag's value`},
		{"a malformed number", []string{"create", "--nats", nowhere, "--host", "box-1", "--replicas", seed}, "--replicas: a malformed value"},
		{"a malformed number after =", []string{"create", "--nats", nowhere, "--host", "box-1", "--replicas=" + seed}, "--replicas: a malformed value"},
		{"a malformed boolean", []string{"create", "--nats", nowhere, "--host", "box-1", "--this-machine=" + seed}, "--this-machine: a malformed value"},
		{"an unknown flag", []string{"create", "--nats", nowhere, "--" + seed}, "a flag this command does not take, or a malformed one"},
		{"a flag of bad syntax", []string{"create", "---" + seed}, "a flag this command does not take, or a malformed one"},
		{"a seed as --host", []string{"create", "--nats", nowhere, "--host", seed}, "--host: an nkey seed, which is never an argument"},
		{"a seed inside --bucket", []string{"create", "--nats", nowhere, "--host", "box-1", "--bucket", "x-" + seed}, "--bucket: an nkey seed, which is never an argument"},
	} {
		t.Run(c.name, func(t *testing.T) {
			w := &world{hostAnswers: map[string][]string{"box-1": {clean(150)}}}
			code, stdout, stderr := runCommand(t, w, nil, c.args...)
			if strings.Contains(stdout+stderr, seed) || strings.Contains(stdout+stderr, seed[:20]) {
				t.Fatalf("%s echoed the seed (exit %d):\n%s%s", c.name, code, stdout, stderr)
			}
			if code != 2 || !strings.Contains(stderr, c.says) || len(w.calls) != 0 {
				t.Fatalf("%s = %d, calls %d, want the usage error %q before any proof\n%s", c.name, code, len(w.calls), c.says, stderr)
			}
		})
	}
}

func TestAReplicaCountOutsideOneToFiveIsAUsageError(t *testing.T) {
	const nowhere = "nats://127.0.0.1:1"
	for _, c := range []struct {
		env  string
		args []string
		says string
	}{
		{"", []string{"--replicas", "6"}, "--replicas 6"},
		{"", []string{"--replicas", "0"}, "--replicas 0"},
		{"", []string{"--replicas", "-1"}, "--replicas -1"},
		{"6", nil, bus.ReplicasEnvVar + ` "6"`},
		{"three", nil, bus.ReplicasEnvVar + ` "three"`},
		{"6", []string{"--break-glass", "--operator", "op", "--bucket", bus.SessionBucket}, bus.ReplicasEnvVar + ` "6"`},
	} {
		t.Run(fmt.Sprintf("%s=%q %v", bus.ReplicasEnvVar, c.env, c.args), func(t *testing.T) {
			t.Setenv(bus.ReplicasEnvVar, c.env)
			args := append([]string{"create", "--nats", nowhere}, c.args...)
			w := &world{hostAnswers: map[string][]string{"box-1": {clean(150)}}}
			code, stdout, stderr := runCommand(t, w, nil, args...)
			if code != 2 || !strings.Contains(stderr, c.says) || !strings.Contains(stderr, "from 1 to 5") || len(w.calls) != 0 {
				t.Fatalf("%q = %d, want the usage error naming %s and 1 to 5, before any proof (%v)\n%s%s", args, code, c.says, w.calls, stdout, stderr)
			}
		})
	}
}

func TestCreateMakesTheCopiedBucketsAtTheDeploymentsCopies(t *testing.T) {
	t.Parallel()
	cluster := testnats.StartCluster(t, 3)
	uri := cluster.Servers[0].URL()
	_, js := jetStream(t, uri)
	for _, step := range []struct {
		name     string
		replicas string
		args     []string
		buckets  []string
		copies   int
	}{
		{"control: neither setting", "", []string{"create", "--bucket", bus.SessionBucket}, []string{bus.SessionBucket}, 1},
		{"--replicas 3", "", []string{"create", "--replicas", "3", "--bucket", bus.InterestBucket, "--bucket", bus.RoleClaimBucket},
			[]string{bus.InterestBucket, bus.RoleClaimBucket}, 3},
		{"ENVOY_NATS_REPLICAS=3", "3", []string{"create", "--bucket", bus.KnownSessionBucket}, []string{bus.KnownSessionBucket}, 3},
		{"--break-glass at ENVOY_NATS_REPLICAS=3", "3", []string{"create", "--break-glass", "--operator", "op", "--bucket", bus.CIStateBucket}, []string{bus.CIStateBucket}, 3},
	} {
		w := &world{hostAnswers: map[string][]string{"box-1": {clean(150)}}}
		if code, stdout, stderr := runCommandOn(t, clock.Real(), testEnv(step.replicas, ""), w, nil, append(step.args, "--nats", uri)...); code != 0 {
			t.Fatalf("%s: %v = %d\n%s%s", step.name, step.args, code, stdout, stderr)
		}
		for _, bucket := range step.buckets {
			info, err := js.StreamInfo("KV_" + bucket)
			if err != nil {
				t.Fatalf("%s: read %s: %v", step.name, bucket, err)
			}
			placed := 0
			if info.Cluster != nil {
				placed = 1 + len(info.Cluster.Replicas)
			}
			if info.Config.Replicas != step.copies || placed != step.copies {
				t.Fatalf("%s: %s has %d copies configured and %d placed, want %d", step.name, bucket, info.Config.Replicas, placed, step.copies)
			}
		}
	}
}

// If this test fails because it is brittle, delete it.
func TestABucketNamedTwiceIsOneBucket(t *testing.T) {
	t.Setenv(bus.ReplicasEnvVar, "")
	server, uri, seed := listenerUserServer(t)
	t.Setenv("NATS_NKEY_SEED", seed)
	watcher, _ := jetStream(t, uri)
	requests := watchStreamRequests(t, server, watcher)
	stream := "KV_" + bus.SessionBucket
	code, stdout, stderr := runCommand(t, &world{}, nil, "create", "--break-glass", "--operator", "op", "--bucket", bus.SessionBucket, "--bucket", bus.SessionBucket, "--nats", uri)
	if code != 0 || stdout != "created "+bus.SessionBucket+" (1 copies)"+uncertainCreateSuffix || strings.Count(stderr, "break-glass: operator op creates") != 1 {
		t.Fatalf("create --break-glass with %s named twice = %d, want it created and logged once\n%s%s", bus.SessionBucket, code, stdout, stderr)
	}
	if got, want := requests.take(t), []string{"INFO." + stream, "INFO." + stream, "CREATE." + stream, "INFO." + stream, "INFO." + stream}; !slices.Equal(got, want) {
		t.Fatalf("create --break-glass with %s named twice sent %v, want %v", bus.SessionBucket, got, want)
	}
}

// envoy-infra buckets create makes every operator-managed bucket as a user granted exactly
// natsgrant.BucketsCreate, the grant that the auth service answers the buckets Job with, and that
// grant is the command's static grant less each restore and restore chunk.
func TestCreateRunsUnderTheCalloutsGrantWithNoRestore(t *testing.T) {
	t.Setenv(bus.ReplicasEnvVar, "")
	publish, subscribe := Grant()
	grant := natsgrant.BucketsCreate()
	lessRestore := slices.DeleteFunc(slices.Clone(publish), func(subject string) bool { return strings.Contains(subject, "RESTORE") })
	if len(lessRestore) == len(publish) {
		t.Fatal("Grant() holds no restore, so the comparison takes nothing out")
	}
	if !slices.Equal(slices.Sorted(slices.Values(grant.Publish)), slices.Sorted(slices.Values(lessRestore))) || !slices.Equal(grant.Subscribe, subscribe) {
		t.Fatalf("natsgrant.BucketsCreate() = %v %v, want Grant() less its restores, %v %v", grant.Publish, grant.Subscribe, lessRestore, subscribe)
	}
	seed, public := testnats.User(t)
	_, uri := testnats.StartConfig(t, grantConfig(t, public, grant.Publish, grant.Subscribe), []string{"-js"}, false)
	t.Setenv("NATS_NKEY_SEED", seed)
	code, stdout, stderr := runCommand(t, &world{}, nil, "create", "--nats", uri)
	if code != 0 {
		t.Fatalf("create as a user granted exactly natsgrant.BucketsCreate() = %d:\n%s%s", code, stdout, stderr)
	}
	for _, bucket := range bus.CopiedBuckets() {
		if !strings.Contains(stdout, "created "+bucket+" (1 copies)") {
			t.Errorf("create made no %s:\n%s", bucket, stdout)
		}
	}
}
