package buckets

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
<<<<<<< 2e76f7cbe5866f3c910b1876746a3d1944d73517
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
||||||| 850fcf21ea2d00c55996860cfb79392f4815eafd
	"os"
=======
>>>>>>> a6dc94981516ef2b8a52e8b88e390d9e72322551
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/infra/core"
<<<<<<< 2e76f7cbe5866f3c910b1876746a3d1944d73517
||||||| 850fcf21ea2d00c55996860cfb79392f4815eafd
	"github.com/sjawhar/envoy/infra/writerhold"
=======
	"github.com/sjawhar/envoy/infra/internal/operatorname"
	"github.com/sjawhar/envoy/infra/writerhold"
>>>>>>> a6dc94981516ef2b8a52e8b88e390d9e72322551
	"github.com/sjawhar/envoy/internal/bus"
<<<<<<< 2e76f7cbe5866f3c910b1876746a3d1944d73517
||||||| 850fcf21ea2d00c55996860cfb79392f4815eafd
	"github.com/sjawhar/envoy/internal/holdrecord"
=======
	"github.com/sjawhar/envoy/internal/holdrecord"
	"github.com/sjawhar/envoy/internal/streamset"
>>>>>>> a6dc94981516ef2b8a52e8b88e390d9e72322551
	"github.com/sjawhar/envoy/internal/testnats"
)

<<<<<<< 2e76f7cbe5866f3c910b1876746a3d1944d73517
// world is what the fake kubectl and ssh answer: the pods the API lists, each node's runtime list
// (or the error reading it), and each host query's output, this machine's (--this-machine, run
// through sh) under the key here. hostAnswers is consumed in order, one answer a query.
type world struct {
	pods        string
	nodes       string
	running     map[string]string
	runningErr  map[string]error
	hostAnswers map[string][]string
	hostErr     map[string]error
	// hang names the programs ("kubectl", or the ssh program) whose calls never answer until
	// their context ends, as a connected request that stops answering does.
	hang  map[string]bool
	calls []string
}

const noPods = `{"items":[]}`

// here is the key of world's answers to the host query --this-machine runs through sh.
const here = "this machine"

func clean(processes int) string {
	return fmt.Sprintf("processes=%d\n%s\n", processes, hostQueryDone)
}

