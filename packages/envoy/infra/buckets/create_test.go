package buckets

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	natsserver "github.com/nats-io/nats-server/v2/server"
	natsgo "github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/envoy/infra/core"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/fixtureenv"
	"github.com/sjawhar/envoy/internal/googleidentity"
	"github.com/sjawhar/envoy/internal/goroutinetest"
	"github.com/sjawhar/envoy/internal/logtest"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/natscred"
)

const uncertainCreateSuffix = ", unless another client created it at the same moment\n"

// runCreate runs the command on Deps that fail t if the run opens the broker's hold routes or the
// hub as the operator (noHold): create takes no hold and no writer proof, and connects to its
// --nats server itself.
func runCreate(t *testing.T, args ...string) (int, string, string) {
	t.Helper()
	return runCommand(t, noHold(t), args...)
}

// streamOf reads bucket's stream, failing t when it cannot.
func streamOf(t *testing.T, js natsgo.JetStreamContext, bucket string) *natsgo.StreamInfo {
	t.Helper()
	info, err := js.StreamInfo("KV_" + bucket)
	if err != nil {
		t.Fatalf("read KV_%s: %v", bucket, err)
	}
	return info
}

// assertUnchanged fails t unless bucket's stream is the one before: the same stream, configuration
// and messages.
func assertUnchanged(t *testing.T, js natsgo.JetStreamContext, bucket string, before *natsgo.StreamInfo) {
	t.Helper()
	after := streamOf(t, js, bucket)
	if !after.Created.Equal(before.Created) || !reflect.DeepEqual(after.Config, before.Config) || after.State.LastSeq != before.State.LastSeq {
		t.Fatalf("KV_%s after the run: %+v\nwant it as it was: %+v", bucket, after, before)
	}
}

// A create of an absent bucket takes no writer proof and no hold: it opens neither the broker's
// hold routes nor the hub as the operator (noHold fails the test if it does), writes nothing on
// standard error, and makes the bucket with its own configuration, bus.CopiedBucketConfig: the
// known-session bucket's 30 days, on file storage, at one copy, the stream nats.go makes of that
// configuration. A flag of the writer proof an earlier create refused beside it is one create does
// not take: flagerr.Parse's usage error, which names no flag and echoes no word, exit 2, and
// nothing is created.
func TestACreateOfAnAbsentBucketTakesNoWriterProof(t *testing.T) {
	t.Setenv(bus.ReplicasEnvVar, "")
	uri, js := server(t)
	code, stdout, stderr := runCreate(t, "create", "--nats", uri, "--bucket", bus.KnownSessionBucket)
	want := "created " + bus.KnownSessionBucket + " (1 copies)" + uncertainCreateSuffix
	if code != 0 || stdout != want || stderr != "" {
		t.Fatalf("create of the absent %s = %d, want 0, %q and nothing on standard error\nstdout: %s\nstderr: %s", bus.KnownSessionBucket, code, want, stdout, stderr)
	}
	info := streamOf(t, js, bus.KnownSessionBucket)
	if info.Config.MaxAge != bus.KnownSessionBucketMaxAge || info.Config.Storage != natsgo.FileStorage || info.Config.Replicas != 1 || info.Config.MaxMsgsPerSubject != 1 {
		t.Fatalf("KV_%s after create: %+v; want file storage, one copy, one value a key and max age %s", bus.KnownSessionBucket, info.Config, bus.KnownSessionBucketMaxAge)
	}

	const unknown = "envoy-infra buckets create: a flag this command does not take, or a malformed one (not echoed: a seed may have been pasted there)\n"
	for _, flags := range [][]string{
		{"--host", "box-1"},
		{"--kube-context", "prod"},
		{"--this-machine"},
		{"--connz", "http://127.0.0.1:8222"},
		{"--first-deployment"},
		{"--ssh", "ssm-ssh"},
	} {
		code, stdout, stderr := runCreate(t, append([]string{"create", "--nats", uri, "--bucket", bus.SessionBucket}, flags...)...)
		if code != 2 || !strings.HasPrefix(stderr, unknown) || stdout != "" {
			t.Errorf("create with %s = %d, want the usage error %q\n%s%s", flags[0], code, unknown, stdout, stderr)
		}
	}
	if _, err := js.StreamInfo("KV_" + bus.SessionBucket); !errors.Is(err, natsgo.ErrStreamNotFound) {
		t.Fatalf("a create refused as a usage error made KV_%s: %v", bus.SessionBucket, err)
	}
}

// TestACreateMetByAnIdenticalCreateSaysWhatTheServerAnswered holds the command after its missing
// bucket lookup and before its create can reach the server. A second client creates the bucket
// with the same configuration during the hold. The cluster reports that the bucket is already
// present, while a standalone server cannot tell the command which client made it.
func TestACreateMetByAnIdenticalCreateSaysWhatTheServerAnswered(t *testing.T) {
	t.Setenv(bus.ReplicasEnvVar, "")
	fixtureenv.Unset(t, "NATS_NKEY_SEED", "NATS_NKEY_SEED_FILE")
	const bucket = bus.KnownSessionBucket
	for _, row := range []struct {
		name   string
		copies int
		want   string
	}{
		{"cluster", 3, bucket + " present at 3 copies with its own configuration, made by another client after the read: left as it is\n"},
		{"single server", 1, "created " + bucket + " (1 copies)" + uncertainCreateSuffix},
	} {
		t.Run(row.name, func(t *testing.T) {
			var uri string
			if row.copies == 3 {
				uri = testnats.StartCluster(t, 3).Servers[0].URL()
			} else {
				_, uri = testnats.Start(t)
			}
			_, js := jetStream(t, uri)
			// The account-info request follows the create's lookup and precedes its
			// STREAM.CREATE. The relay passes it through but holds every following request.
			relay := startHoldingRelay(t, uri, "$JS.API.INFO")
			r := race(t, uri, relay, "KV_"+bucket, func(js natsgo.JetStreamContext) error {
				config, _ := bus.CopiedBucketConfig(bucket, row.copies)
				_, err := js.CreateKeyValue(&config)
				return err
			})
			code, stdout, stderr := runCreate(t, "create", "--nats", relay.url, "--bucket", bucket,
				"--replicas", fmt.Sprint(row.copies))
			<-r.done
			if r.err != nil {
				t.Fatalf("create the bucket while the command is held: %v; command = %d, stdout %q, stderr %q", r.err, code, stdout, stderr)
			}
			if code != 0 || stdout != row.want || stderr != "" {
				t.Fatalf("create = %d, stdout %q, stderr %q; want exit 0, stdout %q and no stderr", code, stdout, stderr, row.want)
			}
			assertUnchanged(t, js, bucket, r.made)

			if row.copies == 3 {
				code, stdout, stderr := runCreate(t, "create", "--nats", uri, "--bucket", bus.RoleClaimBucket, "--replicas", "3")
				want := "created " + bus.RoleClaimBucket + " (3 copies)\n"
				if code != 0 || stdout != want || stderr != "" {
					t.Fatalf("create without a racer = %d, stdout %q, stderr %q; want exit 0, stdout %q and no stderr", code, stdout, stderr, want)
				}
			}
		})
	}
}

// The command's first create reaches the cluster, but its reply never reaches the command.
// The cluster answers the resend with the existing stream's configuration. Neither the
// loss nor a silent STREAM.INFO after that reply should stop the command from reporting the
// bucket as present. The server lets only the stream leader answer STREAM.INFO, which can go
// unanswered during an election even though a peer already answered the duplicate create.
func TestACreateWhoseOwnAnswerWasLostNamesNoOtherClient(t *testing.T) {
	t.Setenv(bus.ReplicasEnvVar, "")
	fixtureenv.Unset(t, "NATS_NKEY_SEED", "NATS_NKEY_SEED_FILE")
	const bucket = bus.KnownSessionBucket
	const stream = "KV_" + bucket
	uri := testnats.StartCluster(t, 3).Servers[0].URL()
	_, js := jetStream(t, uri)
	reads := testnats.StartUnansweredRelayOn(t, uri, "$JS.API.STREAM.INFO."+stream)
	relay := testnats.StartReplyHold(t, reads.URL())
	held := relay.Hold("$JS.API.STREAM.CREATE." + stream)

	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	deps := noHold(t)
	var stdout, stderr strings.Builder
	done := make(chan int, 1)
	go func() {
		defer close(done)
		done <- Command(ctx, []string{"create", "--nats", relay.URL(), "--bucket", bucket, "--replicas", "3"}, &stdout, &stderr, deps)
	}()
	t.Cleanup(func() { <-done })
	select {
	case <-held.Withheld():
		// Both initial looks for the absent bucket have returned. Only a read after the
		// duplicate create can hit this drop.
		reads.Arm(1)
		relay.Drop()
	case code := <-done:
		t.Fatalf("create ended before its first reply was withheld: %d, stdout %q, stderr %q", code, stdout.String(), stderr.String())
	case <-time.After(30 * time.Second):
		t.Fatal("the cluster did not answer the first create")
	}

	const want = bucket + " present at 3 copies with its own configuration after this run sent a create whose answer was lost: left as it is\n"
	if code := <-done; code != 0 || stdout.String() != want || stderr.Len() != 0 {
		t.Fatalf("create = %d, stdout %q, stderr %q; want exit 0, stdout %q and no stderr; stream reads after the drop was armed: %d",
			code, stdout.String(), stderr.String(), want, reads.Sent())
	}
	if got := reads.Sent(); got != 0 {
		t.Errorf("create sent %d stream reads after the first create's reply was lost, want none", got)
	}
	if info := streamOf(t, js, bucket); info.Config.Replicas != 3 {
		t.Fatalf("created stream has %d replicas, want 3", info.Config.Replicas)
	}
}

// create can run again. A bucket there at the copies asked for with its own configuration is
// present: the run says so on a line naming it, exits 0, opens no hold, and sends the bucket's
// stream one read and nothing else, so the stream is the one it was, keys and all. The second run
// of the same create, after the first made the bucket, is that run.
func TestACreateOfABucketThereWithItsOwnConfigurationIsPresent(t *testing.T) {
	t.Setenv(bus.ReplicasEnvVar, "")
	hub, uri := testnats.Start(t)
	conn, js := jetStream(t, uri)
	requests := watchStreamRequests(t, hub, conn)
	args := []string{"create", "--nats", uri, "--bucket", bus.KnownSessionBucket, "--bucket", bus.RoleClaimBucket}
	wantFirst := "created " + bus.KnownSessionBucket + " (1 copies)" + uncertainCreateSuffix +
		"created " + bus.RoleClaimBucket + " (1 copies)" + uncertainCreateSuffix
	if code, stdout, stderr := runCreate(t, args...); code != 0 || stdout != wantFirst {
		t.Fatalf("the first create = %d, want both buckets created\n%s%s", code, stdout, stderr)
	}
	kv, err := js.KeyValue(bus.RoleClaimBucket)
	if err != nil {
		t.Fatalf("open the role-claim bucket: %v", err)
	}
	if _, err := kv.Put("role-1", []byte("held")); err != nil {
		t.Fatalf("write a key: %v", err)
	}
	before := map[string]*natsgo.StreamInfo{}
	for _, bucket := range []string{bus.KnownSessionBucket, bus.RoleClaimBucket} {
		before[bucket] = streamOf(t, js, bucket)
	}
	requests.take(t)

	code, stdout, stderr := runCreate(t, args...)
	want := bus.KnownSessionBucket + " present at 1 copies with its own configuration: left as it is\n" +
		bus.RoleClaimBucket + " present at 1 copies with its own configuration: left as it is\n"
	if code != 0 || stdout != want || stderr != "" {
		t.Fatalf("the create again = %d, want 0 and\n%s\nstdout: %s\nstderr: %s", code, want, stdout, stderr)
	}
	if got, want := requests.take(t), []string{"INFO.KV_" + bus.KnownSessionBucket, "INFO.KV_" + bus.RoleClaimBucket}; !slices.Equal(got, want) {
		t.Fatalf("the create again sent %v to the buckets' streams, want %v", got, want)
	}
	for bucket, info := range before {
		assertUnchanged(t, js, bucket, info)
	}
	if entry, err := kv.Get("role-1"); err != nil || string(entry.Value()) != "held" {
		t.Fatalf("the key after the create again: %v, %v", entry, err)
	}
}

