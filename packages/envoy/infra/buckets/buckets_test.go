package buckets

import (
	"bytes"
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"io"
	"slices"
	"strings"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/infra/writerhold"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/fixtureenv"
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
	var stdout, stderr bytes.Buffer
	code := Command(context.Background(), args, &stdout, &stderr, d)
	return code, stdout.String(), stderr.String()
}

// server starts a NATS server of the test's own and returns its URL and a JetStream context on it.
func server(t *testing.T) (string, natsgo.JetStreamContext) {
	t.Helper()
	_, uri := testnats.Start(t)
	_, js := jetStream(t, uri)
	return uri, js
}

// created is when bucket's stream was made.
func created(t *testing.T, js natsgo.JetStreamContext, bucket string) time.Time {
	t.Helper()
	return streamOf(t, js, bucket).Created
}

// makeBuckets makes each of buckets at one copy with its own configuration, as the test's own
// client.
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

// listenerUsers is the authorization of a hub with two users: a listener's, the nkey user the hub
// renders for the in-cluster gke listener, holding exactly core.ListenerHostPermissions("gke"),
// which subscribes _INBOX.> and no other reply prefix; and a watcher, which a client presenting no
// credential becomes and which may do anything, so the test reads streams and stream requests
// through it. It returns the authorization and the listener user's seed.
func listenerUsers(t *testing.T) (config, seed string) {
	t.Helper()
	seed, public := testnats.User(t)
	_, watcher := testnats.User(t)
	return gkeUsers(t, public, watcher), seed
}