func (w *world) run(ctx context.Context, name string, args ...string) ([]byte, error) {
	w.calls = append(w.calls, name+" "+strings.Join(args, " "))
	if w.hang[name] {
		<-ctx.Done()
		return nil, ctx.Err()
	}
	if name == "kubectl" {
		if len(args) > 2 && args[0] == "--context" {
			args = args[2:]
		}
		if !strings.HasPrefix(args[0], "--request-timeout=") {
			return nil, fmt.Errorf("kubectl called without its request timeout: %v", args)
		}
		args = args[1:]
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

// A kubectl or ssh call that stops answering is ended at subprocessTimeout and blocks the proof,
// so the command answers, refused, rather than waiting until the operator interrupts it. A call
// with no deadline fails this test: the command would never return.
func TestACallThatStopsAnsweringBlocksTheProofWithinItsBound(t *testing.T) {
	saved := subprocessTimeout
	subprocessTimeout = 200 * time.Millisecond
	t.Cleanup(func() { subprocessTimeout = saved })
	uri, _ := server(t)
	for _, c := range []struct {
		program string
		args    []string
		blocked string
	}{
		{"kubectl", []string{"--kube-context", "prod"}, "kubernetes prod: list pods: kubectl did not finish within 200ms"},
		{"ssh", []string{"--host", "box-1"}, "host box-1: unreachable or the query failed: ssh did not finish within 200ms"},
	} {
		t.Run(c.program, func(t *testing.T) {
			w := &world{hang: map[string]bool{c.program: true}}
			answered := make(chan [3]string, 1)
			go func() {
				code, stdout, stderr := runCommand(t, w, nil, append([]string{"check", "--nats", uri}, c.args...)...)
				answered <- [3]string{strconv.Itoa(code), stdout, stderr}
			}()
			select {
			case got := <-answered:
				if got[0] != "1" || !strings.Contains(got[2], c.blocked) {
					t.Fatalf("check with a %s call that never answers = %s, want refused naming %q\n%s%s", c.program, got[0], c.blocked, got[1], got[2])
				}
			case <-time.After(15 * time.Second):
				t.Fatalf("check with a %s call that never answers had not returned after 15s", c.program)
			}
		})
||||||| 850fcf21ea2d00c55996860cfb79392f4815eafd
// noHold is the Deps of a run that must reach no hold: a break-glass create or a usage error. A
// call of either opener fails the test.
func noHold(t *testing.T) writerhold.Deps {
	return writerhold.Deps{
		Records: func(context.Context, writerhold.HubFlags, bool) (*holdrecord.Client, error) {
			t.Error("the run opened the broker's hold routes")
			return nil, errors.New("no hold here")
		},
		Operator: func(context.Context, writerhold.HubFlags) (*writerhold.Operator, error) {
			t.Error("the run opened the hub as the operator")
			return nil, errors.New("no hold here")
		},
=======
// noHold is the Deps of a run that must reach no hold: a usage error, or a URL the command refuses
// before it opens anything. A call of either opener fails the test.
func noHold(t *testing.T) writerhold.Deps {
	return writerhold.Deps{
		Records: func(context.Context, writerhold.HubFlags, bool) (*holdrecord.Client, error) {
			t.Error("the run opened the broker's hold routes")
			return nil, errors.New("no hold here")
		},
		Operator: func(context.Context, writerhold.HubFlags) (*writerhold.Operator, error) {
			t.Error("the run opened the hub as the operator")
			return nil, errors.New("no hold here")
		},
>>>>>>> a6dc94981516ef2b8a52e8b88e390d9e72322551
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

// server starts a NATS server of the test's own and returns its URL and a JetStream context on it.
func server(t *testing.T) (string, natsgo.JetStreamContext) {
	t.Helper()
	_, uri := testnats.Start(t)
	_, js := jetStream(t, uri)
	return uri, js
}

func runCommand(t *testing.T, w *world, client *http.Client, args ...string) (int, string, string) {
	t.Helper()
	var stdout, stderr bytes.Buffer
	if client == nil {
		client = http.DefaultClient
	}
	code := command(context.Background(), args, &stdout, &stderr, w.run, client)
	return code, stdout.String(), stderr.String()
}

func created(t *testing.T, js natsgo.JetStreamContext, bucket string) time.Time {
	t.Helper()
	return streamOf(t, js, bucket).Created
}

// Every writer proven ended, check says so and changes nothing. The kubelet's runtime list of every
// node is read, and the host query is taken once.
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
}

// Each thing that may still run a writer refuses, and leaves the bucket as it was: a pod the API
// lists, a force-deleted pod its node's runtime still runs, a node whose runtime list does not
// answer, a host running envoy-listener, an unreachable host, a host query cut short or reading no
// process, and an open writer connection in the census.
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

// A first deployment's server holds no notification stream and no bucket: check --first-deployment
// proves it beside the inventory, and create then makes every copied bucket with its
// configuration. A server a listener has connected to holds the stream, and --first-deployment
// refuses it.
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

// makeBuckets creates each of buckets with its copied configuration, as `envoy-infra buckets
// create` makes it.
func makeBuckets(t *testing.T, js natsgo.JetStreamContext, buckets ...string) {
	t.Helper()
	for _, bucket := range buckets {
		config, _ := bus.CopiedBucketConfig(bucket, 1)
		if _, err := js.CreateKeyValue(&config); err != nil {
			t.Fatalf("create %s: %v", bucket, err)
		}
	}
}

// bucketFlags is each of buckets as a --bucket flag.
func bucketFlags(buckets ...string) []string {
	var flags []string
	for _, bucket := range buckets {
		flags = append(flags, "--bucket", bucket)
	}
	return flags
}

// A create whose buckets all exist with their own configuration exits 0: it changes nothing, runs
// no proof (noProof fails the test if any part of one runs), says that each bucket is present, and
// leaves each as it was. That holds for the four buckets a listener with no GitHub route copies,
// the single-node compose file's, named with --bucket, and for every copied bucket, named by none.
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

// No inventory is a usage error for check, with --first-deployment as without it: an empty server
// is no proof that no writer runs (a hub on a new disk is empty while its old clients still run),
// so nothing would be proven. --this-machine alone is an inventory, of the machine the command
// runs on, and a command that takes no such flag fails here too.
func TestTheCommandNeedsAnInventory(t *testing.T) {
	for _, args := range [][]string{
		{"check", "--nats", "nats://127.0.0.1:1"},
		{"check", "--nats", "nats://127.0.0.1:1", "--first-deployment"},
	} {
		code, _, stderr := runCommand(t, &world{}, nil, args...)
		if code != 2 || !strings.Contains(stderr, "name every place a writer of the deployment runs") {
			t.Fatalf("%v with no inventory = %d: %s", args, code, stderr)
		}
	}
	code, _, stderr := runCommand(t, &world{}, nil, "check", "--nats", "nats://127.0.0.1:1", "--host", "box-1", "--bucket", "legion_agents")
	if code != 2 || !strings.Contains(stderr, "legion_agents is no bucket a listener copies") {
		t.Fatalf("check of a bucket no listener copies = %d: %s", code, stderr)
	}
	// --this-machine names a place: the run goes on to connect, and fails there, at a closed port.
	code, _, stderr = runCommand(t, &world{}, nil, "check", "--nats", "nats://127.0.0.1:1", "--this-machine")
	if code != 1 || !strings.Contains(stderr, "connect to nats://127.0.0.1:1") {
		t.Fatalf("check --this-machine = %d, want past the inventory check and refused at the connect: %s", code, stderr)
	}
}

// fixtureSecret is a credential a test hands the command: random, so no literal of the source reads
// as one and no word of it is on a line for any other reason, and tag names it in a failure. Its "+"
// is no host name character, so a host read from it fails its lookup at once: Go's resolver refuses
// a name that is no domain name before it asks DNS.
func fixtureSecret(tag string) string {
	return tag + "+" + rand.Text()
}

// A --nats URL the command cannot read prints no part of itself. One whose user info does not parse
// fails nats.go's own parse with a *url.Error, whose text quotes the whole URL, password included;
// one whose user or password holds a `/` ends its authority there, so it parses with the
// credential's head as its host, which nats.go dials, and the failed lookup names that head; one
// with white space at either end reads well once bus trims it, while nats.go parses it as given. The
// command refuses each before any dial, the last naming the white space. One with no user info that
// nats.go cannot parse, such as a port that is no number, passes those refusals and fails nats.go's
// parse with that *url.Error, which the command prints as the first's fixed text. The command
// reaches nats.go with any URL, since it sets bus.AllowRemoteEnvVar. Check, create and
// break-glass create print the same text for each: no part of the URL, not even the host.
// Only check takes --this-machine.
// A connect that prints `lookup <the credential's head>: no such host` for the two URLs that parse
// fails this test, and so does one that tries a URL with white space at either end ten times, a
// second apart, and then refuses it with the first's text, which does not name the white space.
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

// --this-machine queries the machine the command runs on with no ssh: the host query, run through
// sh -c, judged as a host's. It refuses while a writer process runs, naming it under "this
// machine", passes on a machine where none runs, and blocks on a query that failed, did not run to
// its end or read no process. No ssh is run. The session bucket alone is named, so the writers are
// the listener's names alone. A command that takes no --this-machine fails every case, a usage
// error.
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

// A --this-machine proof by a command that is process 1 of its PID namespace blocks, and runs no
// query: such a command is a container's entrypoint in a PID namespace of its own, whose query
// would read that container's processes alone and call the machine clean. The same command with any
// other process id runs the query and is judged by its answer. Without the check, the process-1
// case ran the query and passed on a clean answer.
func TestThisMachineBlocksAsProcessOneOfItsNamespace(t *testing.T) {
	for _, c := range []struct {
		pid     int
		blocked bool
		calls   int
	}{{1, true, 0}, {4242, false, 1}} {
		w := &world{hostAnswers: map[string][]string{here: {clean(180)}}}
		f := fence{thisMachine: true, pid: c.pid, run: w.run}
		var out bytes.Buffer
		blockers := f.proveThisMachine(context.Background(), &out)
		if blocked := len(blockers) > 0; blocked != c.blocked || len(w.calls) != c.calls {
			t.Fatalf("pid %d: blockers %q, calls %q; want blocked %t and %d calls", c.pid, blockers, w.calls, c.blocked, c.calls)
		}
		if c.blocked && !strings.Contains(blockers[0], "process 1 of its PID namespace") {
			t.Fatalf("pid 1 blocked with %q, want it to name process 1 of its PID namespace", blockers[0])
		}
	}
}

// --this-machine runs the real host query here: it refuses while a real stand-in named
// envoy-listener runs, naming its pid, and passes once the stand-in has ended. The query is the
// one --host sends (TestTheHostQuerySeesARealWriterProcessUnderEachOfItsNamesUntilItEnds), and only
// the stand-in's own line is judged, since this machine may run writers of its own. A command that
// takes no --this-machine fails this test with a usage error.
func TestThisMachineRefusesARealWriterProcessUntilItEnds(t *testing.T) {
	uri, _ := server(t)
	writer := startStandIn(t, "envoy-listener")
	judged := ownProcesses(func() []*exec.Cmd { return []*exec.Cmd{writer} })
	var stdout, stderr bytes.Buffer
	code := command(context.Background(), []string{"check", "--nats", uri, "--this-machine"}, &stdout, &stderr, judged, http.DefaultClient)
	if want := fmt.Sprintf("this machine: process %d envoy-listener runs", writer.Process.Pid); code != 1 || !strings.Contains(stderr.String(), want) {
		t.Fatalf("check --this-machine while the stand-in runs = %d, want refused naming %q\n%s%s", code, want, stdout.String(), stderr.String())
	}
	_ = writer.Process.Kill()
	_ = writer.Wait()
	stdout.Reset()
	stderr.Reset()
	if code := command(context.Background(), []string{"check", "--nats", uri, "--this-machine"}, &stdout, &stderr, judged, http.DefaultClient); code != 0 || !strings.Contains(stdout.String(), "proven: this machine: none of its") {
		t.Fatalf("check --this-machine once the stand-in ended = %d, want proven\n%s%s", code, stdout.String(), stderr.String())
	}
}

// The command is run from an operator's workstation against the deployment's hub, which is on
// another machine: it connects to such a server rather than refusing it as bus.Connect refuses a
// non-loopback server by default (ENVOY_ALLOW_REMOTE_NATS). The control is bus.Connect itself with
// the process environment, which refuses the same URL. The .invalid name never resolves, so the
// command's connect fails, for its own reason, not the refusal's. A command that refuses a
// non-loopback server as bus.Connect does fails this test.
func TestTheCommandReachesAServerOnAnotherMachine(t *testing.T) {
	const remote = "nats://envoy-buckets-test.invalid:4222"
	if _, err := bus.Connect([]string{remote}); !errors.Is(err, bus.ErrRemoteNATS) {
		t.Fatalf("control: bus.Connect(%s) = %v, want the remote refusal", remote, err)
	}
	w := &world{hostAnswers: map[string][]string{"box-1": {clean(150)}}}
	code, stdout, stderr := runCommand(t, w, nil, "check", "--nats", remote, "--host", "box-1")
	if code != 1 || strings.Contains(stderr, bus.ErrRemoteNATS.Error()) || !strings.Contains(stderr, "connect to "+remote) {
		t.Fatalf("check against a server on another machine = %d, want a connect attempt, not the remote refusal\n%s%s", code, stdout, stderr)
	}
}

// The command takes its replies under its own inbox prefix (InboxPrefix), so a NATS user granted
// subscribe on _INBOX_envoy_buckets.> alone - the deployment's buckets user - can run it: here it
// creates a bucket through that user. The control is the same user on a connection with nats.go's
// default _INBOX prefix, which gets no JetStream answer: the grant bites. A command that takes its
// replies on the default prefix fails this test as the control does.
func TestAUserGrantedOnlyTheCommandsInboxRunsIt(t *testing.T) {
	seed, public := testnats.User(t)
	_, uri := testnats.StartConfig(t, testnats.SubscribeGrantConfig(public, InboxPrefix+".>"), []string{"-js"}, false)
	t.Setenv("NATS_NKEY_SEED", seed)

	control, err := testnats.ConnectSeed(t, uri, seed)
	if err != nil {
		t.Fatalf("control: connect as the user: %v", err)
	}
	defer control.Close()
	controlJS, err := control.JetStream(natsgo.MaxWait(2 * time.Second))
	if err != nil {
		t.Fatalf("control: jetstream: %v", err)
	}
	if _, err := controlJS.AccountInfo(); err == nil {
		t.Fatal("control: the user got a JetStream answer on the default _INBOX prefix, so its grant does not restrict replies")
	}

	code, stdout, stderr := runCreate(t, "create", "--nats", uri, "--bucket", bus.SessionBucket)
	if code != 0 || !strings.Contains(stdout, "created "+bus.SessionBucket+" (1 copies)"+uncertainCreateSuffix) {
		t.Fatalf("create as a user granted only %s.> = %d\n%s%s", InboxPrefix, code, stdout, stderr)
	}
}

// grantConfig is the authorization of a server whose one restricted user, the nkey user public, may
// publish only to publish and subscribe only to subscribe, and whose users unrestricted, each an
// nkey user's public key, may do anything, as the hub's users are rendered (core.Authorization).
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

// A NATS user granted exactly Grant() - the deployment's buckets user - runs every step the command
// has, and the restore after check, against a real server, with no refusal: check
// --first-deployment, create, check, the restore of each copied bucket as `nats stream restore
// --inbox-prefix=_INBOX_envoy_buckets` runs it (restoreAs), and create again. check takes the
// inventory (--host box-1), and create none. recreate refuses before it connects
// (recreateRefusal), so it is no step here.
//
// Both directions are proven. The controls remove one subject at a time from the grant and run the
// step that needs it, which the server refuses, exit 1. And every subject Grant() holds is one the
// steps send: an operator's connection with no echo watches every $JS.API and $JS.SNAPSHOT subject
// a client publishes to, so it sees the granted user's requests alone, and a granted subject no
// request matches fails the row naming it.
// A command that takes its replies on nats.go's default _INBOX prefix fails this test: a user
// granted its own inbox alone is refused.
func TestAUserGrantedExactlyTheCommandsGrantRunsEveryStep(t *testing.T) {
	t.Setenv(bus.ReplicasEnvVar, "")
	// A control's refused create or read is sent again until refusalWait (untilGranted): a second
	// here, not 180.
	shortenRefusalWait(t, time.Second, 100*time.Millisecond)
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
		code, stdout, stderr := runCommand(t, w, nil, withInventory(append(append([]string{}, args...), "--nats", uri)...)...)
		return code, stdout + stderr
	}
	// sent is each $JS.API and $JS.SNAPSHOT subject the granted user published to in the run of
	// every step, as the operator's watch saw it.
	var sent []string
	t.Run("every step with the whole grant", func(t *testing.T) {
		seed, public := testnats.User(t)
		operatorSeed, operator := testnats.User(t)
		_, uri := testnats.StartConfig(t, grantConfig(t, public, publish, subscribe, operator), []string{"-js"}, false)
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
		// The restore after check: the operator takes each copied bucket's snapshot and deletes the
		// bucket, and the granted user restores it.
		operatorJS, err := watcher.JetStream()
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
			if err := restoreAs(user, stream, config, state, data); err != nil {
				t.Fatalf("the restore of %s as a user granted exactly Grant(): %v", stream, err)
			}
		}
		step("create")
		if err := user.Flush(); err != nil {
			t.Fatalf("flush the granted user: %v", err)
		}
		if err := watcher.Flush(); err != nil {
			t.Fatalf("flush the operator's watch: %v", err)
		}
		for _, watch := range watches {
			for {
				msg, err := watch.NextMsg(100 * time.Millisecond)
				if err != nil {
					break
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

// The host query, run on this machine, sees a real process under every name this repository runs a
// writer as - the listener as envoy-listener, as listener (`go run`, dev-stack.sh, e2e-refill.sh)
// and as the held-port wrapper, Dispatch as envoy-dispatch, dispatch and a two-build dispatch-<x> -
// by its pid, and no longer once it has ended: the instrument the fence trusts can fail. The
// command, through an ssh that runs the query here, refuses while each runs and names it. Other
// writers may run on the machine, so only each started process's own line is judged.
//
// A query that knows only envoy-listener and envoy-dispatch fails the listener and dispatch cases.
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
			code := command(context.Background(), []string{"check", "--nats", uri, "--host", "this-machine", "--ssh", ssh}, &stdout, &stderr, execRunner, http.DefaultClient)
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

// startStandIn runs a copy of sleep named name for the test's length, a stand-in for a writer the
// host query reads by name, and returns it.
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

// localSSH is a program taking ssh's arguments that runs the remote command here.
func localSSH(t *testing.T) string {
	t.Helper()
	ssh := filepath.Join(t.TempDir(), "local-ssh")
	if err := os.WriteFile(ssh, []byte("#!/bin/sh\nfor last; do :; done\nexec sh -c \"$last\"\n"), 0o755); err != nil {
		t.Fatalf("write the local ssh: %v", err)
	}
	return ssh
}

// running reports whether process still runs under name (its /proc/<pid>/comm).
func running(process *exec.Cmd, name string) bool {
	comm, err := os.ReadFile(fmt.Sprintf("/proc/%d/comm", process.Process.Pid))
	return err == nil && strings.TrimSpace(string(comm)) == name[:min(len(name), 15)]
}

// ownProcesses is a Runner that runs the real host query here (execRunner, through localSSH) and
// drops every writer line but those of the processes own names: this machine may run writers of its
// own (a dev box runs listeners), and a test judges only the stand-ins it started.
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

// Every check prints the best-effort warning first, on standard error, whatever it then does: a
// run whose proof holds, a refused one, a usage error. A check that prints no warning fails its
// row. create takes no proof and prints none, its own usage errors included, and recreate prints
// its refusal alone.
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

// `envoy-infra buckets --help` lists every flag the command takes. The usage is written by hand,
// so each flag of the flag set, read from the flag package's own listing (an action's --help), is
// looked for in it as a line of its own. A usage that leaves out a flag the command takes, such as
// --ssh, which infra/README.md documents, fails this test.
func TestTheUsageListsEveryFlag(t *testing.T) {
	_, _, listing := runCommand(t, &world{}, nil, "check", "--help")
	defined := regexp.MustCompile(`(?m)^  -([a-z-]+)`).FindAllStringSubmatch(listing, -1)
	if len(defined) == 0 {
		t.Fatalf("`check --help` listed no flag, so nothing was compared:\n%s", listing)
	}
	code, _, help := runCommand(t, &world{}, nil, "--help")
	if code != 0 {
		t.Fatalf("--help = %d, want 0:\n%s", code, help)
	}
	for _, flag := range defined {
		if !regexp.MustCompile(`(?m)^  --` + flag[1] + `\b`).MatchString(help) {
			t.Errorf("--help lists no --%s, which the command takes:\n%s", flag[1], help)
		}
	}
	t.Logf("compared the %d flags the command takes with --help", len(defined))
}

// BEST EFFORT - INVERT WHEN THE SERVER-SIDE HOLD LEAVES NO WRITER A CONNECTION. A
// writer on a host the operator did not name gets past the check: check proves that no writer runs
// while it runs. Today's outcome, asserted so that the hold, which excludes every writer at the
// server whatever host it runs on, has to invert it. The same writer named with --host refuses, so
// the pass is not vacuous.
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

// BEST EFFORT - INVERT WHEN THE SERVER-SIDE HOLD LEAVES NO WRITER A CONNECTION. A
// writer whose binary was renamed gets past the host check, which reads process names: check
// proves that no writer runs while the renamed writer runs on the named host. The hold refuses and
// kicks its connection whatever its name. The stand-in runs throughout, so the pass is not vacuous.
func TestBestEffortProofMissesARenamedBinaryUntilTheServerSideHoldLands(t *testing.T) {
	uri, _ := server(t)
	renamed := startStandIn(t, "renamed-writer")
	var stdout, stderr bytes.Buffer
	code := command(context.Background(), []string{"check", "--nats", uri, "--host", "this-machine", "--ssh", localSSH(t), "--bucket", bus.SessionBucket}, &stdout, &stderr,
		ownProcesses(func() []*exec.Cmd { return []*exec.Cmd{renamed} }), http.DefaultClient)
	if !running(renamed, "renamed-writer") {
		t.Fatal("the renamed stand-in ended during the proof, so the test proves nothing")
	}
	if code != 0 || !strings.Contains(stdout.String(), "proven: no writer of the buckets runs") {
		t.Fatalf("check while a renamed writer runs = %d, want today's best-effort outcome, proven:\n%s%s", code, stdout.String(), stderr.String())
	}
}

// BEST EFFORT - INVERT WHEN THE SERVER-SIDE HOLD LEAVES NO WRITER A CONNECTION.
// check holds nothing once it returns: a writer starts after it, and the operator's restore (here
// the bucket created as `nats stream restore` creates it) goes ahead under that writer with nothing
// refusing it. The hold, kept through the restore, refuses the writer's connection. A second check
// now refuses, so the writer is real.
func TestBestEffortCheckHoldsNothingThroughARestoreUntilTheServerSideHoldLands(t *testing.T) {
	uri, js := server(t)
	ssh := localSSH(t)
	var writer *exec.Cmd
	judged := ownProcesses(func() []*exec.Cmd { return []*exec.Cmd{writer} })
	var stdout, stderr bytes.Buffer
	if code := command(context.Background(), []string{"check", "--nats", uri, "--host", "this-machine", "--ssh", ssh}, &stdout, &stderr, judged, http.DefaultClient); code != 0 {
		t.Fatalf("check before the writer starts = %d:\n%s%s", code, stdout.String(), stderr.String())
	}
	writer = startStandIn(t, "envoy-listener")
	config, _ := bus.CopiedBucketConfig(bus.SessionBucket, 1)
	if _, err := js.CreateKeyValue(&config); err != nil {
		t.Fatalf("the restore after check, under a writer = %v, want today's best-effort outcome, nothing refusing it", err)
	}
	stdout.Reset()
	stderr.Reset()
	if code := command(context.Background(), []string{"check", "--nats", uri, "--host", "this-machine", "--ssh", ssh}, &stdout, &stderr, judged, http.DefaultClient); code != 1 ||
		!strings.Contains(stderr.String(), fmt.Sprintf("process %d envoy-listener runs", writer.Process.Pid)) {
		t.Fatalf("control: check with the writer running = %d, want refused naming it:\n%s", code, stderr.String())
	}
}

// listenerUsers is the authorization of a hub with two users: a listener's, the nkey user the hub
// renders for the in-cluster gke listener, holding exactly core.ListenerHostPermissions("gke"); and
// a watcher, which a client presenting no credential becomes and which may do anything, so the test
// reads streams and stream requests through it. It returns the authorization and the listener
// user's seed.
func listenerUsers(t *testing.T) (config, seed string) {
	t.Helper()
	seed, public := testnats.User(t)
	_, watcher := testnats.User(t)
	return gkeUsers(t, public, watcher), seed
}

// listenerUserServer starts a NATS server with listenerUsers' users, and returns its URL and the
// listener user's seed.
func listenerUserServer(t *testing.T) (uri, seed string) {
	t.Helper()
	config, seed := listenerUsers(t)
	_, uri = testnats.StartConfig(t, config, []string{"-js"}, true)
	return uri, seed
}

// jetStream opens the watcher's JetStream on uri (listenerUserServer), or on a server with no users.
func jetStream(t *testing.T, uri string) (*natsgo.Conn, natsgo.JetStreamContext) {
	t.Helper()
	conn := testnats.Connect(t, uri)
	t.Cleanup(conn.Close)
	js, err := conn.JetStream()
	if err != nil {
		t.Fatalf("jetstream: %v", err)
	}
	return conn, js
}

// streamRequests records each request of a stream's JetStream API ($JS.API.STREAM.<verb>.<stream>)
// as it reaches the server.
type streamRequests struct {
	conn *natsgo.Conn
	sub  *natsgo.Subscription
}

func watchStreamRequests(t *testing.T, conn *natsgo.Conn) *streamRequests {
	t.Helper()
	sub, err := conn.SubscribeSync("$JS.API.STREAM.>")
	if err != nil {
		t.Fatalf("watch the stream requests: %v", err)
	}
	if err := conn.Flush(); err != nil {
		t.Fatalf("watch the stream requests: %v", err)
	}
	return &streamRequests{conn: conn, sub: sub}
}

// take returns each request since the last take, as <verb>.<stream> in the order they came, but
// those of the notification stream, whose info every connect reads (bus.Connect). The flush, a
// round trip after the run ended, leaves each request that reached the server queued here.
func (r *streamRequests) take(t *testing.T) []string {
	t.Helper()
	if err := r.conn.Flush(); err != nil {
		t.Fatalf("flush the stream request watch: %v", err)
	}
	var requests []string
	for {
		msg, err := r.sub.NextMsg(50 * time.Millisecond)
		if err != nil {
			return requests
		}
		if request := strings.TrimPrefix(msg.Subject, "$JS.API.STREAM."); !strings.HasSuffix(request, "."+bus.Stream) {
			requests = append(requests, request)
		}
	}
}

<<<<<<< 2e76f7cbe5866f3c910b1876746a3d1944d73517
// A --nats URL may carry its credential in its userinfo, a token or a user and password, which
// nats.go authenticates with, and bus.Connect takes it without a scheme too. No line the command
// writes carries that credential: neither the break-glass line, which names the hub, nor the
// connect failure of either path. A break-glass line that names the scheme-less URL whole fails
// this test, since that URL parses as the scheme "user" with no host and the whole carries the
// token, and so does a connect failure that prints --nats as it was given.
func TestNoLineTheCommandWritesCarriesTheURLsCredential(t *testing.T) {
	t.Setenv(bus.ReplicasEnvVar, "")
	// No nkey seed, from either variable: the run connects with the URL's userinfo alone. t.Setenv
	// puts each back when the test ends.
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
	for _, args := range [][]string{
		{"create", "--break-glass", "--operator", "op", "--bucket", bus.SessionBucket},
		{"create"},
||||||| 850fcf21ea2d00c55996860cfb79392f4815eafd
// The single-node compose file's first `up`: the server holds no bucket, and `create --break-glass`
// creates each missing bucket at the deployment's copies, opens no hold, and logs one line per
// bucket naming the operator, the server and break-glass. Its next `up`, an upgrade beside the
// running listener, finds every bucket there, changes nothing and exits 0, which the compose file's
// every later `up` reaches.
func TestBreakGlassCreatesTheMissingBucketsAtTheFirstUp(t *testing.T) {
	t.Setenv(bus.ReplicasEnvVar, "")
	uri, _, seed := listenerUserServer(t)
	t.Setenv("NATS_NKEY_SEED", seed)
	single := []string{bus.InterestBucket, bus.RoleClaimBucket, bus.SessionBucket, bus.KnownSessionBucket}
	args := []string{"create", "--break-glass", "--operator", "compose", "--nats", uri}
	for _, bucket := range single {
		args = append(args, "--bucket", bucket)
	}
	code, stdout, stderr := runCommand(t, noHold(t), args...)
	if code != 0 || strings.Count(stdout, "created ") != len(single) || strings.Count(stderr, "break-glass: operator compose creates") != len(single) {
		t.Fatalf("the first up's create = %d, want every bucket created and logged\n%s%s", code, stdout, stderr)
	}
	_, js := jetStream(t, uri)
	for _, bucket := range single {
		if _, err := js.StreamInfo("KV_" + bucket); err != nil {
			t.Fatalf("the first up made no %s: %v", bucket, err)
		}
	}
	// The next up, an upgrade: the listener the first up started still serves, and every bucket is
	// there, so the run changes nothing and exits 0.
	listener, err := testnats.ConnectSeed(t, uri, seed, natsgo.Name("envoy-listener"))
	if err != nil {
		t.Fatalf("connect the listener: %v", err)
	}
	t.Cleanup(listener.Close)
	code, stdout, stderr = runCommand(t, noHold(t), args...)
	if code != 0 || !strings.Contains(stdout, "nothing to create") || strings.Contains(stdout, "created") {
		t.Fatalf("the next up's create beside the listener = %d, want 0 with nothing created\n%s%s", code, stdout, stderr)
	}
}

// A create that finds every bucket it names already there changes nothing, and needs no hold: it
// reads each bucket's stream on the operator's connection, says every one exists, and exits 0
// without opening the broker's hold routes for a hold. A run with one bucket missing goes on to its
// hold (its records opened); here the routes are closed, so it stops there, having created nothing.
func TestACreateWithEveryBucketThereNeedsNoHold(t *testing.T) {
	uri, _, _ := listenerUserServer(t)
	_, js := jetStream(t, uri)
	present := []string{bus.InterestBucket, bus.SessionBucket}
	for _, bucket := range present {
		config, _ := bus.CopiedBucketConfig(bucket, 1)
		if _, err := js.CreateKeyValue(&config); err != nil {
			t.Fatalf("create %s: %v", bucket, err)
		}
	}
	opened := 0
	d := writerhold.Deps{
		Records: func(context.Context, writerhold.HubFlags, bool) (*holdrecord.Client, error) {
			opened++
			return nil, errors.New("the hold routes are closed")
		},
		Operator: func(context.Context, writerhold.HubFlags) (*writerhold.Operator, error) {
			return &writerhold.Operator{Connect: func(context.Context) (*natsgo.Conn, error) { return natsgo.Connect(uri) }}, nil
		},
	}
	args := []string{"create", "--reason", "a deploy", "--broker-url", "https://broker", "--token-file", "/dev/null",
		"--verify-keys", "k", "--signing-key-secret", "s", "--probe-token-file", "p", "--nats", uri}
	run := func(buckets ...string) (int, string, string) {
		full := slices.Clone(args)
		for _, bucket := range buckets {
			full = append(full, "--bucket", bucket)
		}
		return runCommand(t, d, full...)
	}
	code, stdout, stderr := run(present...)
	if code != 0 || !strings.Contains(stdout, "nothing to create, so no hold is set") || opened != 0 {
		t.Fatalf("create with every bucket there = %d, hold routes opened %d times\n%s%s", code, opened, stdout, stderr)
	}
	code, stdout, stderr = run(bus.InterestBucket, bus.RoleClaimBucket)
	if code != 1 || !strings.Contains(stderr, "the hold routes are closed") || strings.Contains(stdout, "created") {
		t.Fatalf("create with a bucket missing = %d, want it to reach its hold and stop there\n%s%s", code, stdout, stderr)
	}
	if _, err := js.StreamInfo("KV_" + bus.RoleClaimBucket); !errors.Is(err, natsgo.ErrStreamNotFound) {
		t.Fatalf("the run with no hold created %s: %v", bus.RoleClaimBucket, err)
	}
}

// A --nats URL may carry its credential in its userinfo, a token or a user and password, which
// nats.go authenticates with, and bus.Connect takes it without a scheme too. No line the command
// writes carries that credential: neither the break-glass line, which names the server, nor its
// connect failure.
func TestNoLineTheCommandWritesCarriesTheURLsCredential(t *testing.T) {
	t.Setenv(bus.ReplicasEnvVar, "")
	for _, name := range []string{"NATS_NKEY_SEED", "NATS_NKEY_SEED_FILE"} {
		t.Setenv(name, "")
		if err := os.Unsetenv(name); err != nil {
			t.Fatalf("unset %s: %v", name, err)
		}
	}
	const secret = "s3cret-token"
	_, uri := testnats.Start(t)
	hub := strings.TrimPrefix(uri, "nats://")
	code, stdout, stderr := runCommand(t, noHold(t), "create", "--break-glass", "--operator", "op", "--bucket", bus.SessionBucket,
		"--nats", "user:"+secret+"@"+hub)
	if code != 0 || !strings.Contains(stderr, " on nats://"+hub+",") {
		t.Fatalf("create --break-glass over a scheme-less URL with a credential = %d, want 0 and a line naming nats://%s\n%s%s", code, hub, stdout, stderr)
	}
	if strings.Contains(stdout+stderr, secret) {
		t.Fatalf("create --break-glass wrote the URL's credential:\n%s%s", stdout, stderr)
	}
	code, stdout, stderr = runCommand(t, noHold(t), "create", "--break-glass", "--operator", "op", "--bucket", bus.SessionBucket,
		"--nats", "user:"+secret+"@127.0.0.1:1")
	if code != 1 || !strings.Contains(stderr, "connect to nats://127.0.0.1:1:") || strings.Contains(stdout+stderr, secret) {
		t.Fatalf("create --break-glass to a closed port = %d, want 1 naming nats://127.0.0.1:1 and no credential\n%s%s", code, stdout, stderr)
	}
}

// fixtureSecret is a credential a test hands the command: random, so no literal of the source reads
// as one and no word of it is on a line for any other reason, and tag names it in a failure. Its "+"
// is no host name character, so a host read from it fails its lookup at once: Go's resolver refuses
// a name that is no domain name before it asks DNS.
func fixtureSecret(tag string) string {
	return tag + "+" + rand.Text()
}

// A --nats URL the command cannot read prints no part of itself. One whose user info does not parse
// fails nats.go's own parse with a *url.Error, whose text quotes the whole URL, password included;
// one whose user or password holds a `/` ends its authority there, so it parses with the
// credential's head as its host, which nats.go dials, and the failed lookup names that head; one
// with white space at either end reads well once bus trims it, while nats.go parses it as given. One
// with no user info that nats.go cannot parse, such as a port that is no number, fails nats.go's
// parse with that *url.Error. The command refuses each before any dial, the white space with a line
// naming it and every other with the first's fixed text: no part of the URL, not even the host. The
// command reaches nats.go with any URL, since a break-glass create sets bus.AllowRemoteEnvVar and
// the held path's operator connects through nats.go itself (writerhold.ConnectOperator). Both
// paths, the held one's with every hold flag given and --break-glass's, print the same text for
// each, and the held one reaches neither the broker's hold routes nor the hub (noHold). The
// controls: a command that passes the URL to nats.go unchecked prints `lookup <the credential's
// head>: no such host` for the two URLs that parse, and one that checks no white space tries a URL
// with white space at either end ten times, a second apart, and then refuses it with the first's
// text, which does not name the white space.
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
=======
// A create that finds every bucket it names already there changes nothing, and needs no hold: it
// reads each bucket's stream on the operator's connection, says every one exists, and exits 0
// without opening the broker's hold routes for a hold. A run with one bucket missing goes on to its
// hold (its records opened); here the routes are closed, so it stops there, having created nothing.
func TestACreateWithEveryBucketThereNeedsNoHold(t *testing.T) {
	uri, _, _ := listenerUserServer(t)
	_, js := jetStream(t, uri)
	present := []string{bus.InterestBucket, bus.SessionBucket}
	for _, bucket := range present {
		if _, err := js.CreateKeyValue(streamset.BucketConfig(bucket, streamset.Settings{})); err != nil {
			t.Fatalf("create %s: %v", bucket, err)
		}
	}
	opened := 0
	d := writerhold.Deps{
		Records: func(context.Context, writerhold.HubFlags, bool) (*holdrecord.Client, error) {
			opened++
			return nil, errors.New("the hold routes are closed")
		},
		Operator: func(context.Context, writerhold.HubFlags) (*writerhold.Operator, error) {
			return &writerhold.Operator{Connect: func(context.Context) (*natsgo.Conn, error) {
				return natsgo.Connect(uri, natsgo.Name(operatorname.Name()))
			}}, nil
		},
	}
	args := []string{"create", "--reason", "a deploy", "--broker-url", "https://broker", "--token-file", "/dev/null",
		"--verify-keys", "k", "--signing-key-secret", "s", "--probe-token-file", "p", "--nats", uri}
	run := func(buckets ...string) (int, string, string) {
		full := slices.Clone(args)
		for _, bucket := range buckets {
			full = append(full, "--bucket", bucket)
		}
		return runCommand(t, d, full...)
	}
	code, stdout, stderr := run(present...)
	if code != 0 || !strings.Contains(stdout, "nothing to create, so no hold is set") || opened != 0 {
		t.Fatalf("create with every bucket there = %d, hold routes opened %d times\n%s%s", code, opened, stdout, stderr)
	}
	code, stdout, stderr = run(bus.InterestBucket, bus.RoleClaimBucket)
	if code != 1 || !strings.Contains(stderr, "the hold routes are closed") || strings.Contains(stdout, "created") {
		t.Fatalf("create with a bucket missing = %d, want it to reach its hold and stop there\n%s%s", code, stdout, stderr)
	}
	if _, err := js.StreamInfo("KV_" + bus.RoleClaimBucket); !errors.Is(err, natsgo.ErrStreamNotFound) {
		t.Fatalf("the run with no hold created %s: %v", bus.RoleClaimBucket, err)
	}
}

// fixtureSecret is a credential a test hands the command: random, so no literal of the source reads
// as one and no word of it is on a line for any other reason, and tag names it in a failure. Its "+"
// is no host name character, so a host read from it fails its lookup at once: Go's resolver refuses
// a name that is no domain name before it asks DNS.
func fixtureSecret(tag string) string {
	return tag + "+" + rand.Text()
}

// A --nats URL the command cannot read prints no part of itself. One whose user info does not parse
// fails nats.go's own parse with a *url.Error, whose text quotes the whole URL, password included;
// one whose user or password holds a `/` ends its authority there, so it parses with the
// credential's head as its host, which nats.go dials, and the failed lookup names that head; one
// with white space at either end reads well once bus trims it, while nats.go parses it as given. One
// with no user info that nats.go cannot parse, such as a port that is no number, fails nats.go's
// parse with that *url.Error. The command refuses each before any dial, the white space with a line
// naming it and every other with the first's fixed text: no part of the URL, not even the host. The
// command reaches nats.go with any URL, since the held path's operator connects through nats.go
// itself (writerhold.ConnectOperator). The held path, with every hold flag given, reaches neither
// the broker's hold routes nor the hub (noHold). The
// controls: a command that passes the URL to nats.go unchecked prints `lookup <the credential's
// head>: no such host` for the two URLs that parse, and one that checks no white space tries a URL
// with white space at either end ten times, a second apart, and then refuses it with the first's
// text, which does not name the white space.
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
>>>>>>> a6dc94981516ef2b8a52e8b88e390d9e72322551
	} {
<<<<<<< 2e76f7cbe5866f3c910b1876746a3d1944d73517
		code, stdout, stderr := runCommand(t, &world{hostAnswers: map[string][]string{"box-1": {clean(150)}}}, nil, append(args, "--nats", "user:"+secret+"@127.0.0.1:1")...)
		if code != 1 || !strings.Contains(stderr, "connect to nats://127.0.0.1:1:") {
			t.Fatalf("%q to a closed port = %d, want 1 naming the server nats://127.0.0.1:1 it could not reach\n%s%s", args, code, stdout, stderr)
		}
		if strings.Contains(stdout+stderr, secret) {
			t.Fatalf("%q wrote the URL's credential in its connect failure:\n%s%s", args, stdout, stderr)
||||||| 850fcf21ea2d00c55996860cfb79392f4815eafd
		for _, path := range []struct {
			name string
			args []string
		}{
			{"the held path", []string{"create", "--reason", "a deploy", "--broker-url", "https://broker", "--token-file", "/dev/null",
				"--verify-keys", "k", "--signing-key-secret", "s", "--probe-token-file", "p", "--nats", c.url}},
			{"--break-glass", []string{"create", "--break-glass", "--operator", "op", "--bucket", bus.SessionBucket, "--nats", c.url}},
		} {
			code, stdout, stderr := runCommand(t, noHold(t), path.args...)
			if code != 1 || !strings.Contains(stderr, c.want) {
				t.Errorf("%s, %s = %d, want 1 and %q\n%s%s", c.name, path.name, code, c.want, stdout, stderr)
			}
			for _, part := range append(c.secrets, "db.example") {
				if strings.Contains(stdout+stderr, part) {
					tag, _, _ := strings.Cut(part, "+")
					t.Errorf("%s, %s printed the URL's %s:\n%s%s", c.name, path.name, tag, stdout, stderr)
				}
			}
=======
		for _, path := range []struct {
			name string
			args []string
		}{
			{"the held path", []string{"create", "--reason", "a deploy", "--broker-url", "https://broker", "--token-file", "/dev/null",
				"--verify-keys", "k", "--signing-key-secret", "s", "--probe-token-file", "p", "--nats", c.url}},
		} {
			code, stdout, stderr := runCommand(t, noHold(t), path.args...)
			if code != 1 || !strings.Contains(stderr, c.want) {
				t.Errorf("%s, %s = %d, want 1 and %q\n%s%s", c.name, path.name, code, c.want, stdout, stderr)
			}
			for _, part := range append(c.secrets, "db.example") {
				if strings.Contains(stdout+stderr, part) {
					tag, _, _ := strings.Cut(part, "+")
					t.Errorf("%s, %s printed the URL's %s:\n%s%s", c.name, path.name, tag, stdout, stderr)
				}
			}
>>>>>>> a6dc94981516ef2b8a52e8b88e390d9e72322551
		}
	}
}

// A word the command cannot read as its own is never echoed, since an nkey seed may have been
// pasted there: a stray argument is named by its position, a value its flag cannot parse by the
// flag, an unknown or malformed flag not at all, and a flag value that holds a seed by the flag.
// Each is a usage error, 2, before any proof. The seed is a real one (testnats.User), so the
// seeded-value rows read it as bus.HoldsSeed does. A command that prints the stray argument or the
// word a parse error is about fails its row, and so does one that goes on with a seeded --host or
// --bucket (a --bucket refusal quoting it, a --host into the proof).
func TestNoWordTheCommandCannotReadIsEchoed(t *testing.T) {
	seed, _ := testnats.User(t)
	const nowhere = "nats://127.0.0.1:1"
	for _, c := range []struct {
		name string
		args []string
		says string
	}{
<<<<<<< 2e76f7cbe5866f3c910b1876746a3d1944d73517
		{"a stray argument", []string{"create", "--nats", nowhere, "--host", "box-1", seed}, `word 6 after "buckets" is no flag and no flag's value`},
		{"a stray argument after --", []string{"check", "--host", "box-1", "--", seed}, `word 5 after "buckets" is no flag and no flag's value`},
		{"a malformed number", []string{"create", "--nats", nowhere, "--host", "box-1", "--replicas", seed}, "--replicas: a malformed value"},
		{"a malformed number after =", []string{"create", "--nats", nowhere, "--host", "box-1", "--replicas=" + seed}, "--replicas: a malformed value"},
		{"a malformed boolean", []string{"create", "--nats", nowhere, "--host", "box-1", "--this-machine=" + seed}, "--this-machine: a malformed value"},
||||||| 850fcf21ea2d00c55996860cfb79392f4815eafd
		{"a stray argument", []string{"create", "--nats", nowhere, seed}, `word 4 after "buckets" is no flag and no flag's value`},
		{"a stray argument after --", []string{"backup", "--", seed}, `word 3 after "buckets" is no flag and no flag's value`},
		{"a malformed number", []string{"create", "--nats", nowhere, "--replicas", seed}, "--replicas: a malformed value"},
		{"a malformed number after =", []string{"create", "--nats", nowhere, "--replicas=" + seed}, "--replicas: a malformed value"},
		{"a malformed boolean", []string{"create", "--nats", nowhere, "--break-glass=" + seed}, "--break-glass: a malformed value"},
=======
		{"a stray argument", []string{"create", "--nats", nowhere, seed}, `word 4 after "buckets" is no flag and no flag's value`},
		{"a stray argument after --", []string{"backup", "--", seed}, `word 3 after "buckets" is no flag and no flag's value`},
		{"a malformed number", []string{"create", "--nats", nowhere, "--replicas", seed}, "--replicas: a malformed value"},
		{"a malformed number after =", []string{"create", "--nats", nowhere, "--replicas=" + seed}, "--replicas: a malformed value"},
>>>>>>> a6dc94981516ef2b8a52e8b88e390d9e72322551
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

// The replica count a bucket is created with is the deployment's, read as every program of it
// reads ENVOY_NATS_REPLICAS (bus.ParseNATSReplicas): a count outside 1 to bus.MaxReplicas, from
// --replicas or from the variable, is refused as a usage error, with 2, before the command
// connects. The URL names no server, so a run that went on would fail to connect, with 1. A
// command that does not check --replicas, or that reads the variable with a parser of its own that
// takes any count above 0, fails its rows: the run goes on to the server.
func TestAReplicaCountOutsideOneToFiveIsAUsageError(t *testing.T) {
	const nowhere = "nats://127.0.0.1:1"
<<<<<<< 2e76f7cbe5866f3c910b1876746a3d1944d73517
||||||| 850fcf21ea2d00c55996860cfb79392f4815eafd
	held := []string{"--reason", "r", "--broker-url", "https://broker", "--token-file", "f", "--verify-keys", "k",
		"--signing-key-secret", "s", "--probe-token-file", "p"}
	breakGlass := []string{"--break-glass", "--operator", "op", "--bucket", bus.SessionBucket}
=======
	held := []string{"--reason", "r", "--broker-url", "https://broker", "--token-file", "f", "--verify-keys", "k",
		"--signing-key-secret", "s", "--probe-token-file", "p"}
>>>>>>> a6dc94981516ef2b8a52e8b88e390d9e72322551
	for _, c := range []struct {
		env  string
		args []string
		says string
	}{
<<<<<<< 2e76f7cbe5866f3c910b1876746a3d1944d73517
		{"", []string{"--replicas", "6"}, "--replicas 6"},
		{"", []string{"--replicas", "0"}, "--replicas 0"},
		{"", []string{"--replicas", "-1"}, "--replicas -1"},
		{"6", nil, bus.ReplicasEnvVar + ` "6"`},
		{"three", nil, bus.ReplicasEnvVar + ` "three"`},
		{"6", []string{"--break-glass", "--operator", "op", "--bucket", bus.SessionBucket}, bus.ReplicasEnvVar + ` "6"`},
||||||| 850fcf21ea2d00c55996860cfb79392f4815eafd
		{"", append(slices.Clone(held), "--replicas", "6"), "--replicas 6"},
		{"", append(slices.Clone(held), "--replicas", "0"), "--replicas 0"},
		{"", append(slices.Clone(held), "--replicas", "-1"), "--replicas -1"},
		{"6", held, bus.ReplicasEnvVar + ` "6"`},
		{"three", held, bus.ReplicasEnvVar + ` "three"`},
		{"6", breakGlass, bus.ReplicasEnvVar + ` "6"`},
=======
		{"", append(slices.Clone(held), "--replicas", "6"), "--replicas 6"},
		{"", append(slices.Clone(held), "--replicas", "0"), "--replicas 0"},
		{"", append(slices.Clone(held), "--replicas", "-1"), "--replicas -1"},
		{"6", held, bus.ReplicasEnvVar + ` "6"`},
		{"three", held, bus.ReplicasEnvVar + ` "three"`},
>>>>>>> a6dc94981516ef2b8a52e8b88e390d9e72322551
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

<<<<<<< 2e76f7cbe5866f3c910b1876746a3d1944d73517
// A deployment's copied buckets get their copies here, where `envoy-infra buckets create` makes
// them, since no listener creates one (cmd/listener/stream_replicas_test.go,
// TestADefaultListenerOnASingleServerCreatesEverythingAtOneCopyAndItsNextStartWritesNothing). On a
// three-server cluster, as a clustered hub runs, a create at --replicas 3, one at
// ENVOY_NATS_REPLICAS=3 and a break-glass create at ENVOY_NATS_REPLICAS=3 each make streams of three
// copies, two of them on the other servers. The control is a create with neither setting, which
// makes one copy, so the reading tells one copy from three.
func TestCreateMakesTheCopiedBucketsAtTheDeploymentsCopies(t *testing.T) {
	t.Setenv(bus.ReplicasEnvVar, "")
	cluster := testnats.StartCluster(t, 3)
	uri := cluster.Servers[0].URL()
	_, js := jetStream(t, uri)
	for _, step := range []struct {
		name     string
		replicas string // ENVOY_NATS_REPLICAS
		args     []string
		buckets  []string
		copies   int
||||||| 850fcf21ea2d00c55996860cfb79392f4815eafd
// Every flag a word does not read is refused, as a usage error (2) naming it, before anything
// opens: --workflow is backup's alone, --replicas is create's and recreate's, the copies they make
// a bucket with, and a --break-glass create takes no --workflow, as it takes no other flag of the
// hold. The control is a parse that ignores --workflow outside backup and --replicas on restore
// and backup, and goes on to run the word.
func TestAFlagItsWordDoesNotReadIsRefused(t *testing.T) {
	const nowhere = "nats://127.0.0.1:1"
	dir := t.TempDir()
	held := []string{"--reason", "r", "--broker-url", "https://broker", "--token-file", "f", "--verify-keys", "k",
		"--signing-key-secret", "s", "--probe-token-file", "p", "--nats", nowhere}
	for _, c := range []struct {
		name string
		args []string
		says string
=======
// Every flag a word does not read is refused, as a usage error (2) naming it, before anything
// opens: --workflow is backup's alone, and --replicas is create's and recreate's, the copies they
// make a bucket with. The control is a parse that ignores --workflow outside backup and --replicas
// on restore and backup, and goes on to run the word.
func TestAFlagItsWordDoesNotReadIsRefused(t *testing.T) {
	const nowhere = "nats://127.0.0.1:1"
	dir := t.TempDir()
	held := []string{"--reason", "r", "--broker-url", "https://broker", "--token-file", "f", "--verify-keys", "k",
		"--signing-key-secret", "s", "--probe-token-file", "p", "--nats", nowhere}
	for _, c := range []struct {
		name string
		args []string
		says string
>>>>>>> a6dc94981516ef2b8a52e8b88e390d9e72322551
	}{
		{"control: neither setting", "", []string{"create", "--bucket", bus.SessionBucket}, []string{bus.SessionBucket}, 1},
		{"--replicas 3", "", []string{"create", "--replicas", "3", "--bucket", bus.InterestBucket, "--bucket", bus.RoleClaimBucket},
			[]string{bus.InterestBucket, bus.RoleClaimBucket}, 3},
		{"ENVOY_NATS_REPLICAS=3", "3", []string{"create", "--bucket", bus.KnownSessionBucket}, []string{bus.KnownSessionBucket}, 3},
		{"--break-glass at ENVOY_NATS_REPLICAS=3", "3", []string{"create", "--break-glass", "--operator", "op", "--bucket", bus.CIStateBucket}, []string{bus.CIStateBucket}, 3},
	} {
<<<<<<< 2e76f7cbe5866f3c910b1876746a3d1944d73517
		t.Setenv(bus.ReplicasEnvVar, step.replicas)
		w := &world{hostAnswers: map[string][]string{"box-1": {clean(150)}}}
		if code, stdout, stderr := runCommand(t, w, nil, append(step.args, "--nats", uri)...); code != 0 {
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
||||||| 850fcf21ea2d00c55996860cfb79392f4815eafd
		t.Run(c.name, func(t *testing.T) {
			args := append(slices.Clone(c.args), held...)
			code, stdout, stderr := runCommand(t, noHold(t), args...)
			if code != 2 || !strings.Contains(stderr, c.says) {
				t.Fatalf("%q = %d, want the usage error %q\n%s%s", args, code, c.says, stdout, stderr)
			}
		})
	}
	t.Run("create --break-glass --workflow", func(t *testing.T) {
		code, stdout, stderr := runCommand(t, noHold(t), "create", "--break-glass", "--operator", "op", "--bucket", bus.SessionBucket,
			"--nats", nowhere, "--workflow", "restore")
		if code != 2 || !strings.Contains(stderr, "--workflow") {
			t.Fatalf("create --break-glass --workflow = %d, want the usage error naming --workflow\n%s%s", code, stdout, stderr)
		}
	})
=======
		t.Run(c.name, func(t *testing.T) {
			args := append(slices.Clone(c.args), held...)
			code, stdout, stderr := runCommand(t, noHold(t), args...)
			if code != 2 || !strings.Contains(stderr, c.says) {
				t.Fatalf("%q = %d, want the usage error %q\n%s%s", args, code, c.says, stdout, stderr)
			}
		})
	}
>>>>>>> a6dc94981516ef2b8a52e8b88e390d9e72322551
}

<<<<<<< 2e76f7cbe5866f3c910b1876746a3d1944d73517
// A --bucket named twice is one bucket: a break-glass create reads, logs and creates it once, as
// one named once. A run that takes each name for a bucket of its own fails this test: it reads the
// bucket twice before its create, and its second create, through the create-only open, finds the
// first's bucket and refuses the run.
||||||| 850fcf21ea2d00c55996860cfb79392f4815eafd
// A --bucket named twice is one bucket: a break-glass create reads, logs and creates it once, as
// one named once.
=======
// A --bucket named twice is one bucket: a create reads and names it once, as one named once. With
// the bucket there the create changes nothing and sets no hold, so its one read of the bucket's
// stream is every request it sends.
>>>>>>> a6dc94981516ef2b8a52e8b88e390d9e72322551
func TestABucketNamedTwiceIsOneBucket(t *testing.T) {
<<<<<<< 2e76f7cbe5866f3c910b1876746a3d1944d73517
	t.Setenv(bus.ReplicasEnvVar, "")
	uri, seed := listenerUserServer(t)
	t.Setenv("NATS_NKEY_SEED", seed)
	watcher, _ := jetStream(t, uri)
||||||| 850fcf21ea2d00c55996860cfb79392f4815eafd
	t.Setenv(bus.ReplicasEnvVar, "")
	uri, _, seed := listenerUserServer(t)
	t.Setenv("NATS_NKEY_SEED", seed)
	watcher, _ := jetStream(t, uri)
=======
	uri, _, _ := listenerUserServer(t)
	watcher, js := jetStream(t, uri)
	if _, err := js.CreateKeyValue(streamset.BucketConfig(bus.SessionBucket, streamset.Settings{})); err != nil {
		t.Fatalf("create %s: %v", bus.SessionBucket, err)
	}
>>>>>>> a6dc94981516ef2b8a52e8b88e390d9e72322551
	requests := watchStreamRequests(t, watcher)
	stream := "KV_" + bus.SessionBucket
<<<<<<< 2e76f7cbe5866f3c910b1876746a3d1944d73517
	code, stdout, stderr := runCommand(t, &world{}, nil, "create", "--break-glass", "--operator", "op", "--bucket", bus.SessionBucket, "--bucket", bus.SessionBucket, "--nats", uri)
	if code != 0 || stdout != "created "+bus.SessionBucket+" (1 copies)"+uncertainCreateSuffix || strings.Count(stderr, "break-glass: operator op creates") != 1 {
		t.Fatalf("create --break-glass with %s named twice = %d, want it created and logged once\n%s%s", bus.SessionBucket, code, stdout, stderr)
||||||| 850fcf21ea2d00c55996860cfb79392f4815eafd
	code, stdout, stderr := runCommand(t, noHold(t), "create", "--break-glass", "--operator", "op", "--bucket", bus.SessionBucket, "--bucket", bus.SessionBucket,
		"--nats", uri)
	if code != 0 || stdout != "created "+bus.SessionBucket+" (1 copies)\n" || strings.Count(stderr, "break-glass: operator op creates") != 1 {
		t.Fatalf("create --break-glass with %s named twice = %d, want it created and logged once\n%s%s", bus.SessionBucket, code, stdout, stderr)
=======
	d := writerhold.Deps{
		Records: func(context.Context, writerhold.HubFlags, bool) (*holdrecord.Client, error) {
			t.Error("the run opened the broker's hold routes")
			return nil, errors.New("no hold here")
		},
		Operator: func(context.Context, writerhold.HubFlags) (*writerhold.Operator, error) {
			return &writerhold.Operator{Connect: func(context.Context) (*natsgo.Conn, error) {
				return natsgo.Connect(uri, natsgo.Name(operatorname.Name()))
			}}, nil
		},
>>>>>>> a6dc94981516ef2b8a52e8b88e390d9e72322551
	}
	code, stdout, stderr := runCommand(t, d, "create", "--reason", "a deploy", "--broker-url", "https://broker", "--token-file", "/dev/null",
		"--verify-keys", "k", "--signing-key-secret", "s", "--probe-token-file", "p", "--nats", uri,
		"--bucket", bus.SessionBucket, "--bucket", bus.SessionBucket)
	if want := "every bucket named exists (" + bus.SessionBucket + "): nothing to create, so no hold is set\n"; code != 0 || stdout != want {
		t.Fatalf("create with %s named twice = %d, want 0 and %q\n%s%s", bus.SessionBucket, code, want, stdout, stderr)
	}
	if got, want := requests.take(t), []string{"INFO." + stream}; !slices.Equal(got, want) {
		t.Fatalf("create with %s named twice sent %v, want %v", bus.SessionBucket, got, want)
	}
}