// A bucket there at other copies than the run asks for refuses the run, exit 1, naming the copies
// it has and the copies asked for, and nothing is created: not the absent bucket named beside it,
// which the run would otherwise make at the copies asked for, and no change to the bucket that is
// there. No hold is opened.
func TestACreateOfABucketThereAtOtherCopiesNamesThem(t *testing.T) {
	t.Setenv(bus.ReplicasEnvVar, "")
	uri, js := server(t)
	makeBuckets(t, js, bus.KnownSessionBucket)
	before := streamOf(t, js, bus.KnownSessionBucket)
	code, stdout, stderr := runCreate(t, "create", "--nats", uri, "--replicas", "3", "--bucket", bus.KnownSessionBucket, "--bucket", bus.RoleClaimBucket)
	if want := "differs: KV_" + bus.KnownSessionBucket + ": replicas 1, want 3"; code != 1 || !strings.Contains(stderr, want) || !strings.Contains(stderr, "nothing is created") || stdout != "" {
		t.Fatalf("create at 3 copies of a bucket at 1 = %d, want 1 naming %q and nothing created\nstdout: %s\nstderr: %s", code, want, stdout, stderr)
	}
	assertUnchanged(t, js, bus.KnownSessionBucket, before)
	if _, err := js.StreamInfo("KV_" + bus.RoleClaimBucket); !errors.Is(err, natsgo.ErrStreamNotFound) {
		t.Fatalf("the refused create made KV_%s: %v", bus.RoleClaimBucket, err)
	}
}

// A bucket there at the copies asked for with another configuration than its own refuses the run,
// exit 1, naming each difference: another history and maximum age at once, each named; another
// storage; the discard policy and direct get of a bucket nats.go made before nats-server 2.7.2
// and 2.9; a subject beside the bucket's own; a stream it sources; a republish of its subjects; a
// mirror of another stream in place of its subjects; and a field the create sets that no row above
// names, each named by its JSON name: rollups refused and deletes allowed, a cap on its messages, a
// cap on its consumers with another duplicate window, and a sealed stream, which takes no write.
// A stream that persists its writes asynchronously at one copy, which can lose a write it
// acknowledged, is named too: persist_mode is a field nats.go's legacy configuration does not
// hold, so the run reads the stream as the server answers it (bus.ServedStreamConfig). The bucket
// is left as it is. The session bucket's maximum age is left out of the comparison: the listeners
// set it from ENVOY_SESSION_MAX_AGE on the running bucket, so a session bucket at another age is
// present. No hold is opened.
func TestACreateOfABucketThereWithAnotherConfigurationNamesIt(t *testing.T) {
	t.Setenv(bus.ReplicasEnvVar, "")
	for _, c := range []struct {
		name   string
		bucket string
		change func(*natsgo.KeyValueConfig)
		update func(*natsgo.StreamConfig)
		code   int
		says   []string
		// stream, when set, makes the bucket's stream in place of nats.go's create of the bucket.
		stream func(*natsgo.Conn, natsgo.JetStreamContext, string) error
	}{
		{"another history and max age", bus.KnownSessionBucket, func(config *natsgo.KeyValueConfig) { config.History, config.TTL = 2, time.Hour }, nil,
			1, []string{"history 2, want 1", fmt.Sprintf("max age 1h0m0s, want %s", bus.KnownSessionBucketMaxAge)}, nil},
		{"another storage", bus.CIStateBucket, func(config *natsgo.KeyValueConfig) { config.Storage = natsgo.MemoryStorage }, nil,
			1, []string{"storage Memory, want File"}, nil},
		{"an old discard policy and no direct get", bus.InterestBucket, nil, func(config *natsgo.StreamConfig) { config.Discard, config.AllowDirect = natsgo.DiscardOld, false },
			1, []string{"discard policy DiscardOld, want DiscardNew", "direct get false, want true"}, nil},
		{"the session bucket at another age, which ENVOY_SESSION_MAX_AGE sets", bus.SessionBucket, func(config *natsgo.KeyValueConfig) { config.TTL = 3 * time.Hour }, nil,
			0, []string{bus.SessionBucket + " present at 1 copies"}, nil},
		{"a subject beside its own", bus.RoleClaimBucket, nil, func(config *natsgo.StreamConfig) { config.Subjects = append(config.Subjects, "envoy_extra.>") },
			1, []string{"subjects $KV." + bus.RoleClaimBucket + ".>,envoy_extra.>, want $KV." + bus.RoleClaimBucket + ".>"}, nil},
		{"a stream it sources", bus.KnownSessionBucket, nil, func(config *natsgo.StreamConfig) { config.Sources = []*natsgo.StreamSource{{Name: "envoy_origin"}} },
			1, []string{"sources envoy_origin, want none"}, nil},
		{"a republish of its subjects", bus.CIStateBucket, nil, func(config *natsgo.StreamConfig) {
			config.RePublish = &natsgo.RePublish{Source: "$KV." + bus.CIStateBucket + ".>", Destination: "envoy_republished.>"}
		}, 1, []string{"republish $KV." + bus.CIStateBucket + ".> to envoy_republished.>, want none"}, nil},
		{"a mirror in place of its subjects", bus.InterestBucket, nil, nil,
			1, []string{"mirror envoy_origin, want none", "subjects none, want $KV." + bus.InterestBucket + ".>"},
			func(_ *natsgo.Conn, js natsgo.JetStreamContext, bucket string) error {
				if _, err := js.AddStream(&natsgo.StreamConfig{Name: "envoy_origin", Subjects: []string{"envoy_origin.>"}}); err != nil {
					return err
				}
				stream, _ := bus.CopiedBucketStreamConfig(bucket, 1, "2.15.1")
				stream.Subjects, stream.Mirror = nil, &natsgo.StreamSource{Name: "envoy_origin"}
				_, err := js.AddStream(&stream)
				return err
			}},
		{"rollups refused and deletes allowed", bus.KnownSessionBucket, nil, nil,
			1, []string{"allow_rollup_hdrs false, want true", "deny_delete false, want true"},
			func(_ *natsgo.Conn, js natsgo.JetStreamContext, bucket string) error {
				stream, _ := bus.CopiedBucketStreamConfig(bucket, 1, "2.15.1")
				stream.AllowRollup, stream.DenyDelete = false, false
				_, err := js.AddStream(&stream)
				return err
			}},
		{"a cap on its messages", bus.RoleClaimBucket, nil, nil,
			1, []string{"max_msgs 1000, want -1"},
			func(_ *natsgo.Conn, js natsgo.JetStreamContext, bucket string) error {
				stream, _ := bus.CopiedBucketStreamConfig(bucket, 1, "2.15.1")
				stream.MaxMsgs = 1000
				_, err := js.AddStream(&stream)
				return err
			}},
		{"a cap on its consumers and another duplicate window", bus.CIStateBucket, nil, nil,
			1, []string{"max_consumers 5, want -1", "duplicate_window 1s, want 2m0s"},
			func(_ *natsgo.Conn, js natsgo.JetStreamContext, bucket string) error {
				stream, _ := bus.CopiedBucketStreamConfig(bucket, 1, "2.15.1")
				stream.MaxConsumers, stream.Duplicates = 5, time.Second
				_, err := js.AddStream(&stream)
				return err
			}},
		{"a sealed stream", bus.InterestBucket, nil, func(config *natsgo.StreamConfig) { config.Sealed = true },
			1, []string{"sealed true, want false"}, nil},
		{"its writes persisted asynchronously at one copy", bus.KnownSessionBucket, nil, nil,
			1, []string{"persist_mode Async, want Default"},
			func(conn *natsgo.Conn, _ natsgo.JetStreamContext, bucket string) error {
				js, err := jetstream.New(conn)
				if err != nil {
					return err
				}
				legacy, _ := bus.CopiedBucketStreamConfig(bucket, 1, "2.15.1")
				stream, err := asServed(legacy)
				if err != nil {
					return err
				}
				stream.PersistMode = jetstream.AsyncPersistMode
				_, err = js.CreateStream(context.Background(), stream)
				return err
			}},
	} {
		t.Run(c.name, func(t *testing.T) {
			_, uri := testnats.Start(t)
			conn, js := jetStream(t, uri)
			config, _ := bus.CopiedBucketConfig(c.bucket, 1)
			if c.change != nil {
				c.change(&config)
			}
			if c.stream != nil {
				if err := c.stream(conn, js, c.bucket); err != nil {
					t.Fatalf("make the bucket's stream: %v", err)
				}
			} else if _, err := js.CreateKeyValue(&config); err != nil {
				t.Fatalf("create the bucket: %v", err)
			}
			if c.update != nil {
				stream := streamOf(t, js, c.bucket).Config
				c.update(&stream)
				if _, err := js.UpdateStream(&stream); err != nil {
					t.Fatalf("update the bucket's stream: %v", err)
				}
			}
			before := streamOf(t, js, c.bucket)
			code, stdout, stderr := runCreate(t, "create", "--nats", uri, "--bucket", c.bucket)
			if code != c.code {
				t.Fatalf("create = %d, want %d\nstdout: %s\nstderr: %s", code, c.code, stdout, stderr)
			}
			for _, says := range c.says {
				if !strings.Contains(stdout+stderr, says) {
					t.Errorf("create does not name %q\nstdout: %s\nstderr: %s", says, stdout, stderr)
				}
			}
			assertUnchanged(t, js, c.bucket, before)
		})
	}
}

// bucketDifferences names every field of a bucket's stream as the server answers it but the two it
// leaves out by name: each field of jetstream.StreamConfig, which holds every field nats-server
// 2.15 answers (persist_mode, allow_atomic and the others nats.go's legacy configuration drops
// among them), set to another value than the stream create makes gives one difference, named in
// differenceNames' words or by its JSON name. So a comparison of a picked list of fields, or of
// the legacy configuration, fails on the first field it leaves out. The session bucket's maximum
// age gives none, and of the metadata only a key nats-server writes itself (_nats.) gives none: a
// key of the bucket's own, beside the server's, is named.
func TestBucketDifferencesNamesEveryFieldButTheTwoLeftOut(t *testing.T) {
	want := servedStream(t, bus.KnownSessionBucket)
	names := map[string]string{}
	for _, named := range differenceNames {
		names[named.field] = named.name
	}
	config := reflect.TypeOf(want)
	for i := range config.NumField() {
		field := config.Field(i)
		name := names[field.Name]
		if name == "" {
			name, _, _ = strings.Cut(field.Tag.Get("json"), ",")
		}
		have := want
		value := reflect.ValueOf(&have).Elem().Field(i)
		value.Set(otherValue(t, value))
		if differences := bucketDifferences(bus.KnownSessionBucket, have, want); len(differences) != 1 || !strings.HasPrefix(differences[0], name+" ") {
			t.Errorf("%s set to another value: differences %q, want one naming %q", field.Name, differences, name)
		}
	}
	for _, c := range []struct {
		name   string
		bucket string
		change func(*jetstream.StreamConfig)
		want   []string
	}{
		{"the session bucket's maximum age", bus.SessionBucket, func(stream *jetstream.StreamConfig) { stream.MaxAge = time.Hour }, nil},
		{"another bucket's maximum age", bus.KnownSessionBucket, func(stream *jetstream.StreamConfig) { stream.MaxAge = time.Hour },
			[]string{fmt.Sprintf("max age 1h0m0s, want %s", bus.KnownSessionBucketMaxAge)}},
		{"the keys nats-server writes", bus.KnownSessionBucket, func(stream *jetstream.StreamConfig) {
			stream.Metadata = map[string]string{"_nats.level": "5", "_nats.req.level": "0", "_nats.ver": "2.15.3"}
		}, nil},
		{"a key of its own beside the server's", bus.KnownSessionBucket, func(stream *jetstream.StreamConfig) {
			stream.Metadata = map[string]string{"_nats.level": "5", "owner": "operator"}
		}, []string{"metadata map[owner:operator], want map[]"}},
	} {
		want := servedStream(t, c.bucket)
		have := want
		c.change(&have)
		if differences := bucketDifferences(c.bucket, have, want); !slices.Equal(differences, c.want) {
			t.Errorf("%s: differences %q, want %q", c.name, differences, c.want)
		}
	}
}

// servedStream is the stream a create of bucket at one copy makes, as the server answers it
// (asServed).
func servedStream(t *testing.T, bucket string) jetstream.StreamConfig {
	t.Helper()
	stream, ok := bus.CopiedBucketStreamConfig(bucket, 1, "2.15.1")
	if !ok {
		t.Fatalf("%s is no copied bucket", bucket)
	}
	served, err := asServed(stream)
	if err != nil {
		t.Fatalf("read %s's stream as the server answers it: %v", bucket, err)
	}
	return served
}

