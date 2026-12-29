package buckets

import (
	"bufio"
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/url"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"

	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/bus/bustest"
	"github.com/sjawhar/envoy/internal/logtest"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/topology"
)

func TestBreakGlassCreatesAMissingBucketAsAListenersUser(t *testing.T) {
	t.Parallel()
	stream := "KV_" + bus.SessionBucket
	normalURI, normalJS := server(t)
	if code, stdout, stderr := runCommandOn(t, clock.Real(), testnats.SeedOnly(""), &world{}, nil, "create", "--nats", normalURI, "--bucket", bus.SessionBucket); code != 0 {
		t.Fatalf("the normal path's create = %d\n%s%s", code, stdout, stderr)
	}
	normal, err := normalJS.StreamInfo(stream)
	if err != nil {
		t.Fatalf("read the normal path's stream: %v", err)
	}

	server, uri, seed := listenerUserServer(t)
	env := testnats.SeedOnly(seed)
	watcher, js := jetStream(t, uri)
	requests := watchStreamRequests(t, server, watcher)

	code, stdout, stderr := runCreateWithRefusedInbox(t, env, "create", "--nats", uri, "--bucket", bus.SessionBucket)
	const unanswered = "envoy-infra buckets: read " + bus.SessionBucket + ": context deadline exceeded"
	if code != 1 || !strings.Contains(stderr, unanswered) {
		t.Fatalf("control: create as a listener's user without --break-glass = %d, want 1 and %q\n%s%s", code, unanswered, stdout, stderr)
	}
	if _, err := js.StreamInfo(stream); !errors.Is(err, natsgo.ErrStreamNotFound) {
		t.Fatalf("control: the create without --break-glass made %s: %v", stream, err)
	}
	requests.take(t)

	w := &world{}
	code, stdout, stderr, resends := runCommandRecordingResends(t, env, w, nil, "create", "--break-glass", "--operator", "operator@example.com", "--bucket", bus.SessionBucket, "--nats", uri)
	if code != 0 || stdout != "created "+bus.SessionBucket+" (1 copies)"+uncertainCreateSuffix {
		t.Fatalf("create --break-glass as a listener's user = %d\n%s%s", code, stdout, stderr)
	}
	if len(w.calls) != 0 {
		t.Fatalf("create --break-glass took a writer proof: %v", w.calls)
	}
	if strings.Contains(stderr, bestEffortWarning) {
		t.Fatalf("create --break-glass printed the best-effort warning, which tells the operator to stop every listener:\n%s", stderr)
	}
	logged := strings.Split(strings.TrimSuffix(stderr, "\n"), "\n")
	if len(logged) != 1 || !strings.Contains(logged[0], "break-glass") || !strings.Contains(logged[0], "operator operator@example.com") ||
		!strings.Contains(logged[0], " "+bus.SessionBucket+" ") || !strings.Contains(logged[0], " on "+uri+",") {
		t.Fatalf("create --break-glass logged %q, want one line naming break-glass, the operator, the bucket and the hub", stderr)
	}
	if got, want := distinctSends(t, requests.take(t), resends), []string{"INFO." + stream, "INFO." + stream, "CREATE." + stream, "INFO." + stream, "INFO." + stream}; !slices.Equal(got, want) {
		t.Fatalf("create --break-glass sent %v to the bucket's stream, want %v", got, want)
	}
	created, err := js.StreamInfo(stream)
	if err != nil {
		t.Fatalf("read the stream create --break-glass made: %v", err)
	}
	identity := created.Config.Metadata[topology.StreamIDMetadataKey]
	if identity == "" || identity == normal.Config.Metadata[topology.StreamIDMetadataKey] {
		t.Fatalf("create --break-glass made %s with the identity %q, want one of its own", stream, identity)
	}
	delete(created.Config.Metadata, topology.StreamIDMetadataKey)
	delete(normal.Config.Metadata, topology.StreamIDMetadataKey)
	if !reflect.DeepEqual(created.Config, normal.Config) {
		t.Fatalf("create --break-glass made %+v\nthe normal path makes %+v", created.Config, normal.Config)
	}
	t.Run("stdout refuses the first create report", func(t *testing.T) {
		w := &world{}
		var stderr bytes.Buffer
		buckets := []string{bus.RoleClaimBucket, bus.KnownSessionBucket}
		args := append([]string{"create", "--break-glass", "--operator", "operator@example.com", "--nats", uri}, bucketFlags(buckets...)...)
		code := command(context.Background(), clock.Real(), env, args, &brokenStdout{}, &stderr, w.run, http.DefaultClient)
		if code != 1 || !strings.Contains(stderr.String(), io.ErrClosedPipe.Error()) {
			t.Fatalf("break-glass create with stdout refusing its report = %d, want 1 naming the write failure:\n%s", code, stderr.String())
		}
		if len(w.calls) != 0 {
			t.Fatalf("create --break-glass took a writer proof: %v", w.calls)
		}
		for _, bucket := range buckets {
			if _, err := js.StreamInfo("KV_" + bucket); err != nil {
				t.Fatalf("stdout refusal interrupted the create of %s: %v", bucket, err)
			}
		}
	})
}

