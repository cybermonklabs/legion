package buckets

import (
	"bytes"
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"io"
	"os"
	"slices"
	"strings"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/fixtureenv"
	"github.com/sjawhar/envoy/infra/core"
	"github.com/sjawhar/envoy/infra/writerhold"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/holdrecord"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/natscred"
)

// noHold is the Deps of a run that must reach no hold: a create, which connects to its --nats
// server itself, a recreate with no --hold, or a usage error. A call of either opener fails the
// test.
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
	}
}

// runCommand runs the command on d with args and returns its exit code and output.
func runCommand(t *testing.T, d writerhold.Deps, args ...string) (int, string, string) {
	t.Helper()
	return runCommandOn(t, clock.Real(), os.LookupEnv, d, args...)
}

func runCommandOn(t *testing.T, clk clock.Clock, env func(string) (string, bool), d writerhold.Deps, args ...string) (int, string, string) {
	t.Helper()
	return runCommandWaiting(t, productionWaits(clk), env, d, nil, args...)
}

func runCommandWaiting(t *testing.T, w waits, env func(string) (string, bool), d writerhold.Deps, createOptions []bus.ConnectOption, args ...string) (int, string, string) {
	t.Helper()
	var stdout, stderr bytes.Buffer
	code := command(t.Context(), w, env, args, &stdout, &stderr, d, createOptions...)
	return code, stdout.String(), stderr.String()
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

// created is when bucket's stream was made.
func created(t *testing.T, js natsgo.JetStreamContext, bucket string) time.Time {
	t.Helper()
	return streamOf(t, js, bucket).Created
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

func TestCreateRefusesABucketOutsideTheOperatorManagedSet(t *testing.T) {
	t.Setenv(bus.ReplicasEnvVar, "")
	uri, js := server(t)
	const outside = "legion_agents"
	code, stdout, stderr := runCommand(t, noHold(t), append([]string{"create", "--nats", uri}, bucketFlags(bus.SessionBucket, outside)...)...)
	if code != 2 || stdout != "" || !strings.Contains(stderr, fmt.Sprintf("--bucket %q", outside)) {
		t.Fatalf("create --bucket %s = %d, want the usage error naming it and nothing made\n%s%s", outside, code, stdout, stderr)
	}
	for _, bucket := range bus.CopiedBuckets() {
		if !strings.Contains(stderr, bucket) {
			t.Errorf("the refusal of %s does not offer %s:\n%s", outside, bucket, stderr)
		}
	}
	for _, bucket := range []string{bus.SessionBucket, outside} {
		if _, err := js.StreamInfo("KV_" + bucket); !errors.Is(err, natsgo.ErrStreamNotFound) {
			t.Errorf("KV_%s after the refused create: %v, want %v", bucket, err, natsgo.ErrStreamNotFound)
		}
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
			case !strings.HasPrefix(connection.Name, connectionName):
			case connection.Stop == nil:
				return fmt.Sprintf("connection %d (%s) is open", connection.Cid, connection.Name), false
			case connection.Reason != "Client Closed":
				t.Fatalf("the server closed connection %d (%s) itself (%s), so its read loop may not have handled all it sent", connection.Cid, connection.Name, connection.Reason)
			}
		}
		return "", true
	})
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
			var stderr bytes.Buffer
			args := append([]string{"create", "--nats", uri}, bucketFlags(bus.SessionBucket, bus.RoleClaimBucket, bus.InterestBucket)...)
			code := Command(context.Background(), args, &brokenStdout{remaining: c.remaining}, &stderr, noHold(t))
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