// otherValue is a value of v's type other than v: a number one more, the other bool, a longer text,
// list or map, a pointer set where v is nil and nil where it is set, and a struct with its first
// field changed.
func otherValue(t *testing.T, v reflect.Value) reflect.Value {
	t.Helper()
	other := reflect.New(v.Type()).Elem()
	switch v.Kind() {
	case reflect.Bool:
		other.SetBool(!v.Bool())
	case reflect.Int, reflect.Int8, reflect.Int16, reflect.Int32, reflect.Int64:
		other.SetInt(v.Int() + 1)
	case reflect.Uint, reflect.Uint8, reflect.Uint16, reflect.Uint32, reflect.Uint64:
		other.SetUint(v.Uint() + 1)
	case reflect.String:
		other.SetString(v.String() + "x")
	case reflect.Slice:
		element := reflect.New(v.Type().Elem()).Elem()
		switch element.Kind() {
		case reflect.String:
			element.SetString("x")
		case reflect.Pointer:
			element.Set(reflect.New(element.Type().Elem()))
		}
		other = reflect.Append(reflect.AppendSlice(reflect.MakeSlice(v.Type(), 0, v.Len()+1), v), element)
	case reflect.Map:
		other = reflect.MakeMap(v.Type())
		for _, key := range v.MapKeys() {
			other.SetMapIndex(key, v.MapIndex(key))
		}
		other.SetMapIndex(reflect.ValueOf("owner"), reflect.ValueOf("x"))
	case reflect.Pointer:
		if v.IsNil() {
			other = reflect.New(v.Type().Elem())
		}
	case reflect.Struct:
		other.Set(v)
		other.Field(0).Set(otherValue(t, other.Field(0)))
	default:
		t.Fatalf("no other value for a field of type %s", v.Type())
	}
	return other
}

// syncBuffer is a writer a run writes to on its own goroutine while the test reads it.
type syncBuffer = logtest.Buffer

// awaitText waits until b holds text, failing t after 30 s.
func awaitText(t *testing.T, b *syncBuffer, text string) {
	t.Helper()
	for deadline := time.Now().Add(30 * time.Second); !strings.Contains(b.String(), text); time.Sleep(20 * time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatalf("the run wrote no %q in 30 s:\n%s", text, b.String())
		}
	}
}

// gkeUsers is the authorization of a hub whose gke user holds the in-cluster gke listener's grant
// (core.ListenerHostPermissions) with every publish subject holding one of without taken out, and
// whose watcher, which a client presenting no credential becomes, may do anything. It fails t when
// without names a text no subject of the grant holds, so a grant the test means to narrow is
// narrowed.
func gkeUsers(t *testing.T, public, watcher string, without ...string) string {
	t.Helper()
	grant := core.ListenerHostPermissions("gke")
	for _, text := range without {
		before := len(grant.Publish.Allow)
		grant.Publish.Allow = slices.DeleteFunc(slices.Clone(grant.Publish.Allow), func(subject string) bool { return strings.Contains(subject, text) })
		if len(grant.Publish.Allow) == before {
			t.Fatalf("no subject of the gke grant holds %q", text)
		}
	}
	everything := core.Rules{Allow: []string{">"}}
	config, err := core.Authorization{Users: []core.User{
		{Name: "gke", NKey: public, Publish: &grant.Publish, Subscribe: &grant.Subscribe, HasSeed: true},
		{Name: "watcher", NKey: watcher, Publish: &everything, Subscribe: &everything},
	}, NoAuthUser: "watcher"}.Render(nil)
	if err != nil {
		t.Fatalf("render the hub's users: %v", err)
	}
	return config
}

// shortenRefusalWait sets refusalWait and refusalRetry until t ends.
func shortenRefusalWait(t *testing.T, wait, retry time.Duration) {
	savedWait, savedRetry := refusalWait, refusalRetry
	refusalWait, refusalRetry = wait, retry
	t.Cleanup(func() { refusalWait, refusalRetry = savedWait, savedRetry })
}

// A create the hub refuses under its user's grant is sent again until the grant arrives, as a
// Job's run right after the apply that grants it is refused until the hub reloads its auth.conf.
// Here the gke user starts with the gke listener's grant less every subject of the known-session
// bucket, so its read of KV_envoy_known_sessions is refused; once the run says so, the hub reloads
// with the read granted and the create not, so its create is refused; once the run says that, the
// hub reloads with the whole grant, and the run creates the bucket and exits 0. The run is the
// Job's command, create --inbox-prefix _INBOX., so its replies come on the prefix the gke user
// receives.
func TestACreateRefusedUnderItsGrantIsSentAgainUntilTheGrantArrives(t *testing.T) {
	t.Setenv(bus.ReplicasEnvVar, "")
	shortenRefusalWait(t, time.Minute, 200*time.Millisecond)
	seed, public := testnats.User(t)
	_, watcher := testnats.User(t)
	stream := "KV_" + bus.KnownSessionBucket
	server, uri := testnats.StartConfig(t, gkeUsers(t, public, watcher, stream, "$KV."+bus.KnownSessionBucket+"."), []string{"-js"}, true)
	_, js := jetStream(t, uri)
	t.Setenv("NATS_NKEY_SEED", seed)

	stdout, stderr := &syncBuffer{}, &syncBuffer{}
	done := make(chan int, 1)
	go func() {
		done <- Command(context.Background(), []string{"create", "--inbox-prefix", "_INBOX.", "--bucket", bus.KnownSessionBucket, "--nats", uri}, stdout, stderr, noHold(t))
	}()
	awaitText(t, stderr, "read KV_"+bus.KnownSessionBucket+": refused under this user's grant")
	if err := server.Reload(t, gkeUsers(t, public, watcher, "$JS.API.STREAM.CREATE."+stream)); err != nil {
		t.Fatalf("reload with the read granted: %v", err)
	}
	awaitText(t, stderr, "create KV_"+bus.KnownSessionBucket+": refused under this user's grant")
	if err := server.Reload(t, gkeUsers(t, public, watcher)); err != nil {
		t.Fatalf("reload with the whole grant: %v", err)
	}
	select {
	case code := <-done:
		if want := "created " + bus.KnownSessionBucket + " (1 copies)" + uncertainCreateSuffix; code != 0 || stdout.String() != want {
			t.Fatalf("the run = %d, want 0 and %q\nstdout: %s\nstderr: %s", code, want, stdout, stderr)
		}
	case <-time.After(time.Minute):
		t.Fatalf("the run had not ended a minute after the whole grant\nstderr: %s", stderr)
	}
	if !strings.Contains(stderr.String(), `Permissions Violation for Publish to "$JS.API.STREAM.INFO.`+stream+`"`) {
		t.Errorf("the first refusal's line does not name the server's refusal:\n%s", stderr)
	}
	if info := streamOf(t, js, bus.KnownSessionBucket); info.Config.MaxAge != bus.KnownSessionBucketMaxAge {
		t.Fatalf("%s after the run: %+v", stream, info.Config)
	}
}

// A refusal that lasts past refusalWait fails the run, exit 1, naming the refusal, and the run
// ends within that bound; nothing is created. The bound is a second here and 180 s in a release.
func TestACreateRefusedPastItsWaitFails(t *testing.T) {
	t.Setenv(bus.ReplicasEnvVar, "")
	shortenRefusalWait(t, time.Second, 200*time.Millisecond)
	seed, public := testnats.User(t)
	_, watcher := testnats.User(t)
	stream := "KV_" + bus.KnownSessionBucket
	_, uri := testnats.StartConfig(t, gkeUsers(t, public, watcher, stream, "$KV."+bus.KnownSessionBucket+"."), []string{"-js"}, true)
	_, js := jetStream(t, uri)
	t.Setenv("NATS_NKEY_SEED", seed)
	started := time.Now()
	code, stdout, stderr := runCreate(t, "create", "--inbox-prefix", "_INBOX.", "--bucket", bus.KnownSessionBucket, "--nats", uri)
	took := time.Since(started)
	if code != 1 || !strings.Contains(stderr, "envoy-infra buckets: read "+bus.KnownSessionBucket+": ") || !strings.Contains(stderr, `Permissions Violation for Publish to "$JS.API.STREAM.INFO.`+stream+`"`) || stdout != "" {
		t.Fatalf("a create refused past its wait = %d, want 1 naming the refusal\nstdout: %s\nstderr: %s", code, stdout, stderr)
	}
	if took < 600*time.Millisecond || took > 10*time.Second {
		t.Fatalf("the refused run took %s, want about its 1 s wait", took)
	}
	if _, err := js.StreamInfo(stream); !errors.Is(err, natsgo.ErrStreamNotFound) {
		t.Fatalf("the refused run made %s: %v", stream, err)
	}
}

// The bound a refused request is sent again within is 180 s, sent again every 5 s: a hub's
// configuration reloader takes a new auth.conf within that.
func TestARefusedRequestIsSentAgainForUpTo180Seconds(t *testing.T) {
	if refusalWait != 180*time.Second || refusalRetry != 5*time.Second {
		t.Fatalf("refusalWait %s and refusalRetry %s, want 3m0s and 5s", refusalWait, refusalRetry)
	}
}

// A refused request is sent again only while the next send fits before the run's bound. With a
// 1 s bound and 400 ms between sends, a third send is at least 800 ms in and a fourth would not
// fit, so a send the server refuses throughout is made two or three times; a send after the bound
// would make it four or five.
func TestARefusedSendStopsWhenTheNextWouldNotFitTheWait(t *testing.T) {
	shortenRefusalWait(t, time.Second, 400*time.Millisecond)
	sends := 0
	_, err := untilGranted(context.Background(), &syncBuffer{}, time.Now().Add(refusalWait), "read KV_"+bus.KnownSessionBucket, func() (struct{}, error) {
		sends++
		return struct{}{}, bus.ErrPublishDenied
	})
	if !errors.Is(err, bus.ErrPublishDenied) {
		t.Fatalf("a send refused throughout ended with %v, want the refusal", err)
	}
	if sends < 2 || sends > 3 {
		t.Fatalf("a send refused throughout was made %d times in a 1 s wait, 400 ms apart, want 2 or 3", sends)
	}
}

// ownInbox is the reply prefix of a user that subscribes its own inboxes alone (ownInbox.>), and
// not nats.go's _INBOX.>: a run as that user has its answers only with an --inbox-prefix naming it.
const ownInbox = "_INBOX_buckets_test"