// If this test fails because it is brittle, delete it.
func TestBreakGlassLeavesABucketThatIsThereAsItIs(t *testing.T) {
	t.Setenv(bus.ReplicasEnvVar, "")
	server, uri, seed := listenerUserServer(t)
	watcher, js := jetStream(t, uri)
	config, _ := bus.CopiedBucketConfig(bus.SessionBucket, 1)
	kv, err := js.CreateKeyValue(&config)
	if err != nil {
		t.Fatalf("create the bucket: %v", err)
	}
	if _, err := kv.Put("session-1", []byte("held")); err != nil {
		t.Fatalf("write a key: %v", err)
	}
	stream, missing := "KV_"+bus.SessionBucket, "KV_"+bus.RoleClaimBucket
	before, err := js.StreamInfo(stream)
	if err != nil {
		t.Fatalf("read the bucket: %v", err)
	}
	t.Setenv("NATS_NKEY_SEED", seed)
	requests := watchStreamRequests(t, server, watcher)

	for _, c := range []struct {
		name string
		args []string
		code int
		says string
		sent []string
	}{
		{"create of the bucket there at its copies", []string{"create", "--break-glass", "--operator", "op", "--bucket", bus.SessionBucket},
			0, bus.SessionBucket + " present at 1 copies with its own configuration", []string{"INFO." + stream}},
		{"create at other copies, a missing bucket beside it", []string{"create", "--break-glass", "--operator", "op", "--replicas", "3", "--bucket", bus.RoleClaimBucket, "--bucket", bus.SessionBucket},
			1, "differs: " + stream + ": replicas 1, want 3", []string{"INFO." + missing, "INFO." + stream}},
		{"--break-glass before recreate", []string{"--break-glass", "recreate", "--operator", "op", "--bucket", bus.SessionBucket},
			2, "usage: envoy-infra buckets", nil},
	} {
		t.Run(c.name, func(t *testing.T) {
			requests.take(t)
			w := &world{}
			code, stdout, stderr := runCommand(t, w, nil, append(c.args, "--nats", uri)...)
			if code != c.code || !strings.Contains(stdout+stderr, c.says) || strings.Contains(stdout, "created") || len(w.calls) != 0 {
				t.Fatalf("%v = %d, want %d saying %q, nothing created and no proof taken (%v)\n%s%s", c.args, code, c.code, c.says, w.calls, stdout, stderr)
			}
			if got := requests.take(t); !slices.Equal(got, c.sent) {
				t.Fatalf("%v sent %v to the buckets' streams, want %v", c.args, got, c.sent)
			}
			after, err := js.StreamInfo(stream)
			if err != nil || !after.Created.Equal(before.Created) || !reflect.DeepEqual(after.Config, before.Config) ||
				after.State.Msgs != before.State.Msgs || after.State.LastSeq != before.State.LastSeq {
				t.Fatalf("%s after the refused run: %v, %+v; want it as it was, %+v", stream, err, after, before)
			}
			if entry, err := kv.Get("session-1"); err != nil || string(entry.Value()) != "held" {
				t.Fatalf("the key after the refused run: %v, %v", entry, err)
			}
			if _, err := js.StreamInfo(missing); !errors.Is(err, natsgo.ErrStreamNotFound) {
				t.Fatalf("the refused run made %s: %v", missing, err)
			}
		})
	}
}