// listenerUserServer starts a NATS server with listenerUsers' users, and returns it, its URL and
// the listener user's seed.
func listenerUserServer(t *testing.T) (server *testnats.Server, uri, seed string) {
	t.Helper()
	config, seed := listenerUsers(t)
	server, uri = testnats.StartConfig(t, config, []string{"-js"}, true)
	return server, uri, seed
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

// take returns each request since the last take, as <verb>.<stream> in the order they came, but
// those of the notification stream, whose info every connect reads (bus.Connect), and a racer's own
// (racerInbox).
//
// The run's answer does not order its requests here. nats-server v2.15.1 hands a JetStream API
// request to a pool of workers (apiDispatch, jetstream_api.go 1011-1029) while it matches the
// request's subscriptions, and only then queues the watch's copy (processMsgResults, client.go
// 5447), so the run can have its answer, and end, first. The server's read loop of a connection
// queues every copy of what the connection sent before it reads the connection's end, which it
// records as "Client Closed". So take waits until the server has so recorded each connection a
// run made (connectionName); the flush, a round trip after that, then leaves each of the run's
// requests queued here.
func (r *streamRequests) take(t *testing.T) []string {
	t.Helper()
	testwait.Until(t, "the server to read the end of each connection a run of the command made", func() (string, bool) {
		for _, connection := range r.server.Connections(t) {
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

// A create whose buckets all exist with their own configuration exits 0: it changes nothing, takes
// no writer proof and opens no hold (noHold fails the test if it opens one), says that each bucket
// is present, and leaves each as it was. That holds for the four buckets a listener with no GitHub
// route copies, the single-node compose file's, named with --bucket, and for every copied bucket,
// named by none.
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

// brokenStdout is a stdout that takes remaining writes and refuses each after them, as a closed
// pipe does.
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

// A create whose stdout refuses a line exits 1 naming the write failure. A refusal of a present
// bucket's line, before any create, stops the run with nothing created; a refusal of a create's
// line strands no create after it, and the run still exits 1.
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
// listener's user on nats.go's default _INBOX. prefix, makes each of the four buckets a listener
// with no GitHub route copies at the deployment's copies, opens no hold and writes nothing on
// standard error. Its next `up`, an upgrade beside the running listener, finds every bucket there,
// says each is present, changes nothing and exits 0, which the compose file's every later `up`
// reaches.
func TestCreateMakesTheMissingBucketsAtTheFirstUp(t *testing.T) {
	t.Setenv(bus.ReplicasEnvVar, "")
	_, uri, seed := listenerUserServer(t)
	t.Setenv("NATS_NKEY_SEED", seed)
	single := []string{bus.InterestBucket, bus.RoleClaimBucket, bus.SessionBucket, bus.KnownSessionBucket}
	args := append([]string{"create", "--nats", uri}, bucketFlags(single...)...)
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

// The command reaches a server on another machine: it sets bus.AllowRemoteEnvVar, without which
// bus.Connect refuses such a server (bus.ErrRemoteNATS), so a create against one goes on to its
// connect and fails there, naming the server, here one whose name no resolver answers, and not
// with the remote refusal.
func TestTheCommandReachesAServerOnAnotherMachine(t *testing.T) {
	const remote = "nats://envoy-buckets-test.invalid:4222"
	if _, err := bus.Connect([]string{remote}); !errors.Is(err, bus.ErrRemoteNATS) {
		t.Fatalf("control: bus.Connect(%s) = %v, want the remote refusal", remote, err)
	}
	code, stdout, stderr := runCreate(t, "create", "--nats", remote, "--bucket", bus.SessionBucket)
	if code != 1 || strings.Contains(stderr, bus.ErrRemoteNATS.Error()) || !strings.Contains(stderr, "connect to "+remote) {
		t.Fatalf("create against a server on another machine = %d, want a connect attempt, not the remote refusal\n%s%s", code, stdout, stderr)
	}
}

// A --nats URL may carry its credential in its userinfo, a token or a user and password, which
// nats.go authenticates with, and bus.Connect takes it without a scheme too. No line the command
// writes carries that credential: neither its connect failure nor its refusal of a service user in
// the user info (createCommand), each of which names the server without the user info. A line
// that prints --nats as it was given fails this test, and so does one that names the scheme-less
// URL whole, since that URL parses as the scheme "user" with no host and the whole carries the
// credential. The control is the run with that credential against a server that takes it: it
// makes the bucket, exit 0, and writes the credential nowhere either.
func TestNoLineTheCommandWritesCarriesTheURLsCredential(t *testing.T) {
	t.Setenv(bus.ReplicasEnvVar, "")
	// No nkey seed, from either variable: the run connects with the URL's userinfo alone.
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
	for _, c := range []struct {
		name, url, says string
	}{
		{"a closed port", "user:" + secret + "@127.0.0.1:1", "connect to nats://127.0.0.1:1:"},
		{"a service user in the user info", natscred.ServiceUser + ":" + secret + "@" + hub, "refused: the user info of --nats nats://" + hub + " names a service user"},
	} {
		code, stdout, stderr := runCreate(t, "create", "--bucket", bus.SessionBucket, "--nats", c.url)
		if code != 1 || !strings.Contains(stderr, c.says) {
			t.Fatalf("create with %s = %d, want 1 and %q\n%s%s", c.name, code, c.says, stdout, stderr)
		}
		if strings.Contains(stdout+stderr, secret) {
			t.Fatalf("create with %s wrote the URL's credential:\n%s%s", c.name, stdout, stderr)
		}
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
// parse with that *url.Error. The command refuses each before any dial
// (writerhold.HubFlags.RefusedNATSURL, which every word runs once its flags are read), the white
// space with a line naming it and every other with the first's fixed text: no part of the URL, not
// even the host. The command reaches nats.go with any URL, since create sets bus.AllowRemoteEnvVar
// and the held path's operator connects through nats.go itself (writerhold.ConnectOperator). Both
// paths, create's and the held one's (a restore with every hold flag given), print the same text
// for each, and neither reaches the broker's hold routes nor the hub (noHold). The controls: a
// command that passes the URL to nats.go unchecked prints `lookup <the credential's head>: no such
// host` for the two URLs that parse, and one that checks no white space tries a URL with white
// space at either end ten times, a second apart, and then refuses it with the first's text, which
// does not name the white space.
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

// A word the command cannot read as its own is never echoed, since an nkey seed may have been
// pasted there: a stray argument is named by its position, a value its flag cannot parse by the
// flag, an unknown or malformed flag not at all - a flag of the writer proof or of break-glass that
// an earlier create took among them, which create takes no more - and a flag value that holds a
// seed by the flag. Each is a usage error, 2, before anything connects or opens a hold (noHold). The
// seed is a real one (testnats.User), so the seeded-value rows read it as bus.HoldsSeed does. A
// command that prints the stray argument or the word a parse error is about fails its row, and so
// does one that goes on with a seeded --bucket (a --bucket refusal quoting it).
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

// The replica count a bucket is created with is the deployment's, read as every program of it
// reads ENVOY_NATS_REPLICAS (bus.ParseNATSReplicas): a count outside 1 to bus.MaxReplicas, from
// --replicas or from the variable, is refused as a usage error, with 2, before the command
// connects or opens a hold (noHold): on create, on a held recreate, which takes --replicas, and on
// a restore, which reads the variable as every word does. The URL names no server, so a create
// that went on would fail to connect, with 1. A command that does not check --replicas, or that
// reads the variable with a parser of its own that takes any count above 0, fails its rows.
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

// A --bucket named twice is one bucket: a create as a listener's user reads and creates it once,
// as one named once. A run that takes each name for a bucket of its own fails this test: it reads
// the bucket twice before its create, and its second create, through the create-only open, finds
// the first's bucket and refuses the run.
func TestABucketNamedTwiceIsOneBucket(t *testing.T) {
	t.Setenv(bus.ReplicasEnvVar, "")
	hub, uri, seed := listenerUserServer(t)
	t.Setenv("NATS_NKEY_SEED", seed)
	watcher, _ := jetStream(t, uri)
	requests := watchStreamRequests(t, hub, watcher)
	stream := "KV_" + bus.SessionBucket
	code, stdout, stderr := runCreate(t, "create", "--bucket", bus.SessionBucket, "--bucket", bus.SessionBucket, "--nats", uri)
	if code != 0 || stdout != "created "+bus.SessionBucket+" (1 copies)"+uncertainCreateSuffix || stderr != "" {
		t.Fatalf("create with %s named twice = %d, want it created once\n%s%s", bus.SessionBucket, code, stdout, stderr)
	}
	// The run's read, the create's own lookup, the create, the lookup after it and the handle open,
	// once each.
	if got, want := requests.take(t), []string{"INFO." + stream, "INFO." + stream, "CREATE." + stream, "INFO." + stream, "INFO." + stream}; !slices.Equal(got, want) {
		t.Fatalf("create with %s named twice sent %v, want %v", bus.SessionBucket, got, want)
	}
}

// A deployment's copied buckets get their copies here, where `envoy-infra buckets create` makes
// them, since no listener creates one (cmd/listener/stream_replicas_test.go,
// TestADefaultListenerOnASingleServerCreatesEverythingAtOneCopyAndItsNextStartWritesNothing). On a
// three-server cluster, as a clustered hub runs, a create at --replicas 3 and one at
// ENVOY_NATS_REPLICAS=3 each make streams of three copies, two of them on the other servers. The
// control is a create with neither setting, which makes one copy, so the reading tells one copy
// from three.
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
	}{
		{"control: neither setting", "", []string{"create", "--bucket", bus.SessionBucket}, []string{bus.SessionBucket}, 1},
		{"--replicas 3", "", []string{"create", "--replicas", "3", "--bucket", bus.InterestBucket, "--bucket", bus.RoleClaimBucket},
			[]string{bus.InterestBucket, bus.RoleClaimBucket}, 3},
		{"ENVOY_NATS_REPLICAS=3", "3", []string{"create", "--bucket", bus.KnownSessionBucket, "--bucket", bus.CIStateBucket},
			[]string{bus.KnownSessionBucket, bus.CIStateBucket}, 3},
	} {
		t.Setenv(bus.ReplicasEnvVar, step.replicas)
		if code, stdout, stderr := runCreate(t, append(step.args, "--nats", uri)...); code != 0 {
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