// A user granted exactly the in-cluster gke listener's permissions, which subscribes _INBOX.> and
// no other reply prefix, runs create with no --inbox-prefix, its replies on nats.go's own _INBOX.
// prefix: it makes the absent known-session bucket, and its runs with --inbox-prefix _INBOX. (the
// Job's argument) and _INBOX, without its dot, find it present. The grant is not widened. A user
// that subscribes ownInbox.> alone runs create with --inbox-prefix naming that prefix, with its dot
// or without, and makes the role-claim bucket and then finds it present. The control is that
// user's run with no --inbox-prefix: its grant refuses the subscription to _INBOX., so the run's
// read draws no answer and the run fails with nothing made, which shows that a run takes its
// replies on the prefix --inbox-prefix names and on _INBOX. with none. A prefix that is no
// subject's is a usage error.
func TestAListenersUserRunsCreateOnTheInboxPrefixItNames(t *testing.T) {
	t.Setenv(bus.ReplicasEnvVar, "")
	_, uri, seed := listenerUserServer(t)
	t.Setenv("NATS_NKEY_SEED", seed)
	code, stdout, stderr := runCreate(t, "create", "--bucket", bus.KnownSessionBucket, "--nats", uri)
	if want := "created " + bus.KnownSessionBucket + " (1 copies)" + uncertainCreateSuffix; code != 0 || stdout != want {
		t.Fatalf("create as gke with no --inbox-prefix = %d, want 0 and %q\nstdout: %s\nstderr: %s", code, want, stdout, stderr)
	}
	for _, prefix := range []string{"_INBOX.", "_INBOX"} {
		code, stdout, stderr := runCreate(t, "create", "--inbox-prefix", prefix, "--bucket", bus.KnownSessionBucket, "--nats", uri)
		if want := bus.KnownSessionBucket + " present at 1 copies with its own configuration: left as it is\n"; code != 0 || stdout != want {
			t.Fatalf("create again as gke with --inbox-prefix %s = %d, want 0 and %q\nstdout: %s\nstderr: %s", prefix, code, want, stdout, stderr)
		}
	}

	ownSeed, ownPublic := testnats.User(t)
	_, ownURI := testnats.StartConfig(t, testnats.SubscribeGrantConfig(ownPublic, ownInbox+".>"), []string{"-js"}, false)
	t.Setenv("NATS_NKEY_SEED", ownSeed)
	own, err := testnats.ConnectSeed(t, ownURI, ownSeed, natsgo.CustomInboxPrefix(ownInbox))
	if err != nil {
		t.Fatalf("connect as the user of %s.> on its own prefix: %v", ownInbox, err)
	}
	t.Cleanup(own.Close)
	ownJS, err := own.JetStream(natsgo.MaxWait(5 * time.Second))
	if err != nil {
		t.Fatalf("jetstream as the user of %s.>: %v", ownInbox, err)
	}
	stream := "KV_" + bus.RoleClaimBucket
	code, stdout, stderr = runCreate(t, "create", "--bucket", bus.RoleClaimBucket, "--nats", ownURI)
	if code != 1 || !strings.Contains(stderr, "read "+bus.RoleClaimBucket+": ") || stdout != "" {
		t.Fatalf("control: create as the user of %s.> with no --inbox-prefix = %d, want 1 failing its read\nstdout: %s\nstderr: %s", ownInbox, code, stdout, stderr)
	}
	if _, err := ownJS.StreamInfo(stream); !errors.Is(err, natsgo.ErrStreamNotFound) {
		t.Fatalf("control: the failed run made %s: %v", stream, err)
	}
	t.Logf("control: create as the user of %s.> with no --inbox-prefix = %d: %s", ownInbox, code, strings.TrimSpace(stderr))
	for _, c := range []struct{ prefix, want string }{
		{ownInbox + ".", "created " + bus.RoleClaimBucket + " (1 copies)" + uncertainCreateSuffix},
		{ownInbox, bus.RoleClaimBucket + " present at 1 copies with its own configuration: left as it is\n"},
	} {
		code, stdout, stderr := runCreate(t, "create", "--inbox-prefix", c.prefix, "--bucket", bus.RoleClaimBucket, "--nats", ownURI)
		if code != 0 || stdout != c.want {
			t.Fatalf("create as the user of %s.> with --inbox-prefix %s = %d, want 0 and %q\nstdout: %s\nstderr: %s", ownInbox, c.prefix, code, c.want, stdout, stderr)
		}
	}

	for _, prefix := range []string{"", "_INBOX.*", "_INBOX.>", "_INBOX..x", "_INBOX x"} {
		code, stdout, stderr := runCreate(t, "create", "--bucket", bus.SessionBucket, "--nats", uri, "--inbox-prefix", prefix)
		if says := "envoy-infra buckets create: --inbox-prefix is no inbox prefix"; code != 2 || !strings.Contains(stderr, says) || stdout != "" {
			t.Errorf("create --inbox-prefix %q = %d, want the usage error %q\nstdout: %s\nstderr: %s", prefix, code, says, stdout, stderr)
		}
	}
}

// --inbox-prefix _INBOX., the Job's argument, reaches nats.go as its own default inbox, with no
// custom prefix set: nats.go@v1.55.0 refuses a custom prefix that ends in "." (nats.go:1757,
// "nats: invalid custom prefix"), which the control shows by setting that prefix through the bus,
// so inboxOption cuts the dot and sets none for _INBOX. Each prefix is applied to a real connection
// and the inbox it makes is read: _INBOX. and _INBOX make _INBOX.<id>, the subjects a listener's
// user subscribes (_INBOX.>), and another prefix, such as ownInbox, makes <prefix>.<id>.
func TestTheInboxPrefixReachesNatsGo(t *testing.T) {
	uri, _ := server(t)
	if _, err := bus.Connect([]string{uri}, bus.WithInboxPrefix("_INBOX.")); err == nil || !strings.Contains(err.Error(), "nats: invalid custom prefix") {
		t.Fatalf("control: bus.Connect with the custom prefix _INBOX. = %v, want nats.go's refusal \"nats: invalid custom prefix\"", err)
	}
	for _, c := range []struct {
		flag, inbox string
		options     int
	}{
		{"_INBOX.", natsgo.InboxPrefix, 0},
		{"_INBOX", natsgo.InboxPrefix, 0},
		{ownInbox, ownInbox + ".", 1},
	} {
		options, ok := inboxOption(c.flag)
		if !ok || len(options) != c.options {
			t.Fatalf("inboxOption(%q) = %d options, %t; want %d, true", c.flag, len(options), ok, c.options)
		}
		client, err := bus.Connect([]string{uri}, options...)
		if err != nil {
			t.Fatalf("connect with --inbox-prefix %s: %v", c.flag, err)
		}
		if inbox := client.Conn.NewInbox(); !strings.HasPrefix(inbox, c.inbox) || strings.Count(inbox, ".") != strings.Count(c.inbox, ".") {
			t.Errorf("--inbox-prefix %s makes the inbox %s, want %s<id>", c.flag, inbox, c.inbox)
		}
		client.Close()
	}
}

// The Job's exact command - create --inbox-prefix _INBOX. --bucket envoy_known_sessions --replicas 3
// - on a three-server hub, as a user that may publish only what the in-cluster gke listener may and
// subscribe only _INBOX.>: the first run creates the bucket at three copies, having had every
// reply, and the second says it is present and exits 0, as the command with no --inbox-prefix,
// nats.go's own _INBOX. prefix, does. The control is the same command with --inbox-prefix naming
// another prefix, whose replies that user may not receive: it fails with nothing made.
func TestTheJobsCreateRunsAsAUserSubscribingOnlyInboxes(t *testing.T) {
	t.Setenv(bus.ReplicasEnvVar, "")
	seed, public := testnats.User(t)
	_, watcher := testnats.User(t)
	grant := core.ListenerHostPermissions("gke")
	inboxes := core.Rules{Allow: []string{natsgo.InboxPrefix + ">"}}
	everything := core.Rules{Allow: []string{">"}}
	config, err := core.Authorization{Users: []core.User{
		{Name: "gke", NKey: public, Publish: &grant.Publish, Subscribe: &inboxes, HasSeed: true},
		{Name: "watcher", NKey: watcher, Publish: &everything, Subscribe: &everything},
	}, NoAuthUser: "watcher"}.Render(nil)
	if err != nil {
		t.Fatalf("render the hub's users: %v", err)
	}
	cluster := testnats.StartClusterConfig(t, 3, config)
	uri := cluster.Servers[0].URL()
	_, js := jetStream(t, uri)
	t.Setenv("NATS_NKEY_SEED", seed)
	job := []string{"create", "--inbox-prefix", "_INBOX.", "--bucket", bus.KnownSessionBucket, "--replicas", "3", "--nats", uri}

	control := slices.Clone(job)
	control[2] = ownInbox + "."
	if code, stdout, stderr := runCreate(t, control...); code != 1 || stdout != "" {
		t.Fatalf("control: the command with --inbox-prefix %s. = %d, want 1 with nothing made\nstdout: %s\nstderr: %s", ownInbox, code, stdout, stderr)
	}
	code, stdout, stderr := runCreate(t, job...)
	if want := "created " + bus.KnownSessionBucket + " (3 copies)\n"; code != 0 || stdout != want {
		t.Fatalf("the Job's command = %d, want 0 and %q\nstdout: %s\nstderr: %s", code, want, stdout, stderr)
	}
	if info := streamOf(t, js, bus.KnownSessionBucket); info.Config.Replicas != 3 || info.Config.MaxAge != bus.KnownSessionBucketMaxAge {
		t.Fatalf("KV_%s after the Job's command: %+v; want three copies and max age %s", bus.KnownSessionBucket, info.Config, bus.KnownSessionBucketMaxAge)
	}
	present := bus.KnownSessionBucket + " present at 3 copies with its own configuration: left as it is\n"
	code, stdout, stderr = runCreate(t, job...)
	if code != 0 || stdout != present {
		t.Fatalf("the Job's command again = %d, want 0 and %q\nstdout: %s\nstderr: %s", code, present, stdout, stderr)
	}
	code, stdout, stderr = runCreate(t, slices.Delete(slices.Clone(job), 1, 3)...)
	if code != 0 || stdout != present {
		t.Fatalf("the command with no --inbox-prefix = %d, want 0 and %q\nstdout: %s\nstderr: %s", code, present, stdout, stderr)
	}
}

// An interrupt in a create's refusal wait ends the run at once: exit 1 naming the interrupt, the
// cause main's signal context carries, and no STREAM.CREATE reaches the hub, though the hub grants
// the create right after the interrupt, before the wait would send it again. The gke user's grant
// holds every subject of the known-session bucket but its create, so the run's read finds the
// bucket absent and its create is refused; once the run says so, the run's context is cancelled
// and the hub reloads with the whole grant. The wait is the release's, every 5 s within 180 s.
func TestACreateInterruptedInItsRefusalWaitCreatesNothing(t *testing.T) {
	t.Setenv(bus.ReplicasEnvVar, "")
	seed, public := testnats.User(t)
	_, watcher := testnats.User(t)
	stream := "KV_" + bus.KnownSessionBucket
	server, uri := testnats.StartConfig(t, gkeUsers(t, public, watcher, "$JS.API.STREAM.CREATE."+stream), []string{"-js"}, true)
	conn, js := jetStream(t, uri)
	requests := watchStreamRequests(t, server, conn)
	t.Setenv("NATS_NKEY_SEED", seed)

	ctx, interrupt := context.WithCancelCause(context.Background())
	defer interrupt(nil)
	stdout, stderr := &syncBuffer{}, &syncBuffer{}
	done := make(chan int, 1)
	go func() {
		done <- Command(ctx, []string{"create", "--inbox-prefix", "_INBOX.", "--bucket", bus.KnownSessionBucket, "--nats", uri}, stdout, stderr, noHold(t))
	}()
	awaitText(t, stderr, "create "+stream+": refused under this user's grant")
	interrupted := time.Now()
	interrupt(errors.New("interrupt signal received"))
	if err := server.Reload(t, gkeUsers(t, public, watcher)); err != nil {
		t.Fatalf("reload with the whole grant: %v", err)
	}
	select {
	case code := <-done:
		took := time.Since(interrupted)
		want := "envoy-infra buckets create: stopped: interrupt signal received; it starts no create after this"
		if code != 1 || !strings.Contains(stderr.String(), want) || stdout.String() != "" || took > 2*time.Second {
			t.Fatalf("the interrupted run = %d after %s, want 1 within 2 s naming %q\nstdout: %s\nstderr: %s", code, took.Round(time.Millisecond), want, stdout, stderr)
		}
	case <-time.After(30 * time.Second):
		t.Fatalf("the run had not ended 30 s after the interrupt\nstderr: %s", stderr)
	}
	if got := requests.take(t); slices.Contains(got, "CREATE."+stream) {
		t.Fatalf("the interrupted run sent %v, want no create", got)
	}
	if _, err := js.StreamInfo(stream); !errors.Is(err, natsgo.ErrStreamNotFound) {
		t.Fatalf("the interrupted run made %s: %v", stream, err)
	}
}

// heldJetStream is the JetStream context a create is given, which holds the first request of one
// kind the create sends through it until the test lets it go (let), and then sends it on: holds
// names the account's JetStream info ("INFO", AccountInfo, the first request of a bucket's create,
// which bus.CreateMissingCopiedBucket sends before its STREAM.CREATE) or the stream's create
// ("STREAM.CREATE", AddStream). reached is closed when the held request arrives; every other
// request goes to the server at once. creates counts the STREAM.CREATEs sent through it, held or
// not.
type heldJetStream struct {
	natsgo.JetStreamContext
	holds            string
	reached, release chan struct{}
	held, released   sync.Once
	creates          atomic.Int32
}

func holdFirst(js natsgo.JetStreamContext, holds string) *heldJetStream {
	return &heldJetStream{JetStreamContext: js, holds: holds, reached: make(chan struct{}), release: make(chan struct{})}
}

// hold waits for the release when kind is the first request of the kind h holds.
func (h *heldJetStream) hold(kind string) {
	first := false
	if kind == h.holds {
		h.held.Do(func() { first = true })
	}
	if first {
		close(h.reached)
		<-h.release
	}
}

// let lets the held request go, once however often it is called.
func (h *heldJetStream) let() { h.released.Do(func() { close(h.release) }) }

func (h *heldJetStream) AccountInfo(opts ...natsgo.JSOpt) (*natsgo.AccountInfo, error) {
	h.hold("INFO")
	return h.JetStreamContext.AccountInfo(opts...)
}

func (h *heldJetStream) AddStream(cfg *natsgo.StreamConfig, opts ...natsgo.JSOpt) (*natsgo.StreamInfo, error) {
	h.creates.Add(1)
	h.hold("STREAM.CREATE")
	return h.JetStreamContext.AddStream(cfg, opts...)
}