func TestBreakGlassIsRefusedWhereItIsMisused(t *testing.T) {
	const nowhere = "nats://127.0.0.1:1"
	for _, c := range []struct {
		args []string
		says string
	}{
		{[]string{"check", "--break-glass", "--operator", "op"}, "--break-glass is create's alone"},
		{[]string{"create", "--break-glass", "--operator", "op", "--bucket", bus.SessionBucket, "--host", "box-1"}, "so --host would check nothing"},
		{[]string{"create", "--break-glass", "--operator", "op", "--bucket", bus.SessionBucket, "--this-machine"}, "so --this-machine would check nothing"},
		{[]string{"create", "--break-glass", "--operator", "op", "--bucket", bus.SessionBucket, "--kube-context", "prod", "--connz", "http://hub:8222"}, "so --connz and --kube-context would check nothing"},
		{[]string{"create", "--break-glass", "--operator", "op", "--bucket", bus.SessionBucket, "--first-deployment"}, "so --first-deployment would check nothing"},
		{[]string{"create", "--break-glass", "--operator", "op", "--bucket", bus.SessionBucket, "--ssh", "ssm-ssh"}, "so --ssh would check nothing"},
		{[]string{"create", "--break-glass", "--bucket", bus.SessionBucket}, "--break-glass needs --operator"},
		{[]string{"create", "--break-glass", "--operator", " ", "--bucket", bus.SessionBucket}, "--break-glass needs --operator"},
		{[]string{"create", "--break-glass", "--operator", "op\nenvoy-infra buckets: forged", "--bucket", bus.SessionBucket}, "--break-glass needs --operator"},
		{[]string{"create", "--break-glass", "--operator", "op"}, "--break-glass needs each --bucket it creates"},
		{[]string{"create", "--operator", "op", "--bucket", bus.SessionBucket, "--host", "box-1"}, "--operator names who runs a --break-glass create"},
	} {
		w := &world{}
		code, stdout, stderr := runCommand(t, w, nil, append(c.args, "--nats", nowhere)...)
		if code != 2 || !strings.Contains(stderr, c.says) || len(w.calls) != 0 {
			t.Errorf("%q = %d, want the usage error %q and no proof taken (%v)\n%s%s", c.args, code, c.says, w.calls, stdout, stderr)
		}
	}
}

type holdingRelay struct {
	trigger  string
	url      string
	listener net.Listener
	once     sync.Once
	reply    string
	held     chan struct{}
	release  chan struct{}
	end      func()
}

func (r *holdingRelay) requireHeld(t *testing.T) {
	t.Helper()
	select {
	case <-r.held:
	default:
		t.Fatalf("the run ended and sent nothing on %s", r.trigger)
	}
}

func startHoldingRelay(t *testing.T, target, trigger string) *holdingRelay {
	t.Helper()
	server, err := url.Parse(target)
	if err != nil || server.Host == "" {
		t.Fatalf("read the hub's URL %q: %v", target, err)
	}
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("listen for the holding relay: %v", err)
	}
	r := &holdingRelay{trigger: trigger, url: "nats://" + listener.Addr().String(), listener: listener,
		held: make(chan struct{}), release: make(chan struct{})}
	r.end = sync.OnceFunc(func() { close(r.release) })
	t.Cleanup(func() {
		r.end()
		_ = listener.Close()
	})
	go r.serve(server.Host)
	return r
}