// The single-node compose file's first `up`: the server holds no bucket, and `create`, as the
// listener's user with its replies on _INBOX., makes each of the four buckets a listener
// with no GitHub route copies at the deployment's copies, opens no hold and writes nothing on
// standard error. Its next `up`, an upgrade beside the running listener, finds every bucket there,
// says each is present, changes nothing and exits 0, which the compose file's every later `up`
// reaches.
func TestCreateMakesTheMissingBucketsAtTheFirstUp(t *testing.T) {
	t.Setenv(bus.ReplicasEnvVar, "")
	_, uri, seed := listenerUserServer(t)
	t.Setenv("NATS_NKEY_SEED", seed)
	single := []string{bus.InterestBucket, bus.RoleClaimBucket, bus.SessionBucket, bus.KnownSessionBucket}
	args := append([]string{"create", "--inbox-prefix", "_INBOX.", "--nats", uri}, bucketFlags(single...)...)
	code, stdout, stderr := runCreate(t, args...)
	// One line a bucket, each starting "created ": a standalone server's line goes on "unless another
	// client created it at the same moment", so the words are counted at a line's start alone.
	if code != 0 || strings.Count("\n"+stdout, "\ncreated ") != len(single) || stderr != "" {
		t.Fatalf("the first up's create = %d, want every bucket created and nothing on standard error\nstdout: %s\nstderr: %s", code, stdout, stderr)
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
	want := ""
	for _, bucket := range single {
		want += bucket + " present at 1 copies with its own configuration: left as it is\n"
	}
	code, stdout, stderr = runCreate(t, args...)
	if code != 0 || stdout != want || stderr != "" {
		t.Fatalf("the next up's create beside the listener = %d, want 0 and\n%s\nstdout: %s\nstderr: %s", code, want, stdout, stderr)
	}
}

func TestTheCommandReachesAServerOnAnotherMachine(t *testing.T) {
	const remote = "nats://192.0.2.1:65536"
	t.Setenv(bus.AllowRemoteEnvVar, "")
	if _, err := bus.Connect([]string{remote}); !errors.Is(err, bus.ErrRemoteNATS) {
		t.Fatalf("control: bus.Connect(%s) = %v, want the remote refusal", remote, err)
	}
	fake := clocktest.New(time.Time{})
	fake.MoveAtEachArm(t)
	code, stdout, stderr := runCommandOn(t, fake, os.LookupEnv, noHold(t), "create", "--nats", remote, "--bucket", bus.SessionBucket)
	if code != 1 || fake.Arms() == 0 || strings.Contains(stderr, bus.ErrRemoteNATS.Error()) || !strings.Contains(stderr, "connect to "+remote) {
		t.Fatalf("create against a server on another machine = %d, want a connect attempt, not the remote refusal\n%s%s", code, stdout, stderr)
	}
}

func TestCommandReadsTheOperatorsReplicaCount(t *testing.T) {
	t.Setenv(bus.ReplicasEnvVar, "6")
	var stdout, stderr bytes.Buffer
	code := Command(t.Context(), []string{"create", "--nats", "nats://127.0.0.1:1"}, &stdout, &stderr, noHold(t))
	if code != 2 || !strings.Contains(stderr.String(), bus.ReplicasEnvVar+` "6"`) {
		t.Fatalf("Command with %s=6 = %d, want the usage error that names it\n%s%s", bus.ReplicasEnvVar, code, &stdout, &stderr)
	}
}

func TestCommandConnectsWithTheOperatorsSeed(t *testing.T) {
	seed, public := testnats.User(t)
	_, uri := testnats.StartConfig(t, testnats.SubscribeGrantConfig(public, InboxPrefix+".>"), []string{"-js"}, false)
	t.Setenv(bus.ReplicasEnvVar, "")
	t.Setenv(bus.NkeySeedEnvVar, seed)
	var stdout, stderr bytes.Buffer
	code := Command(t.Context(), []string{"create", "--nats", uri, "--bucket", bus.KnownSessionBucket}, &stdout, &stderr, noHold(t))
	if want := "created " + bus.KnownSessionBucket + " (1 copies)" + uncertainCreateSuffix; code != 0 || stdout.String() != want {
		t.Fatalf("Command as the one user of the server = %d, want 0 and %q\n%s%s", code, want, &stdout, &stderr)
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
	t.Parallel()
	const refusal = "refused under this user's grant"
	publish, subscribe := Grant()

	t.Run("with the whole grant", func(t *testing.T) {
		seed, public := testnats.User(t)
		watcherSeed, watcherKey := testnats.User(t)
		server, uri := testnats.StartConfig(t, grantConfig(t, public, publish, subscribe, watcherKey), []string{"-js"}, false)
		watcher, err := testnats.ConnectSeed(t, uri, watcherSeed)
		if err != nil {
			t.Fatalf("connect as the watcher: %v", err)
		}
		t.Cleanup(watcher.Close)
		watch, err := watcher.SubscribeSync("$JS.API.>")
		if err != nil {
			t.Fatalf("watch the JetStream requests: %v", err)
		}
		if err := watcher.Flush(); err != nil {
			t.Fatalf("flush the watch: %v", err)
		}
		for _, hub := range []string{"with no bucket", "with every bucket"} {
			stdout, stderr := &syncBuffer{}, &syncBuffer{}
			done := startCreate(t, t.Context(), clock.Real(), testnats.SeedOnly(seed), stdout, stderr, "create", "--nats", uri)
			code := testwait.Until(t, "the create to end, or the server to refuse a request of it", func() (int, bool) {
				select {
				case code := <-done:
					return code, true
				default:
					return 1, strings.Contains(stderr.String(), refusal)
				}
			})
			if code != 0 {
				t.Fatalf("create on a hub %s as a user granted exactly Grant() = %d\nstdout: %s\nstderr: %s", hub, code, stdout, stderr)
			}
		}
		awaitCommandConnectionsClosed(t, server)
		if err := watcher.Flush(); err != nil {
			t.Fatalf("flush the watch: %v", err)
		}
		count, _, err := watch.Pending()
		if err != nil || count == 0 {
			t.Fatalf("the watch holds %d requests of the runs (%v), so Grant() can be compared with none", count, err)
		}
		var sent []string
		for range count {
			msg, err := watch.NextMsgWithContext(testwait.Context(t))
			if err != nil {
				t.Fatalf("read a queued JetStream request: %v", err)
			}
			sent = append(sent, msg.Subject)
		}
		for _, granted := range publish {
			if !slices.ContainsFunc(sent, func(subject string) bool { return bus.SubjectContains(granted, subject) }) {
				t.Errorf("Grant() holds %s, which no step sends", granted)
			}
		}
	})

	for _, request := range []string{"CREATE", "INFO"} {
		subject := "$JS.API.STREAM." + request + ".KV_" + bus.SessionBucket
		t.Run("control without "+subject, func(t *testing.T) {
			without := slices.DeleteFunc(slices.Clone(publish), func(granted string) bool { return granted == subject })
			if len(without) != len(publish)-1 {
				t.Fatalf("%s is not in Grant()", subject)
			}
			seed, public := testnats.User(t)
			_, uri := testnats.StartConfig(t, grantConfig(t, public, without, subscribe), []string{"-js"}, false)
			fake := clocktest.New(time.Time{})
			stdout, stderr := &syncBuffer{}, &syncBuffer{}
			done := startCreate(t, t.Context(), fake, testnats.SeedOnly(seed), stdout, stderr, "create", "--bucket", bus.SessionBucket, "--nats", uri)
			advanceRefusalWait(t, fake)
			if code := testwait.Receive(t, "the create with an incomplete grant to fail", done); code != 1 || !strings.Contains(stderr.String(), refusal) {
				t.Fatalf("create as a user granted Grant() without %s = %d, want 1 and %q\nstdout: %s\nstderr: %s", subject, code, refusal, stdout, stderr)
			}
		})
	}
}

func TestNoLineTheCommandWritesCarriesTheURLsCredential(t *testing.T) {
	t.Setenv(bus.ReplicasEnvVar, "")
	fixtureenv.Unset(t, "NATS_NKEY_SEED", "NATS_NKEY_SEED_FILE")
	const secret = "s3cret-token"
	uri, js := server(t)
	hub := strings.TrimPrefix(uri, "nats://")
	code, stdout, stderr := runCreate(t, "create", "--bucket", bus.SessionBucket, "--nats", "user:"+secret+"@"+hub)
	if code != 0 || strings.Contains(stdout+stderr, secret) {
		t.Fatalf("control: create over a scheme-less URL with a credential = %d, want 0 and no line with the credential\n%s%s", code, stdout, stderr)
	}
	if _, err := js.StreamInfo("KV_" + bus.SessionBucket); err != nil {
		t.Fatalf("control: the run made no bucket: %v", err)
	}
	_, user := testnats.User(t)
	refusing := strings.TrimPrefix(testnats.StartNkeyAuthorized(t, user), "nats://")
	fake := clocktest.New(time.Time{})
	fake.MoveAtEachArm(t)
	for _, c := range []struct {
		name, url, says string
	}{
		{"a refused credential", "user:" + secret + "@" + refusing, "connect to nats://" + refusing + ":"},
		{"a service user in the user info", natscred.ServiceUser + ":" + secret + "@" + hub, "refused: the user info of --nats nats://" + hub + " names a service user"},
	} {
		code, stdout, stderr := runCommandOn(t, fake, os.LookupEnv, noHold(t), "create", "--bucket", bus.SessionBucket, "--nats", c.url)
		if code != 1 || !strings.Contains(stderr, c.says) {
			t.Fatalf("create with %s = %d, want 1 and %q\n%s%s", c.name, code, c.says, stdout, stderr)
		}
		if strings.Contains(stdout+stderr, secret) {
			t.Fatalf("create with %s wrote the URL's credential:\n%s%s", c.name, stdout, stderr)
		}
	}
}

func fixtureSecret(tag string) string {
	return tag + "+" + rand.Text()
}

func TestAConnectToAURLThatDoesNotParsePrintsNoPartOfIt(t *testing.T) {
	at := string(rune(64))
	user, head, tail := fixtureSecret("user"), fixtureSecret("head"), fixtureSecret("tail")
	dir := t.TempDir()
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
		for _, path := range []struct {
			name string
			args []string
		}{
			{"create", []string{"create", "--nats", c.url}},
			{"the held path", []string{"restore", "--from", dir, "--bucket", bus.SessionBucket, "--reason", "a deploy", "--broker-url", "https://broker",
				"--token-file", "/dev/null", "--verify-keys", "k", "--signing-key-secret", "s", "--probe-token-file", "p", "--nats", c.url}},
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
		{"a stray argument", []string{"create", "--nats", nowhere, seed}, `word 4 after "buckets" is no flag and no flag's value`},
		{"a stray argument after --", []string{"backup", "--", seed}, `word 3 after "buckets" is no flag and no flag's value`},
		{"a malformed number", []string{"create", "--nats", nowhere, "--replicas", seed}, "--replicas: a malformed value"},
		{"a malformed number after =", []string{"create", "--nats", nowhere, "--replicas=" + seed}, "--replicas: a malformed value"},
		{"an unknown flag", []string{"create", "--nats", nowhere, "--" + seed}, "a flag this command does not take, or a malformed one"},
		{"a flag of bad syntax", []string{"create", "---" + seed}, "a flag this command does not take, or a malformed one"},
		{"a seed as the writer proof's --host, which create takes no more", []string{"create", "--nats", nowhere, "--host", seed}, "a flag this command does not take, or a malformed one"},
		{"a seed as --break-glass's value, which create takes no more", []string{"create", "--nats", nowhere, "--break-glass=" + seed}, "a flag this command does not take, or a malformed one"},
		{"a seed as --reason", []string{"backup", "--reason", seed}, "--reason: an nkey seed, which is never an argument"},
		{"a seed inside --bucket", []string{"create", "--nats", nowhere, "--bucket", "x-" + seed}, "--bucket: an nkey seed, which is never an argument"},
		{"a seed as --inbox-prefix", []string{"create", "--nats", nowhere, "--inbox-prefix", seed}, "--inbox-prefix: an nkey seed, which is never an argument"},
		{"a seed as --nats", []string{"create", "--nats", seed}, "--nats: an nkey seed, which is never an argument"},
		{"a seed inside --nats", []string{"create", "--nats", "nats://operator:" + seed + "@hub.internal.example:4222"}, "--nats: an nkey seed, which is never an argument"},
	} {
		t.Run(c.name, func(t *testing.T) {
			code, stdout, stderr := runCommand(t, noHold(t), c.args...)
			if strings.Contains(stdout+stderr, seed) || strings.Contains(stdout+stderr, seed[:20]) {
				t.Fatalf("%s echoed the seed (exit %d):\n%s%s", c.name, code, stdout, stderr)
			}
			if code != 2 || !strings.Contains(stderr, c.says) {
				t.Fatalf("%s = %d, want the usage error %q\n%s", c.name, code, c.says, stderr)
			}
		})
	}
}

func TestAReplicaCountOutsideOneToFiveIsAUsageError(t *testing.T) {
	const nowhere = "nats://127.0.0.1:1"
	held := []string{"--reason", "r", "--broker-url", "https://broker", "--token-file", "f", "--verify-keys", "k",
		"--signing-key-secret", "s", "--probe-token-file", "p", "--nats", nowhere}
	createArgs := []string{"create", "--nats", nowhere}
	recreateArgs := append([]string{"recreate", "--hold", "h", "--bucket", bus.SessionBucket}, held...)
	restoreArgs := append([]string{"restore", "--from", t.TempDir(), "--bucket", bus.SessionBucket}, held...)
	with := func(args []string, more ...string) []string { return append(slices.Clone(args), more...) }
	for _, c := range []struct {
		env  string
		args []string
		says string
	}{
		{"", with(createArgs, "--replicas", "6"), "--replicas 6"},
		{"", with(createArgs, "--replicas", "0"), "--replicas 0"},
		{"", with(createArgs, "--replicas", "-1"), "--replicas -1"},
		{"6", createArgs, bus.ReplicasEnvVar + ` "6"`},
		{"three", createArgs, bus.ReplicasEnvVar + ` "three"`},
		{"", with(recreateArgs, "--replicas", "6"), "--replicas 6"},
		{"6", recreateArgs, bus.ReplicasEnvVar + ` "6"`},
		{"three", restoreArgs, bus.ReplicasEnvVar + ` "three"`},
	} {
		t.Run(fmt.Sprintf("%s=%q %v", bus.ReplicasEnvVar, c.env, c.args), func(t *testing.T) {
			t.Setenv(bus.ReplicasEnvVar, c.env)
			code, stdout, stderr := runCommand(t, noHold(t), c.args...)
			if code != 2 || !strings.Contains(stderr, c.says) || !strings.Contains(stderr, "from 1 to 5") {
				t.Fatalf("%q = %d, want the usage error naming %s and 1 to 5\n%s%s", c.args, code, c.says, stdout, stderr)
			}
		})
	}
}

// Every flag a word does not read is refused, as a usage error (2), before anything opens (noHold).
// create takes --nats, --inbox-prefix, --bucket and --replicas and no other flag, so each flag of
// the hold (--hold, --reason, --workflow, --from, --to and every flag of the hub's,
// writerhold.HubFlagNames, but --nats), --break-glass and --operator are flags the flag package
// does not know there, refused with flagerr.Parse's line, which echoes no word; the writer proof's
// flags an earlier create refused are refused so too (TestACreateOfAnAbsentBucketTakesNoWriterProof).
// On the hold's words, --workflow is backup's alone and --replicas is recreate's, the copies it
// makes a bucket with, each refused naming it. The control is a parse that ignores --workflow
// outside backup and --replicas on restore and backup, and goes on to run the word, and for create
// one that takes the hold's flags and goes on to its connect, which fails with 1.
func TestAFlagItsWordDoesNotReadIsRefused(t *testing.T) {
	const nowhere = "nats://127.0.0.1:1"
	const unknown = "envoy-infra buckets create: a flag this command does not take, or a malformed one (not echoed: a seed may have been pasted there)\n"
	dir := t.TempDir()
	flags := [][]string{{"--hold", "h"}, {"--reason", "r"}, {"--workflow", "restore"}, {"--from", dir}, {"--to", dir},
		{"--break-glass"}, {"--operator", "op"}}
	for _, name := range writerhold.HubFlagNames() {
		if name != "nats" {
			flags = append(flags, []string{"--" + name, "x"})
		}
	}
	for _, flag := range flags {
		t.Run("create "+flag[0], func(t *testing.T) {
			args := append([]string{"create", "--nats", nowhere, "--bucket", bus.SessionBucket}, flag...)
			code, stdout, stderr := runCommand(t, noHold(t), args...)
			if code != 2 || !strings.HasPrefix(stderr, unknown) || stdout != "" {
				t.Fatalf("%q = %d, want the usage error %q\n%s%s", args, code, unknown, stdout, stderr)
			}
		})
	}
	held := []string{"--reason", "r", "--broker-url", "https://broker", "--token-file", "f", "--verify-keys", "k",
		"--signing-key-secret", "s", "--probe-token-file", "p", "--nats", nowhere}
	for _, c := range []struct {
		name string
		args []string
		says string
	}{
		{"recreate --workflow", []string{"recreate", "--hold", "h", "--bucket", bus.SessionBucket, "--workflow", "recreate"}, "--workflow is backup's"},
		{"restore --workflow", []string{"restore", "--from", dir, "--bucket", bus.SessionBucket, "--workflow", "restore"}, "--workflow is backup's"},
		{"restore --replicas", []string{"restore", "--from", dir, "--bucket", bus.SessionBucket, "--replicas", "3"}, "--replicas is create's and recreate's"},
		{"backup --replicas", []string{"backup", "--workflow", "restore", "--to", dir, "--replicas", "3"}, "--replicas is create's and recreate's"},
	} {
		t.Run(c.name, func(t *testing.T) {
			args := append(slices.Clone(c.args), held...)
			code, stdout, stderr := runCommand(t, noHold(t), args...)
			if code != 2 || !strings.Contains(stderr, c.says) {
				t.Fatalf("%q = %d, want the usage error %q\n%s%s", args, code, c.says, stdout, stderr)
			}
		})
	}
}

// If this test fails because it is brittle, delete it.
func TestABucketNamedTwiceIsOneBucket(t *testing.T) {
	t.Setenv(bus.ReplicasEnvVar, "")
	hub, uri, seed := listenerUserServer(t)
	t.Setenv("NATS_NKEY_SEED", seed)
	watcher, _ := jetStream(t, uri)
	requests := watchStreamRequests(t, hub, watcher)
	stream := "KV_" + bus.SessionBucket
	code, stdout, stderr := runCreate(t, "create", "--inbox-prefix", "_INBOX.", "--bucket", bus.SessionBucket, "--bucket", bus.SessionBucket, "--nats", uri)
	if code != 0 || stdout != "created "+bus.SessionBucket+" (1 copies)"+uncertainCreateSuffix || stderr != "" {
		t.Fatalf("create with %s named twice = %d, want it created once\n%s%s", bus.SessionBucket, code, stdout, stderr)
	}
	if got, want := requests.take(t), []string{"INFO." + stream, "INFO." + stream, "CREATE." + stream, "INFO." + stream, "INFO." + stream}; !slices.Equal(got, want) {
		t.Fatalf("create with %s named twice sent %v, want %v", bus.SessionBucket, got, want)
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
		{"ENVOY_NATS_REPLICAS=3", "3", []string{"create", "--bucket", bus.KnownSessionBucket, "--bucket", bus.CIStateBucket},
			[]string{bus.KnownSessionBucket, bus.CIStateBucket}, 3},
	} {
		if code, stdout, stderr := runCreateWithEnv(t, testEnv(step.replicas, ""), append(step.args, "--nats", uri)...); code != 0 {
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