// heldCreate is a create run (createBuckets) of the known-session bucket on a server of the test's
// own, through a connection made as the run makes its own and a JetStream context that holds the
// first request of one kind (heldJetStream): uri is the server's, js the test's own context on it,
// interrupt ends the run's context with a cause, and done answers the run's exit code.
type heldCreate struct {
	uri            string
	js             natsgo.JetStreamContext
	held           *heldJetStream
	interrupt      context.CancelCauseFunc
	stdout, stderr *syncBuffer
	done           chan int
}

// startHeldCreate starts a heldCreate whose context holds the first request of the kind holds, and
// returns once that request has arrived. The hold is let go when the test ends, whatever it did.
func startHeldCreate(t *testing.T, holds string) *heldCreate {
	t.Helper()
	t.Setenv(bus.ReplicasEnvVar, "")
	uri, js := server(t)
	client, err := bus.Connect([]string{uri})
	if err != nil {
		t.Fatalf("connect as the run does: %v", err)
	}
	t.Cleanup(client.Close)
	ctx, interrupt := context.WithCancelCause(context.Background())
	run := &heldCreate{uri: uri, js: js, held: holdFirst(client.JS(), holds), interrupt: interrupt, stdout: &syncBuffer{}, stderr: &syncBuffer{}, done: make(chan int, 1)}
	t.Cleanup(func() {
		interrupt(nil)
		run.held.let()
	})
	go func() {
		run.done <- createBuckets(ctx, run.stdout, run.stderr, client.Conn, run.held, []string{bus.KnownSessionBucket}, 1)
	}()
	select {
	case <-run.held.reached:
	case <-time.After(30 * time.Second):
		t.Fatalf("the create sent no %s in 30 s\nstdout: %s\nstderr: %s", holds, run.stdout, run.stderr)
	}
	return run
}

// createInBus is the function a bucket's create runs in, as a goroutine's trace names it: bus's
// addBucketStream, on the goroutine bus.Bounded starts, which runs on to its own end once the run
// stops waiting for it.
const createInBus = "github.com/sjawhar/envoy/internal/bus.addBucketStream("

// createGoroutines is the id of each goroutine running a bucket's create (createInBus).
func createGoroutines() []uint64 { return goroutinetest.Running(createInBus) }

// awaitCreatesEnded waits until each goroutine of ids has returned (goroutinetest.Live), so what
// a create the run stopped waiting for sends has been sent, failing t after 30 s.
func awaitCreatesEnded(t *testing.T, ids []uint64) {
	t.Helper()
	for deadline := time.Now().Add(30 * time.Second); slices.ContainsFunc(ids, goroutinetest.Live); time.Sleep(10 * time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatalf("a bucket's create (goroutines %v) still ran 30 s after its held request was let go", ids)
		}
	}
}

// An interrupt while a create's request is in flight ends the run at once, and the run's last line
// says what the hub may still do with that request (stopped). The JetStream context the run is
// given holds one request of the create until the test lets it go, after the interrupt
// (startHeldCreate). The test then waits for the create the run stopped waiting for to end on its
// own goroutine (awaitCreatesEnded) before it reads what that create sent, and runs create again:
//
//   - held at the account's JetStream info, the create's first request, no STREAM.CREATE follows:
//     the create reads its context before it (bus's addBucketStream), so the bucket stays absent
//     and create run again makes it. With that read replaced by a 3 s sleep, the STREAM.CREATE goes
//     out once the sleep ends and makes the bucket, after the run stopped. With the run's context
//     not passed to the create (bus.CreateMissingCopiedBucket(context.Background(), ...)), the run
//     waits the held request out and has not ended 5 s after the interrupt.
//   - held at the STREAM.CREATE, the create already sent lands after the run has stopped, as the
//     line says ("one it had sent may still land"), and create run again finds the bucket present.
//
// Before the interrupt each row takes the goroutines that run the create (createGoroutines), and
// fails when there are none, so the wait for them to end is not a wait for nothing. No test of the
// package runs in parallel with another, so a create running then is the test's own. The control
// is TestACreateWhoseAccountInfoIsHeldAndLetGoGoesOn.
func TestACreateInterruptedWithItsRequestInFlightSaysWhatMayLand(t *testing.T) {
	const stoppedLine = "envoy-infra buckets create: stopped: interrupt signal received; it starts no create after this, but one it had sent may still land: run create again to see what the hub holds\n"
	for _, c := range []struct {
		name, holds string
		creates     int32
		lands       bool
		again       string
	}{
		{"interrupted while its account info is held", "INFO", 0, false, "created " + bus.KnownSessionBucket + " (1 copies)" + uncertainCreateSuffix},
		{"interrupted while its STREAM.CREATE is held", "STREAM.CREATE", 1, true, bus.KnownSessionBucket + " present at 1 copies with its own configuration: left as it is\n"},
	} {
		t.Run(c.name, func(t *testing.T) {
			run := startHeldCreate(t, c.holds)
			creates := createGoroutines()
			if len(creates) == 0 {
				t.Fatalf("no goroutine runs %s while the create's %s is held, so the wait for the create to end would wait for nothing", createInBus, c.holds)
			}
			run.interrupt(errors.New("interrupt signal received"))
			var code int
			select {
			case code = <-run.done:
			case <-time.After(5 * time.Second):
				t.Fatalf("the run had not ended 5 s after the interrupt, with its %s held: it waited the request out", c.holds)
			}
			run.held.let()
			awaitCreatesEnded(t, creates)
			if code != 1 || run.stdout.String() != "" || run.stderr.String() != stoppedLine {
				t.Fatalf("the run = %d, want 1\nstdout: %q\nstderr: %q\nwant:   %q", code, run.stdout, run.stderr, stoppedLine)
			}
			if creates := run.held.creates.Load(); creates != c.creates {
				t.Fatalf("the create sent %d STREAM.CREATE once it had ended, want %d", creates, c.creates)
			}
			if _, err := run.js.StreamInfo("KV_" + bus.KnownSessionBucket); (err == nil) != c.lands {
				t.Fatalf("KV_%s once the stopped run's create had ended: %v, want it there: %t", bus.KnownSessionBucket, err, c.lands)
			}
			if code, out, errOut := runCreate(t, "create", "--nats", run.uri, "--bucket", bus.KnownSessionBucket); code != 0 || out != c.again {
				t.Fatalf("create run again after the stopped run = %d, want 0 and %q\nstdout: %s\nstderr: %s", code, c.again, out, errOut)
			}
		})
	}
}

// A create whose account info is held and let go while the run is live goes on and makes the
// bucket, and the wait for the create to end sees its STREAM.CREATE: the hold is on the create's
// path, so the first row of TestACreateInterruptedWithItsRequestInFlightSaysWhatMayLand holds the
// request the create sends before its STREAM.CREATE, and a STREAM.CREATE sent after that request
// is answered is counted there.
func TestACreateWhoseAccountInfoIsHeldAndLetGoGoesOn(t *testing.T) {
	run := startHeldCreate(t, "INFO")
	creates := createGoroutines()
	run.held.let()
	var code int
	select {
	case code = <-run.done:
	case <-time.After(30 * time.Second):
		t.Fatalf("the run had not ended 30 s after its held account info was let go\nstdout: %s\nstderr: %s", run.stdout, run.stderr)
	}
	awaitCreatesEnded(t, creates)
	if want := "created " + bus.KnownSessionBucket + " (1 copies)" + uncertainCreateSuffix; code != 0 || run.stdout.String() != want || run.stderr.String() != "" {
		t.Fatalf("the run = %d, want 0 and %q\nstdout: %q\nstderr: %q", code, want, run.stdout, run.stderr)
	}
	if creates := run.held.creates.Load(); creates != 1 {
		t.Fatalf("the create sent %d STREAM.CREATE, want 1", creates)
	}
}

// wantNoServerVersionRefusal is the line create writes when its connection reports no server
// version (noServerVersion), with undone, what the run left undone.
func wantNoServerVersionRefusal(undone string) string {
	return "envoy-infra buckets create: refused: the connection reports no server version, as one that is not connected does, and each bucket is judged against the stream its create makes on the hub's version; " + undone + ": run create again\n"
}

// A connection that reports no server version refuses the run before any read, with a line of its
// own, and nothing is read or created. ConnectedServerVersion answers "" while a connection is not
// connected, and the run reads it once, before its reads. Here the version is read off a
// connection that has been closed and the reads go through one to the same server that is
// connected: the state of a run whose connection came back between the version's read and the
// first stream read. The control reads the version off the connected connection: the present bucket
// is left as it is, exit 0.
func TestACreateOnAConnectionReportingNoServerVersionIsRefusedForThat(t *testing.T) {
	t.Setenv(bus.ReplicasEnvVar, "")
	refusal := wantNoServerVersionRefusal("nothing is read or created")
	for _, c := range []struct {
		name            string
		present, closed bool
		code            int
		stdout, stderr  string
	}{
		{"a present bucket", true, true, 1, "", refusal},
		{"an absent bucket", false, true, 1, "", refusal},
		{"control: a present bucket, the version read off the connected connection", true, false, 0, bus.KnownSessionBucket + " present at 1 copies with its own configuration: left as it is\n", ""},
	} {
		t.Run(c.name, func(t *testing.T) {
			hub, uri := testnats.Start(t)
			_, js := jetStream(t, uri)
			if c.present {
				makeBuckets(t, js, bus.KnownSessionBucket)
			}
			conn, reads := jetStream(t, uri)
			versions := conn
			if c.closed {
				versions = testnats.Connect(t, uri)
				versions.Close()
				if version := versions.ConnectedServerVersion(); version != "" {
					t.Fatalf("a closed connection reports server version %q, want none: this row holds nothing", version)
				}
			}
			requests := watchStreamRequests(t, hub, conn)
			var stdout, stderr strings.Builder
			code := createBuckets(t.Context(), &stdout, &stderr, versions, reads, []string{bus.KnownSessionBucket}, 1)
			if code != c.code || stdout.String() != c.stdout || stderr.String() != c.stderr {
				t.Fatalf("the run = %d, want %d\nstdout: %q\nwant:   %q\nstderr: %q\nwant:   %q", code, c.code, stdout.String(), c.stdout, stderr.String(), c.stderr)
			}
			if got := requests.take(t); c.closed && len(got) != 0 {
				t.Fatalf("the refused run sent %v to the bucket's stream, want nothing", got)
			}
			if _, err := js.StreamInfo("KV_" + bus.KnownSessionBucket); !c.present && !errors.Is(err, natsgo.ErrStreamNotFound) {
				t.Fatalf("the refused run made KV_%s: %v", bus.KnownSessionBucket, err)
			}
		})
	}
}

// heldDial is a connection's dialer whose dials fail while it is held, so a reconnect that has
// failed one dial waits its ReconnectWait before the next, until a ForceReconnect wakes it. A dial
// that blocked instead would hold the connection's lock, which ConnectedServerVersion takes too.
type heldDial struct{ held atomic.Bool }

func (d *heldDial) Dial(network, address string) (net.Conn, error) {
	if d.held.Load() {
		return nil, errors.New("this dial is held by the test")
	}
	return net.Dial(network, address)
}

// reconnectingJetStream is the JetStream context a create is given on conn, a connection dialled
// through dial. Once the request at names is answered - the create's lookup of the bucket
// ("lookup", KeyValue) or the account's JetStream info ("account info", AccountInfo) - it holds
// dial and drops the connection (ForceReconnect), so the connection is reconnecting, and reports no
// server version, until the create's STREAM.CREATE, which lets dial go and wakes the reconnect
// first. With no dial (the control) nothing is dropped. version is what the connection reported
// when that request returned, and creates counts the STREAM.CREATEs sent through it.
type reconnectingJetStream struct {
	natsgo.JetStreamContext
	conn    *natsgo.Conn
	dial    *heldDial
	at      string
	version atomic.Pointer[string]
	creates atomic.Int32
}

// answered drops the connection when request is the one r drops it after, and notes the version
// the connection then reports.
func (r *reconnectingJetStream) answered(request string) error {
	if request != r.at {
		return nil
	}
	if r.dial != nil {
		r.dial.held.Store(true)
		if dropped := r.conn.ForceReconnect(); dropped != nil {
			return dropped
		}
	}
	version := r.conn.ConnectedServerVersion()
	r.version.Store(&version)
	return nil
}

func (r *reconnectingJetStream) KeyValue(bucket string) (natsgo.KeyValue, error) {
	kv, err := r.JetStreamContext.KeyValue(bucket)
	if dropped := r.answered("lookup"); dropped != nil {
		return nil, dropped
	}
	return kv, err
}