func (r *holdingRelay) serve(target string) {
	for {
		client, err := r.listener.Accept()
		if err != nil {
			return
		}
		server, err := net.Dial("tcp", target)
		if err != nil {
			_ = client.Close()
			continue
		}
		go func() {
			_, _ = io.Copy(client, server)
			_ = client.Close()
			_ = server.Close()
		}()
		go r.pass(client, server)
	}
}

func (r *holdingRelay) pass(client, server net.Conn) {
	defer func() {
		_ = client.Close()
		_ = server.Close()
	}()
	reader := bufio.NewReader(client)
	for {
		line, err := reader.ReadString('\n')
		if err != nil {
			return
		}
		if _, err := io.WriteString(server, line); err != nil {
			return
		}
		fields := strings.Fields(line)
		if len(fields) < 3 {
			continue
		}
		publish, headed := strings.EqualFold(fields[0], "PUB"), strings.EqualFold(fields[0], "HPUB")
		if !publish && !headed {
			continue
		}
		size, err := strconv.Atoi(fields[len(fields)-1])
		if err != nil {
			return
		}
		if _, err := io.CopyN(server, reader, int64(size)+2); err != nil {
			return
		}
		if fields[1] != r.trigger {
			continue
		}
		reply := ""
		if (publish && len(fields) == 4) || (headed && len(fields) == 5) {
			reply = fields[2]
		}
		r.once.Do(func() {
			r.reply = reply
			close(r.held)
			<-r.release
		})
	}
}

const racerInbox = "_RACER"

type racer struct {
	answer string
	made   *natsgo.StreamInfo
	err    error
	done   chan struct{}
}

func race(t *testing.T, uri string, relay *holdingRelay, stream string, makeBucket func(natsgo.JetStreamContext) error) *racer {
	t.Helper()
	conn, err := testnats.ConnectSeed(t, uri, "", natsgo.CustomInboxPrefix(racerInbox))
	if err != nil {
		t.Fatalf("connect the racer: %v", err)
	}
	t.Cleanup(conn.Close)
	js, err := conn.JetStream(testnats.MaxWait(t))
	if err != nil {
		t.Fatalf("the racer's jetstream: %v", err)
	}
	replies := make(chan *natsgo.Msg, 1024)
	for _, prefix := range []string{natsgo.InboxPrefix, InboxPrefix + "."} {
		if _, err := conn.ChanSubscribe(prefix+">", replies); err != nil {
			t.Fatalf("the racer's watch of the run's answers under %s: %v", prefix, err)
		}
	}
	if err := conn.Flush(); err != nil {
		t.Fatalf("flush the racer's watch: %v", err)
	}
	ctx := testwait.Context(t)
	r := &racer{done: make(chan struct{})}
	go func() {
		defer close(r.done)
		defer relay.end()
		select {
		case <-relay.held:
		case <-ctx.Done():
			r.err = fmt.Errorf("the run sent nothing on %s before the test gave up: %w", relay.trigger, ctx.Err())
			return
		}
		if r.answer, r.err = answerTo(ctx, replies, relay.reply); r.err != nil {
			return
		}
		if r.err = makeBucket(js); r.err != nil {
			return
		}
		asks := testnats.NewReadLimit()
		r.err = testwait.InHelper("race", "the hub to answer for "+stream, func() bool {
			var err error
			r.made, err = testnats.ReadWithin(ctx, asks, func(ctx context.Context) (*natsgo.StreamInfo, error) {
				return js.StreamInfo(stream, natsgo.Context(ctx))
			})
			return err == nil
		})
	}()
	return r
}