func (r *reconnectingJetStream) AccountInfo(opts ...natsgo.JSOpt) (*natsgo.AccountInfo, error) {
	info, err := r.JetStreamContext.AccountInfo(opts...)
	if dropped := r.answered("account info"); dropped != nil {
		return nil, dropped
	}
	return info, err
}

func (r *reconnectingJetStream) AddStream(cfg *natsgo.StreamConfig, opts ...natsgo.JSOpt) (*natsgo.StreamInfo, error) {
	r.creates.Add(1)
	if r.at == "stream create" {
		// The create lands and its answer is lost: the stream is made, the connection is dropped
		// and held, and the send answers as one the server left unanswered, which the bus sends
		// again (sentAgain). The send after it meets a connection that is reconnecting.
		info, err := r.JetStreamContext.AddStream(cfg, opts...)
		if err != nil {
			return info, err
		}
		if dropped := r.answered("stream create"); dropped != nil {
			return nil, dropped
		}
		return nil, natsgo.ErrTimeout
	}
	if r.dial != nil {
		r.dial.held.Store(false)
		_ = r.conn.ForceReconnect()
	}
	return r.JetStreamContext.AddStream(cfg, opts...)
}

// reconnectingRun runs a create (createBuckets) of the known-session bucket at replicas copies on a
// server of the test's own, through a connection that drops once the request at is answered and
// reconnects only at the create's STREAM.CREATE, or never drops when drops is false
// (reconnectingJetStream). It returns the run's exit code and output, the context, and the test's
// own JetStream context on the server.
func reconnectingRun(t *testing.T, at string, drops bool, replicas int) (code int, stdout, stderr string, reconnecting *reconnectingJetStream, js natsgo.JetStreamContext) {
	t.Helper()
	uri, js := server(t)
	dial := &heldDial{}
	conn, err := natsgo.Connect(uri, natsgo.SetCustomDialer(dial), natsgo.ReconnectWait(time.Hour), natsgo.MaxReconnects(-1))
	if err != nil {
		t.Fatalf("connect: %v", err)
	}
	t.Cleanup(conn.Close)
	t.Cleanup(func() { dial.held.Store(false) })
	connJS, err := conn.JetStream()
	if err != nil {
		t.Fatalf("open JetStream: %v", err)
	}
	reconnecting = &reconnectingJetStream{JetStreamContext: connJS, conn: conn, at: at}
	if drops {
		reconnecting.dial = dial
	}
	var out, errOut strings.Builder
	code = createBuckets(t.Context(), &out, &errOut, conn, reconnecting, []string{bus.KnownSessionBucket}, replicas)
	if version := reconnecting.version.Load(); version == nil || (*version == "") != drops {
		t.Fatalf("the connection reported server version %v when its %s returned, want none: %t: this row holds nothing", version, at, drops)
	}
	return code, out.String(), errOut.String(), reconnecting, js
}

// A create whose connection drops after its account info, and reconnects only later, sends no
// STREAM.CREATE and is refused for the server version it cannot read. The create reads the
// server's version a second time after the account info (bus's addBucketStream), as nats.go does,
// for the stream's discard policy; a connection that is reconnecting reports none, which nats.go
// reads as a server too old for a discard policy of new. The run's own read, before its first read
// of a stream, found the version; the connection is dropped once the account info is answered and
// its reconnect held until a STREAM.CREATE (reconnectingJetStream). The control is the same run
// with no drop, which makes the bucket with a discard policy of new.
func TestACreateWhoseConnectionReconnectsAfterItsAccountInfoSendsNoCreate(t *testing.T) {
	t.Setenv(bus.ReplicasEnvVar, "")
	refusal := wantNoServerVersionRefusal("KV_" + bus.KnownSessionBucket + " is not created")
	for _, c := range []struct {
		name           string
		drops          bool
		code           int
		stdout, stderr string
		creates        int32
	}{
		{"dropped after its account info, its reconnect held", true, 1, "", refusal, 0},
		{"control: not dropped", false, 0, "created " + bus.KnownSessionBucket + " (1 copies)" + uncertainCreateSuffix, "", 1},
	} {
		t.Run(c.name, func(t *testing.T) {
			code, stdout, stderr, reconnecting, js := reconnectingRun(t, "account info", c.drops, 1)
			if code != c.code || stdout != c.stdout || stderr != c.stderr {
				t.Fatalf("the run = %d, want %d\nstdout: %q\nwant:   %q\nstderr: %q\nwant:   %q", code, c.code, stdout, c.stdout, stderr, c.stderr)
			}
			if creates := reconnecting.creates.Load(); creates != c.creates {
				t.Fatalf("the create sent %d STREAM.CREATE, want %d", creates, c.creates)
			}
			info, err := js.StreamInfo("KV_" + bus.KnownSessionBucket)
			switch {
			case c.drops && !errors.Is(err, natsgo.ErrStreamNotFound):
				t.Fatalf("the refused run made KV_%s: %v", bus.KnownSessionBucket, err)
			case !c.drops && (err != nil || info.Config.Discard != natsgo.DiscardNew):
				t.Fatalf("control: KV_%s = %v, %v, want it made with a discard policy of new", bus.KnownSessionBucket, info, err)
			}
		})
	}
}

// A create whose connection drops after its lookup of the bucket, before the create's first read
// of the server version, is refused for that version with create's own line, as one that drops
// after the account info is. That first read (bus's addBucketStream) returns bus.ErrNoServerVersion
// when the connection reports no version. At 3 copies, an error that took the bus's
// refused-settings path would name ENVOY_NATS_REPLICAS=3 (bus.refusedSettings), so the exact
// match on create's own line also holds that the no-version error does not go that way.
// TestACreateWhoseConnectionReconnectsAfterItsAccountInfoSendsNoCreate has the harness control.
func TestACreateWhoseConnectionReconnectsAfterItsLookupIsRefusedForNoServerVersion(t *testing.T) {
	t.Setenv(bus.ReplicasEnvVar, "")
	refusal := wantNoServerVersionRefusal("KV_" + bus.KnownSessionBucket + " is not created")
	code, stdout, stderr, reconnecting, js := reconnectingRun(t, "lookup", true, 3)
	if code != 1 || stdout != "" || stderr != refusal {
		t.Fatalf("the run = %d, want 1\nstdout: %q\nstderr: %q\nwant:   %q", code, stdout, stderr, refusal)
	}
	if creates := reconnecting.creates.Load(); creates != 0 {
		t.Fatalf("the create sent %d STREAM.CREATE, want none", creates)
	}
	if _, err := js.StreamInfo("KV_" + bus.KnownSessionBucket); !errors.Is(err, natsgo.ErrStreamNotFound) {
		t.Fatalf("the refused run made KV_%s: %v", bus.KnownSessionBucket, err)
	}
}

// A create whose STREAM.CREATE lands and whose answer is lost says the bucket may be there, not
// that it is not created. A create the server leaves unanswered is sent again (bus's sentAgain),
// and that send ends at its first read of the server version, having sent nothing, when the
// connection is reconnecting: the first send still made the stream. The bus marks the failure of
// a create that sent a STREAM.CREATE (bus.ErrStreamCreateSent), and the run's line says so. Here
// the fake answers the first STREAM.CREATE as unanswered after it has made the stream, and drops
// the connection with it.
func TestACreateWhoseSentStreamCreateLosesItsAnswerSaysTheBucketMayBeThere(t *testing.T) {
	t.Setenv(bus.ReplicasEnvVar, "")
	refusal := wantNoServerVersionRefusal("KV_" + bus.KnownSessionBucket + " may have been created: a create of it was sent and its answer was never read")
	code, stdout, stderr, reconnecting, js := reconnectingRun(t, "stream create", true, 1)
	if code != 1 || stdout != "" || stderr != refusal {
		t.Fatalf("the run = %d, want 1\nstdout: %q\nstderr: %q\nwant:   %q", code, stdout, stderr, refusal)
	}
	if creates := reconnecting.creates.Load(); creates != 1 {
		t.Fatalf("the create sent %d STREAM.CREATE, want the one whose answer was lost", creates)
	}
	if _, err := js.StreamInfo("KV_" + bus.KnownSessionBucket); err != nil {
		t.Fatalf("the hub holds no KV_%s, so the run's line is right and this test proves nothing: %v", bus.KnownSessionBucket, err)
	}
}

// A create whose STREAM.CREATE the server answers with a refusal says what the server answered,
// and not that the bucket may have been created: an answered refusal made no stream. The hub's
// account here holds at most one stream (an account limit), and holds one already, so the server
// answers the bucket's create that the account has reached its maximum number of streams. The run
// fails naming that answer, and the hub holds no bucket.
func TestACreateWhoseStreamCreateIsRefusedSaysNothingMayHaveLanded(t *testing.T) {
	t.Setenv(bus.ReplicasEnvVar, "")
	const config = "accounts {\n  LIMITED {\n    jetstream { max_streams: 1 }\n    users = [ { user: limited, password: limited } ]\n  }\n}\nno_auth_user: limited\n"
	_, uri := testnats.StartConfig(t, config, []string{"-js"}, true)
	conn, js := jetStream(t, uri)
	if _, err := js.AddStream(&natsgo.StreamConfig{Name: "FILLER", Subjects: []string{"filler.>"}}); err != nil {
		t.Fatalf("make the account's one stream: %v", err)
	}
	var out, errOut strings.Builder
	code := createBuckets(t.Context(), &out, &errOut, conn, js, []string{bus.KnownSessionBucket}, 1)
	stdout, stderr := out.String(), errOut.String()
	if code != 1 || stdout != "" || !strings.Contains(stderr, "maximum number of streams reached") {
		t.Fatalf("the run = %d, want 1 naming the server's refusal\nstdout: %q\nstderr: %q", code, stdout, stderr)
	}
	if strings.Contains(stderr, "may have landed") || strings.Contains(stderr, "may have been created") {
		t.Fatalf("the run says a create the server refused may have landed:\nstderr: %q", stderr)
	}
	if _, err := js.StreamInfo("KV_" + bus.KnownSessionBucket); !errors.Is(err, natsgo.ErrStreamNotFound) {
		t.Fatalf("the hub holds KV_%s after the refused create (%v), so the refusal this test reads never happened", bus.KnownSessionBucket, err)
	}
}

// A request refused through a whole wait is reported once: by the run's one line naming the
// refusal on standard error, and by no line of the connection's, where the bus logs the refusal of
// a copied bucket's request at WARN, once for each bucket and request kind ("envoy nats async
// error", options' async error callback). The read of the known-session bucket is refused for the
// whole of a 2 s wait, sent again every 100 ms, so about 20 times, and the run fails naming the
// refusal. The control is a client of the same user without bus.WithPublishRefusalsUnlogged, whose
// one refused read the recorder holds at WARN, so the count below sees such a line where one is
// written.
func TestARefusalWaitLogsTheRefusalOnce(t *testing.T) {
	t.Setenv(bus.ReplicasEnvVar, "")
	shortenRefusalWait(t, 2*time.Second, 100*time.Millisecond)
	seed, public := testnats.User(t)
	_, watcher := testnats.User(t)
	stream := "KV_" + bus.KnownSessionBucket
	_, uri := testnats.StartConfig(t, gkeUsers(t, public, watcher, stream, "$KV."+bus.KnownSessionBucket+"."), []string{"-js"}, true)
	t.Setenv("NATS_NKEY_SEED", seed)
	logs := recordResends(t)
	refusal := `Permissions Violation for Publish to "$JS.API.STREAM.INFO.` + stream + `"`
	logged := func() int {
		count := 0
		for _, record := range logs.Records() {
			record.Attrs(func(attr slog.Attr) bool {
				if record.Level >= slog.LevelWarn && attr.Key == "error" && strings.Contains(attr.Value.String(), refusal) {
					count++
				}
				return true
			})
		}
		return count
	}

	code, stdout, stderr := runCreate(t, "create", "--inbox-prefix", "_INBOX.", "--bucket", bus.KnownSessionBucket, "--nats", uri)
	if code != 1 || !strings.Contains(stderr, "envoy-infra buckets: read "+bus.KnownSessionBucket+": ") || !strings.Contains(stderr, refusal) || stdout != "" {
		t.Fatalf("a create refused through its wait = %d, want 1 naming the refusal\nstdout: %s\nstderr: %s", code, stdout, stderr)
	}
	if lines := strings.Count(stderr, "refused under this user's grant"); lines != 1 {
		t.Errorf("the run wrote %d lines saying its read is refused, want 1\n%s", lines, stderr)
	}
	if lines := logged(); lines != 0 {
		t.Fatalf("the run's connection logged %d refusals of its read at WARN or above over the wait, want none", lines)
	}

	client, err := bus.Connect([]string{uri})
	if err != nil {
		t.Fatalf("control: connect as the gke user: %v", err)
	}
	defer client.Close()
	if _, err := client.JS().StreamInfo(stream); !errors.Is(err, bus.ErrPublishDenied) {
		t.Fatalf("control: the read without the option = %v, want %v", err, bus.ErrPublishDenied)
	}
	for deadline := time.Now().Add(5 * time.Second); logged() == 0; time.Sleep(20 * time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatalf("control: a client without bus.WithPublishRefusalsUnlogged logged no refusal of its read at WARN or above in 5 s")
		}
	}
	t.Logf("control: a client without the option logged %d refusal of its one read at WARN or above", logged())
}

// holdingRelay relays a create's connections to a hub, the run's side a protocol message at a
// time, and holds the run between two of its requests: once it has passed on the run's first
// publish on trigger, it reads nothing more from the run until the hold ends. That publish reaches
// the hub, which answers it, and nothing the run sends after it reaches the hub before the hold
// ends, however the scheduler orders the run and the racer.
type holdingRelay struct {
	trigger  string
	url      string
	listener net.Listener
	once     sync.Once
	reply    string        // the held publish's reply subject, set before held is closed
	held     chan struct{} // closed once the publish on trigger has been passed on
	release  chan struct{} // closed by end
	end      func()        // ends the hold; the test's end ends it too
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

// serve joins each connection the relay accepts to the hub until the listener closes.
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

// pass relays what the client sends to the hub, a protocol message at a time, and holds after the
// first publish on trigger. A client sends CONNECT, SUB, UNSUB, PING, PONG and publishes, and a
// publish (`PUB <subject> [reply] <bytes>`, `HPUB <subject> [reply] <header bytes> <bytes>`) is
// followed by that many bytes and a CRLF.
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

// racerInbox is the reply prefix of a racer's own requests, which the request watch leaves out.
const racerInbox = "_RACER"

// racer is another client of the hub, on the hub directly as the user a client presenting no
// credential becomes (the watcher of listenerUsers, or the one user of a server with none), that
// makes a bucket while a holdingRelay holds a create.
type racer struct {
	answer string             // the hub's answer to the run's held request
	made   *natsgo.StreamInfo // the bucket's stream once the racer made it
	err    error
	done   chan struct{}
}

// race starts a racer on the hub at uri: once relay holds the run, it waits for the hub's answer to
// the held request, makes the bucket whose stream is stream with makeBucket, waits until the hub
// answers for that stream, and ends the hold. The run's replies arrive under nats.go's _INBOX.,
// create's default prefix, whichever user it runs as.
func race(t *testing.T, uri string, relay *holdingRelay, stream string, makeBucket func(natsgo.JetStreamContext) error) *racer {
	t.Helper()
	conn, err := testnats.ConnectSeed(t, uri, "", natsgo.CustomInboxPrefix(racerInbox))
	if err != nil {
		t.Fatalf("connect the racer: %v", err)
	}
	t.Cleanup(conn.Close)
	js, err := conn.JetStream()
	if err != nil {
		t.Fatalf("the racer's jetstream: %v", err)
	}
	replies, err := conn.SubscribeSync(natsgo.InboxPrefix + ">")
	if err != nil {
		t.Fatalf("the racer's watch of the run's answers: %v", err)
	}
	if err := conn.Flush(); err != nil {
		t.Fatalf("flush the racer's watch: %v", err)
	}
	r := &racer{done: make(chan struct{})}
	go func() {
		defer close(r.done)
		defer relay.end()
		select {
		case <-relay.held:
		case <-time.After(30 * time.Second):
			r.err = fmt.Errorf("the run sent nothing on %s within 30 s", relay.trigger)
			return
		}
		if r.answer, r.err = answerTo(replies, relay.reply); r.err != nil {
			return
		}
		if r.err = makeBucket(js); r.err != nil {
			return
		}
		r.made, r.err = awaitStream(js, stream)
	}()
	return r
}

// answerTo is the payload of the first message on replies whose subject is reply.
func answerTo(replies *natsgo.Subscription, reply string) (string, error) {
	deadline := time.Now().Add(10 * time.Second)
	for {
		msg, err := replies.NextMsg(time.Until(deadline))
		if err != nil {
			return "", fmt.Errorf("no answer to %s: %w", reply, err)
		}
		if msg.Subject == reply {
			return string(msg.Data), nil
		}
	}
}

// awaitStream reads stream until the hub answers for it. It runs on the racer's goroutine, which
// may not end the test, so it waits through testwait.InHelper: that gives up where every wait of the
// test binary does and returns the give-up as its error, with the last read's.
func awaitStream(js natsgo.JetStreamContext, stream string) (*natsgo.StreamInfo, error) {
	var info *natsgo.StreamInfo
	var err error
	if gaveUp := testwait.InHelper("awaitStream", "the hub's answer for "+stream, func() bool {
		info, err = js.StreamInfo(stream)
		return err == nil
	}); gaveUp != nil {
		return nil, fmt.Errorf("%w; the last read: %v", gaveUp, err)
	}
	return info, nil
}

// resentRequest is the line the bus logs each time it sends a stream request again because the
// server left the send before it unanswered (sentAgain, internal/bus/start_wait.go), naming the
// request "<stream> <request>". A lookup or a handle open waits 630 ms for its answer before it
// is read again (firstReadLimit), so a hub slow under load, or a holdingRelay holding the run,
// receives that read more often than the run made it. Were the line renamed, no resend would be
// counted and distinctSends would compare as strictly as a bare count: never more leniently.
const resentRequest = "envoy nats stream request unanswered; sending it again"

// resentAs is the request of streamRequests.take that each request the bus names in
// resentRequest sends: a lookup, a stream read and a handle open are each one STREAM.INFO, and a
// create one STREAM.CREATE after the account $JS.API.INFO, which take does not see.
var resentAs = map[string]string{"STREAM.INFO": "INFO", "handle open": "INFO", "create": "CREATE", "STREAM.CREATE": "CREATE"}

// recordResends records the default logger until t ends, for distinctSends.
func recordResends(t *testing.T) *logtest.Recorder {
	t.Helper()
	recorder := &logtest.Recorder{}
	logtest.SetDefault(t, recorder)
	return recorder
}

// distinctSends is requests, as streamRequests.take returns them, with each send the bus logged as
// sent again (resentRequest) taken out. The run makes one request at a time, so a resend reaches
// the hub right after the send it repeats, and is taken out there. A logged resend of a request
// this cannot name, or one the hub did not receive after a send of the same request, fails t, so
// a resend it misreads is never counted as one it can read.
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
				// take leaves the notification stream's requests out, and so does this.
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

// create runs as a listener's NATS user: here one holding exactly the grant the hub renders for the
// in-cluster gke listener (core.ListenerHostPermissions), which receives its replies on nats.go's
// default _INBOX. prefix, create's default. It makes the missing session bucket with the stream
// configuration a create as the hub's credential-less user makes on a server of its own, sends the
// bucket's stream its reads and one create and no update or delete, opens no hold (noHold), and
// writes nothing on standard error: no line naming an operator, a user or break-glass, which an
// earlier create logged. With the seed in a file (NATS_NKEY_SEED_FILE) it makes another bucket
// alike.
func TestCreateMakesAMissingBucketAsAListenersUser(t *testing.T) {
	t.Setenv(bus.ReplicasEnvVar, "")
	stream := "KV_" + bus.SessionBucket
	// The stream a create makes as the credential-less user, on a server of its own, before the
	// listener user's seed is set.
	referenceURI, referenceJS := server(t)
	if code, stdout, stderr := runCreate(t, "create", "--nats", referenceURI, "--bucket", bus.SessionBucket); code != 0 {
		t.Fatalf("the credential-less create = %d\n%s%s", code, stdout, stderr)
	}
	reference := streamOf(t, referenceJS, bus.SessionBucket)

	hub, uri, seed := listenerUserServer(t)
	t.Setenv("NATS_NKEY_SEED", seed)
	watcher, js := jetStream(t, uri)
	requests := watchStreamRequests(t, hub, watcher)
	resends := recordResends(t)
	code, stdout, stderr := runCreate(t, "create", "--bucket", bus.SessionBucket, "--nats", uri)
	if want := "created " + bus.SessionBucket + " (1 copies)" + uncertainCreateSuffix; code != 0 || stdout != want || stderr != "" {
		t.Fatalf("create as a listener's user = %d, want 0, %q and nothing on standard error\nstdout: %s\nstderr: %s", code, want, stdout, stderr)
	}
	// The run's read, the create's own lookup (bus.CreateMissingCopiedBucket), the create, the
	// lookup after it, which waits for the member to apply the create, and the handle open, each
	// counted once however often the bus sent it (distinctSends).
	if got, want := distinctSends(t, requests.take(t), resends), []string{"INFO." + stream, "INFO." + stream, "CREATE." + stream, "INFO." + stream, "INFO." + stream}; !slices.Equal(got, want) {
		t.Fatalf("create as a listener's user sent %v to the bucket's stream, want %v", got, want)
	}
	if made := streamOf(t, js, bus.SessionBucket); !reflect.DeepEqual(made.Config, reference.Config) {
		t.Fatalf("create as a listener's user made %+v\nthe credential-less create makes %+v", made.Config, reference.Config)
	}

	t.Run("NATS_NKEY_SEED_FILE", func(t *testing.T) {
		seedFile := filepath.Join(t.TempDir(), "listener.seed")
		if err := os.WriteFile(seedFile, []byte(seed+"\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		fixtureenv.Unset(t, bus.NkeySeedEnvVar)
		t.Setenv("NATS_NKEY_SEED_FILE", seedFile)
		code, stdout, stderr := runCreate(t, "create", "--bucket", bus.InterestBucket, "--nats", uri)
		if want := "created " + bus.InterestBucket + " (1 copies)" + uncertainCreateSuffix; code != 0 || stdout != want || stderr != "" {
			t.Fatalf("create with NATS_NKEY_SEED_FILE = %d, want 0, %q and nothing on standard error\nstdout: %s\nstderr: %s", code, want, stdout, stderr)
		}
	})
}

// On a hub with another client connected (a running listener), create takes no writer proof and
// opens no hold, makes each missing bucket, leaves each one there as it is, and exits 0.
func TestCreateMakesAMissingBucketWithAnotherClientConnected(t *testing.T) {
	t.Setenv(bus.ReplicasEnvVar, "")
	_, uri, seed := listenerUserServer(t)
	listener, err := testnats.ConnectSeed(t, uri, seed, natsgo.Name("envoy-listener"))
	if err != nil {
		t.Fatalf("connect the listener: %v", err)
	}
	t.Cleanup(listener.Close)
	_, js := jetStream(t, uri)
	makeBuckets(t, js, bus.InterestBucket)
	t.Setenv("NATS_NKEY_SEED", seed)

	code, stdout, stderr := runCreate(t, "create", "--bucket", bus.InterestBucket, "--bucket", bus.SessionBucket, "--nats", uri)
	want := bus.InterestBucket + " present at 1 copies with its own configuration: left as it is\n" +
		"created " + bus.SessionBucket + " (1 copies)" + uncertainCreateSuffix
	if code != 0 || stdout != want || stderr != "" {
		t.Fatalf("create with another client connected = %d, want 0 and\n%s\nstdout: %s\nstderr: %s", code, want, stdout, stderr)
	}
	streamOf(t, js, bus.SessionBucket)
}

// create changes no bucket that is there. With the session bucket there at one copy, holding a key,
// a create as a listener's user at one copy says it is present and exits 0; one at three copies,
// with a missing bucket named beside it, is refused naming the copies and creates neither; and one
// at one copy with the missing bucket beside it makes the missing one alone. Each sends the session
// bucket's stream one read and nothing else, and leaves it as it was: the same stream,
// configuration, messages and key.
func TestCreateLeavesABucketThatIsThereAsItIs(t *testing.T) {
	t.Setenv(bus.ReplicasEnvVar, "")
	hub, uri, seed := listenerUserServer(t)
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
	before := streamOf(t, js, bus.SessionBucket)
	t.Setenv("NATS_NKEY_SEED", seed)
	requests := watchStreamRequests(t, hub, watcher)
	present := bus.SessionBucket + " present at 1 copies with its own configuration: left as it is\n"

	for _, c := range []struct {
		name    string
		args    []string
		code    int
		says    string
		created bool
		sent    []string
	}{
		{"create of the bucket there at its copies", []string{"create", "--bucket", bus.SessionBucket},
			0, present, false, []string{"INFO." + stream}},
		{"create at other copies, a missing bucket beside it", []string{"create", "--replicas", "3", "--bucket", bus.RoleClaimBucket, "--bucket", bus.SessionBucket},
			1, "differs: " + stream + ": replicas 1, want 3", false, []string{"INFO." + missing, "INFO." + stream}},
		{"create of a missing bucket beside it", []string{"create", "--bucket", bus.RoleClaimBucket, "--bucket", bus.SessionBucket},
			0, present + "created " + bus.RoleClaimBucket + " (1 copies)" + uncertainCreateSuffix, true,
			[]string{"INFO." + missing, "INFO." + stream, "INFO." + missing, "CREATE." + missing, "INFO." + missing, "INFO." + missing}},
	} {
		t.Run(c.name, func(t *testing.T) {
			requests.take(t) // the test's own reads of the streams, after the run before
			resends := recordResends(t)
			code, stdout, stderr := runCreate(t, append(c.args, "--nats", uri)...)
			if code != c.code || !strings.Contains(stdout+stderr, c.says) || strings.Contains(stdout, "created") != c.created {
				t.Fatalf("%v = %d, want %d saying %q (created=%t)\n%s%s", c.args, code, c.code, c.says, c.created, stdout, stderr)
			}
			if got := distinctSends(t, requests.take(t), resends); !slices.Equal(got, c.sent) {
				t.Fatalf("%v sent %v to the buckets' streams, want %v", c.args, got, c.sent)
			}
			after, err := js.StreamInfo(stream)
			if err != nil || !after.Created.Equal(before.Created) || !reflect.DeepEqual(after.Config, before.Config) ||
				after.State.Msgs != before.State.Msgs || after.State.LastSeq != before.State.LastSeq {
				t.Fatalf("%s after the run: %v, %+v; want it as it was, %+v", stream, err, after, before)
			}
			if entry, err := kv.Get("session-1"); err != nil || string(entry.Value()) != "held" {
				t.Fatalf("the key after the run: %v, %v", entry, err)
			}
			_, missingErr := js.StreamInfo(missing)
			if c.created && missingErr != nil {
				t.Fatalf("the run did not make %s: %v", missing, missingErr)
			}
			if !c.created && !errors.Is(missingErr, natsgo.ErrStreamNotFound) {
				t.Fatalf("the run made %s: %v", missing, missingErr)
			}
		})
	}
}

// createConnected reports whether server took a connection of a create since it started, open or
// closed: one named connectionName (bus.WithName).
func createConnected(t *testing.T, server *testnats.Server) bool {
	t.Helper()
	return slices.ContainsFunc(server.Connections(t), func(c *natsserver.ConnInfo) bool { return c.Name == connectionName })
}

// create refuses a platform token before it connects (createCommand): with NATS_SERVICE_TOKEN_FILE
// or NATS_SERVICE_GOOGLE_AUDIENCE set (the variables through which bus.WithEnvironment takes one) it
// exits 1 naming the variable, and with a --nats URL whose user info names a service's user,
// service or stepdown, beside a password (which nats.go sends in its CONNECT, and the auth service
// reads as that user and its token) it exits 1 saying so, naming the hub without the user info and
// printing no part of the password; either way the hub takes no connection of the run, and no
// bucket is made. The hub admits the token as user service and as user stepdown with every
// subject, as a hub beside the auth service admits the operator's token under the held grant, which
// holds the copied buckets' create; the Google identity token comes from the test's own metadata
// server, which mints the same token. The controls are the same run with neither variable set and
// no user info, which connects as the hub's credential-less user and creates the bucket, and a run
// whose URL's user info names a user of the hub's that is no service's, which connects as that user
// and creates another bucket, printing no part of its password.
func TestCreateRefusesAPlatformToken(t *testing.T) {
	t.Setenv(bus.ReplicasEnvVar, "")
	fixtureenv.Unset(t, "NATS_NKEY_SEED_FILE", bus.NkeySeedEnvVar, bus.ServiceTokenFileEnvVar, bus.ServiceGoogleAudienceEnvVar)
	const token = "createplatformtoken"
	const operatorUser = "example-operator"
	// The user's secret is made at run time: the hub configuration below and the URL read the same.
	operatorSecret := strings.Repeat("o", 24)
	tokenFile := filepath.Join(t.TempDir(), "token")
	if err := os.WriteFile(tokenFile, []byte(token+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	metadata := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Metadata-Flavor", "Google")
		if r.URL.Path != "/computeMetadata/v1/instance/service-accounts/default/identity" {
			http.NotFound(w, r)
			return
		}
		_, _ = io.WriteString(w, token)
	}))
	t.Cleanup(metadata.Close)
	t.Setenv(googleidentity.MetadataHostVar, strings.TrimPrefix(metadata.URL, "http://"))
	_, watcher := testnats.User(t)
	config := fmt.Sprintf("jetstream {}\nauthorization {\n  users = [\n    { user: %q, password: %q },\n    { user: %q, password: %q },\n    { user: %q, password: %q },\n    { nkey: %q }\n  ]\n}\nno_auth_user: %q\n",
		natscred.ServiceUser, token, natscred.StepDownUser, token, operatorUser, operatorSecret, watcher, watcher)
	server, uri := testnats.StartConfig(t, config, []string{"-js"}, true)
	_, js := jetStream(t, uri)
	stream := "KV_" + bus.SessionBucket
	args := []string{"create", "--bucket", bus.SessionBucket, "--nats", uri}
	withUser := func(user, password string) string {
		parsed, err := url.Parse(uri)
		if err != nil {
			t.Fatal(err)
		}
		parsed.User = url.UserPassword(user, password)
		return parsed.String()
	}

	for _, c := range []struct{ variable, value string }{
		{bus.ServiceTokenFileEnvVar, tokenFile},
		{bus.ServiceGoogleAudienceEnvVar, "envoy-nats"},
	} {
		t.Run(c.variable, func(t *testing.T) {
			t.Setenv(c.variable, c.value)
			code, stdout, stderr := runCreate(t, args...)
			if want := "envoy-infra buckets create: refused: the environment sets " + c.variable + ", through which the run would present a platform token"; code != 1 || !strings.Contains(stderr, want) {
				t.Fatalf("create with %s set = %d, want 1 and %q\n%s%s", c.variable, code, want, stdout, stderr)
			}
			if createConnected(t, server) {
				t.Fatalf("create with %s set connected to the hub\n%s%s", c.variable, stdout, stderr)
			}
			if _, err := js.StreamInfo(stream); !errors.Is(err, natsgo.ErrStreamNotFound) {
				t.Fatalf("create with %s set made %s: %v", c.variable, stream, err)
			}
		})
	}

	for _, user := range []string{natscred.ServiceUser, natscred.StepDownUser} {
		t.Run("a --nats URL whose user info names user "+user, func(t *testing.T) {
			code, stdout, stderr := runCreate(t, "create", "--bucket", bus.SessionBucket, "--nats", withUser(user, token))
			if want := "envoy-infra buckets create: refused: the user info of --nats " + uri + " names a service user, through which the run would present a platform token"; code != 1 || !strings.Contains(stderr, want) {
				t.Fatalf("create with user info %s:<token> = %d, want 1 and %q\n%s%s", user, code, want, stdout, stderr)
			}
			if strings.Contains(stdout+stderr, token) {
				t.Fatalf("create with user info %s:<token> printed the password\n%s%s", user, stdout, stderr)
			}
			if createConnected(t, server) {
				t.Fatalf("create with user info %s:<token> connected to the hub\n%s%s", user, stdout, stderr)
			}
			if _, err := js.StreamInfo(stream); !errors.Is(err, natsgo.ErrStreamNotFound) {
				t.Fatalf("create with user info %s:<token> made %s: %v", user, stream, err)
			}
		})
	}

	code, stdout, stderr := runCreate(t, args...)
	if want := "created " + bus.SessionBucket + " (1 copies)" + uncertainCreateSuffix; code != 0 || stdout != want || stderr != "" || !createConnected(t, server) {
		t.Fatalf("control: create with neither variable set and no user info = %d, want 0, %q, nothing on standard error and a connection of the run\nstdout: %s\nstderr: %s", code, want, stdout, stderr)
	}

	code, stdout, stderr = runCreate(t, "create", "--bucket", bus.InterestBucket, "--nats", withUser(operatorUser, operatorSecret))
	if want := "created " + bus.InterestBucket + " (1 copies)" + uncertainCreateSuffix; code != 0 || stdout != want {
		t.Fatalf("control: create with user info naming %s, no service's user = %d, want 0 and %q\nstdout: %s\nstderr: %s", operatorUser, code, want, stdout, stderr)
	}
	if strings.Contains(stdout+stderr, operatorSecret) {
		t.Fatalf("control: create with user info naming %s printed the password\n%s%s", operatorUser, stdout, stderr)
	}
}

// A bucket another client makes after a create's read is left as it is: the run reads it again and
// applies create's rule to it, rather than raising, updating or deleting it. The other client is a
// racer (race): the run reaches a three-member hub through a relay that holds it after its first
// request on the trigger (holdingRelay), and in that hold the racer makes the bucket, then lets the
// run go on.
//
//   - At the run's read of the session bucket, which the hub answers "stream not found", the racer
//     makes the bucket at one copy where the run asks for three. The create's own lookup finds it,
//     the run reads it again, and is refused naming the copies, having sent the bucket's stream its
//     three reads alone.
//   - Between the create's lookup and its create - at the account info the create asks for first,
//     as nats.go does (bus, addBucketStream) - the racer makes the role-claim bucket with the
//     discard policy and direct get of a KV made before nats-server 2.7.2 and 2.9. The hub answers
//     the create "stream name already in use"; the create neither reads nor updates the stream
//     after that answer (bus, createOnly), so no metadata of the hub's keeps an update unsent
//     (bus, TestCreateMissingCopiedBucketUpdatesNoStreamItsCreateFindsInUse); the run reads it
//     again and is refused naming both.
//   - At the run's read of the known-session bucket, the racer makes it at the three copies the run
//     asks for, with its own configuration. The create's own lookup finds it, the run reads it again
//     and says it is present, exit 0.
//
// Each case runs as two users, each on create's default _INBOX. prefix: the gke listener's user,
// by its seed, and the hub's unrestricted watcher user, with no credential. Neither sends a
// STREAM.UPDATE or anything else but reads and the one create.
//
// Each request is counted once however often the bus sent it (distinctSends): the hold keeps the
// run's next request from the hub for as long as the racer takes, and a lookup held past its read
// limit, 630 ms, is sent again by design, which a loaded machine reaches.
func TestCreateLeavesABucketMadeAfterItsReadAsItIs(t *testing.T) {
	config, seed := listenerUsers(t)
	cluster := testnats.StartClusterConfig(t, 3, config)
	uri := cluster.Servers[0].URL()
	t.Setenv("NATS_NKEY_SEED", seed)
	t.Setenv(bus.ReplicasEnvVar, "3")
	watcher, js := jetStream(t, uri)
	requests := watchStreamRequests(t, cluster.Servers[0], watcher)
	for _, c := range []struct {
		name, bucket, trigger string
		makeBucket            func(natsgo.JetStreamContext) error
		answered              string // what the hub answered the run's request on trigger
		code                  int
		says                  []string
		sent                  []string // the run's requests of the bucket's stream, by verb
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
			// The run's read, the create's lookup, the create, and the run's read again: no read of
			// the stream after the create's "already in use", and no update.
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
		for _, user := range []string{"the listener's user", "no credential"} {
			t.Run(c.name+", "+user, func(t *testing.T) {
				if user == "no credential" {
					// No seed: the run connects as the hub's no_auth_user, the watcher.
					fixtureenv.Unset(t, "NATS_NKEY_SEED")
				}
				stream := "KV_" + c.bucket
				t.Cleanup(func() {
					if err := js.DeleteStream(stream); err != nil && !errors.Is(err, natsgo.ErrStreamNotFound) {
						t.Errorf("delete %s for the next run: %v", stream, err)
					}
				})
				requests.take(t)
				resends := recordResends(t)
				relay := startHoldingRelay(t, uri, c.trigger)
				r := race(t, uri, relay, stream, c.makeBucket)
				code, stdout, stderr := runCreate(t, "create", "--bucket", c.bucket, "--nats", relay.url)
				<-r.done
				if r.err != nil || !strings.Contains(r.answer, c.answered) {
					t.Fatalf("the racer: %v; the hub answered the run's request %q, want %q", r.err, r.answer, c.answered)
				}
				// The run's requests are taken before the read below, which is the test's own.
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