func answerTo(ctx context.Context, replies <-chan *natsgo.Msg, reply string) (string, error) {
	for {
		select {
		case msg := <-replies:
			if msg.Subject == reply {
				return string(msg.Data), nil
			}
		case <-ctx.Done():
			return "", fmt.Errorf("no answer to %s before the test gave up: %w", reply, ctx.Err())
		}
	}
}

const resentRequest = "envoy nats stream request unanswered; sending it again"

var resentAs = map[string]string{"STREAM.INFO": "INFO", "handle open": "INFO", "create": "CREATE", "STREAM.CREATE": "CREATE"}

func runCommandRecordingResends(t *testing.T, env func(string) (string, bool), w *world, options []bus.ConnectOption, args ...string) (int, string, string, *logtest.Recorder) {
	t.Helper()
	var stdout, stderr bytes.Buffer
	resends := &logtest.Recorder{}
	code := command(t.Context(), clock.Real(), env, args, &stdout, &stderr, w.run, http.DefaultClient, append(options, bus.WithLogger(slog.New(resends)))...)
	return code, stdout.String(), stderr.String(), resends
}

func distinctSends(t *testing.T, requests []string, logs *logtest.Recorder) []string {
	t.Helper()
	resent := map[string]int{}
	for _, record := range logs.Records() {
		if record.Message != resentRequest {
			continue
		}
		record.Attrs(func(attr slog.Attr) bool {
			if attr.Key != "request" {
				return true
			}
			stream, request, _ := strings.Cut(attr.Value.String(), " ")
			verb, named := resentAs[request]
			switch {
			case stream == bus.Stream:
			case !named:
				t.Errorf("the bus sent %q again, a request this test cannot name", attr.Value.String())
			default:
				resent[verb+"."+stream]++
			}
			return false
		})
	}
	var distinct []string
	for _, request := range requests {
		if n := len(distinct); n > 0 && distinct[n-1] == request && resent[request] > 0 {
			resent[request]--
			continue
		}
		distinct = append(distinct, request)
	}
	if taken := len(requests) - len(distinct); taken > 0 {
		t.Logf("the hub received %v; %d of them the bus logged as sent again", requests, taken)
	}
	for request, left := range resent {
		if left > 0 {
			t.Errorf("the bus logged %d more resends of %s than the hub received after a send of it: %v", left, request, requests)
		}
	}
	return distinct
}

func TestCreateLeavesABucketMadeAfterItsReadAsItIs(t *testing.T) {
	t.Parallel()
	config, seed := listenerUsers(t)
	cluster := testnats.StartClusterConfig(t, 3, config)
	uri := cluster.Servers[0].URL()
	watcher, js := jetStream(t, uri)
	requests := watchStreamRequests(t, cluster.Servers[0], watcher)
	for _, c := range []struct {
		name, bucket, trigger string
		makeBucket            func(natsgo.JetStreamContext) error
		answered              string
		code                  int
		says                  []string
		sent                  []string
	}{
		{
			name:    "at fewer copies when the run's read arrives",
			bucket:  bus.SessionBucket,
			trigger: "$JS.API.STREAM.INFO.KV_" + bus.SessionBucket,
			makeBucket: func(js natsgo.JetStreamContext) error {
				config, _ := bus.CopiedBucketConfig(bus.SessionBucket, 1)
				_, err := js.CreateKeyValue(&config)
				return err
			},
			answered: "stream not found",
			code:     1,
			says: []string{"refused: KV_" + bus.SessionBucket + " was made by another client after the read", "KV_" + bus.SessionBucket + " STREAM.INFO",
				"differs: KV_" + bus.SessionBucket + ": replicas 1, want 3"},
			sent: []string{"INFO", "INFO", "INFO"},
		},
		{
			name:    "with another discard policy and direct get between the create's lookup and its create",
			bucket:  bus.RoleClaimBucket,
			trigger: "$JS.API.INFO",
			makeBucket: func(js natsgo.JetStreamContext) error {
				config, _ := bus.CopiedBucketConfig(bus.RoleClaimBucket, 3)
				if _, err := js.CreateKeyValue(&config); err != nil {
					return err
				}
				info, err := js.StreamInfo("KV_" + bus.RoleClaimBucket)
				if err != nil {
					return err
				}
				legacy := info.Config
				legacy.Discard, legacy.AllowDirect = natsgo.DiscardOld, false
				_, err = js.UpdateStream(&legacy)
				return err
			},
			code: 1,
			says: []string{"refused: KV_" + bus.RoleClaimBucket + " was made by another client after the read", "KV_" + bus.RoleClaimBucket + " create", "stream name already in use",
				"discard policy DiscardOld, want DiscardNew", "direct get false, want true"},
			sent: []string{"INFO", "INFO", "CREATE", "INFO"},
		},
		{
			name:    "at the copies asked for with its own configuration when the run's read arrives",
			bucket:  bus.KnownSessionBucket,
			trigger: "$JS.API.STREAM.INFO.KV_" + bus.KnownSessionBucket,
			makeBucket: func(js natsgo.JetStreamContext) error {
				config, _ := bus.CopiedBucketConfig(bus.KnownSessionBucket, 3)
				_, err := js.CreateKeyValue(&config)
				return err
			},
			answered: "stream not found",
			code:     0,
			says:     []string{bus.KnownSessionBucket + " present at 3 copies with its own configuration, made by another client after the read"},
			sent:     []string{"INFO", "INFO", "INFO"},
		},
	} {
		for _, path := range []string{"break-glass", "normal"} {
			t.Run(c.name+", "+path, func(t *testing.T) {
				args := []string{"create", "--break-glass", "--operator", "op", "--bucket", c.bucket}
				env := testEnv("3", seed)
				if path == "normal" {
					args = []string{"create", "--bucket", c.bucket}
					env = testEnv("3", "")
				}
				stream := "KV_" + c.bucket
				t.Cleanup(func() {
					if err := js.DeleteStream(stream); err != nil && !errors.Is(err, natsgo.ErrStreamNotFound) {
						t.Errorf("delete %s for the next run: %v", stream, err)
					}
					cluster.AwaitMetaApplied(t)
				})
				requests.take(t)
				relay := startHoldingRelay(t, uri, c.trigger)
				r := race(t, uri, relay, stream, c.makeBucket)
				code, stdout, stderr, resends := runCommandRecordingResends(t, env, &world{}, bustest.Answered(t), append(args, "--nats", relay.url)...)
				relay.requireHeld(t)
				<-r.done
				if r.err != nil || !strings.Contains(r.answer, c.answered) {
					t.Fatalf("the racer: %v; the hub answered the run's request %q, want %q", r.err, r.answer, c.answered)
				}
				var sent []string
				for _, request := range distinctSends(t, requests.take(t), resends) {
					verb, _ := strings.CutSuffix(request, "."+stream)
					if verb != "INFO" && verb != "CREATE" {
						t.Errorf("the run sent %s, which changes a stream", request)
					}
					sent = append(sent, verb)
				}
				if after, err := js.StreamInfo(stream); err != nil || !after.Created.Equal(r.made.Created) || !reflect.DeepEqual(after.Config, r.made.Config) {
					t.Errorf("%s after the run: %v, %+v; want it as the racer made it, %+v", stream, err, after, r.made)
				}
				if !slices.Equal(sent, c.sent) {
					t.Errorf("the run sent %v to %s, want %v", sent, stream, c.sent)
				}
				if code != c.code || strings.Contains(stdout, "created") {
					t.Errorf("the run = %d, want %d and no claim that the run created the bucket\n%s%s", code, c.code, stdout, stderr)
				}
				for _, says := range c.says {
					if !strings.Contains(stdout+stderr, says) {
						t.Errorf("the run does not name %q:\n%s%s", says, stdout, stderr)
					}
				}
			})
		}
	}
}
