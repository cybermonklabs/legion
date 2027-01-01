package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/bus/bustest"
	"github.com/sjawhar/envoy/internal/cmdtest"
	"github.com/sjawhar/envoy/internal/id"
	"github.com/sjawhar/envoy/internal/logging"
	"github.com/sjawhar/envoy/internal/session"
	"github.com/sjawhar/envoy/internal/store"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire"
	"github.com/sjawhar/envoy/topology"
)

func lastSeenStreamAge(t *testing.T, conn *natsgo.Conn) time.Duration {
	t.Helper()
	js, err := conn.JetStream()
	if err != nil {
		t.Fatalf("jetstream: %v", err)
	}
	info, err := js.StreamInfo("KV_" + bus.LastSeenBucket)
	if err != nil {
		t.Fatalf("read the last-seen bucket's stream: %v", err)
	}
	return info.Config.MaxAge
}

func lastSeenTopologyRow(t *testing.T) natsgo.KeyValueConfig {
	t.Helper()
	for _, store := range topology.Declared() {
		if store.Bucket != nil && store.Bucket.Bucket == bus.LastSeenBucket {
			return *store.Bucket
		}
	}
	t.Fatalf("the topology table has no row for the %s bucket, so nothing makes the bucket that every listener opens", bus.LastSeenBucket)
	return natsgo.KeyValueConfig{}
}

func makeLastSeenBucket(t *testing.T, uri string, age time.Duration) {
	t.Helper()
	conn := testnats.Connect(t, uri)
	defer conn.Close()
	js, err := conn.JetStream()
	if err != nil {
		t.Fatalf("jetstream as the maker of the %s bucket: %v", bus.LastSeenBucket, err)
	}
	config := lastSeenTopologyRow(t)
	config.TTL, config.Replicas = age, 1
	if _, err := bus.EnsureKeyValue(t.Context(), conn, js, &config); err != nil {
		t.Fatalf("make the %s bucket from its topology row at a %s age, as the topology Job does: %v", bus.LastSeenBucket, age, err)
	}
}

// The topology Job makes the last-seen bucket from its row (topology.Declared) at the age its records
// need at the default session settings (lastSeenMaxAge), 4 h 15 min.
func TestTheTopologyRowMakesTheLastSeenBucketAtTheAgeItsRecordsNeed(t *testing.T) {
	t.Parallel()
	if row := lastSeenTopologyRow(t); row.TTL != lastSeenMaxAge {
		t.Fatalf("the topology row makes the %s bucket at a %s age, want %s (lastSeenMaxAge)", bus.LastSeenBucket, row.TTL, lastSeenMaxAge)
	}
}

// The last-seen bucket is envoy_last_seen, which the topology Job makes, here with one copy on a
// single server, file storage, one value per key and the MaxAge its records need at the default
// session settings, 4 h 15 min (lastSeenMaxAge). The listener's open (openLastSeen) makes no
// bucket: on a server that holds none it fails with the server's "bucket not found", naming the
// bucket, and leaves none behind, so the open's loop keeps last-seen times in process and tries
// again (startLastSeenBucket). On the bucket its maker made it opens a handle on that bucket,
// changes none of its settings and logs nothing.
func TestOpeningTheLastSeenBucketMakesNoneAndOpensTheOneItsMakerMade(t *testing.T) {
	t.Parallel()
	uri := testnats.URL(t)
	conn := testnats.Connect(t, uri)
	t.Cleanup(conn.Close)
	js, err := conn.JetStream()
	if err != nil {
		t.Fatalf("jetstream: %v", err)
	}
	logs := &cmdtest.LockedBuffer{}
	logger := logging.NewWithWriter(leaseTestMachine, logs)
	if _, err := openLastSeen(t.Context(), conn, lastSeenMaxAge, logger); err == nil || !bus.BucketMissing(err) || !strings.Contains(err.Error(), bus.LastSeenBucket) {
		t.Fatalf("open on a server with no last-seen bucket: %v, want the server's bucket not found, naming %s", err, bus.LastSeenBucket)
	}
	if _, err := js.StreamInfo("KV_" + bus.LastSeenBucket); !errors.Is(err, natsgo.ErrStreamNotFound) {
		t.Fatalf("KV_%s after the open found no bucket: %v, want none: the listener makes no last-seen bucket", bus.LastSeenBucket, err)
	}

	if want := 4*time.Hour + 15*time.Minute; lastSeenMaxAge != want {
		t.Fatalf("lastSeenMaxAge is %s, want %s, the age the topology Job makes the bucket at", lastSeenMaxAge, want)
	}
	makeLastSeenBucket(t, uri, lastSeenMaxAge)
	kv, err := openLastSeen(t.Context(), conn, lastSeenMaxAge, logger)
	if err != nil {
		t.Fatalf("open the last-seen bucket its maker made: %v", err)
	}
	status, err := kv.Status()
	if err != nil {
		t.Fatalf("read the bucket's status: %v", err)
	}
	bucket, ok := status.(*natsgo.KeyValueBucketStatus)
	if !ok {
		t.Fatalf("status is %T", status)
	}
	config := bucket.StreamInfo().Config
	if bucket.Bucket() != "envoy_last_seen" || bus.LastSeenBucket != "envoy_last_seen" {
		t.Fatalf("bucket %q, constant %q, want envoy_last_seen", bucket.Bucket(), bus.LastSeenBucket)
	}
	if config.Replicas != 1 || config.Storage != natsgo.FileStorage || config.MaxAge != lastSeenMaxAge || bucket.History() != 1 {
		t.Fatalf("replicas %d, storage %v, max age %s, history %d after the open; want its maker's 1, file, %s, 1",
			config.Replicas, config.Storage, config.MaxAge, bucket.History(), lastSeenMaxAge)
	}
	if text := logs.String(); text != "" {
		t.Fatalf("the opens logged, want nothing from a missing bucket's open or a bucket at the age it needs:\n%s", text)
	}
}

// The age the topology Job makes the last-seen bucket at (lastSeenMaxAge) is at least the whole
// window a default session registry reports a lapsed session's last_seen for past its last
// registration write, the span seenUntil adds (session.SessionRegistry.LastSeenWindow: the session
// TTL and its last-seen retention), plus the interest reaper's allowance
// (store.InterestReapAllowance of store.InterestReapGrace), and so at least the session TTL plus
// that allowance. The open under that registry asks for that window (lastSeenAge), so on a bucket
// made at that age it logs no short age (lastSeenShortAgeLine), and no pod's answer outlives the
// `seen.` record it is read from.
func TestTheLastSeenBucketOutlivesTheLastSeenWindow(t *testing.T) {
	t.Parallel()
	uri := testnats.URL(t)
	conn := testnats.Connect(t, uri)
	t.Cleanup(conn.Close)
	sessions, err := session.OpenSessionRegistry(t.Context(), bustest.Fixture(conn), session.WithSessionReplicas(1))
	if err != nil {
		t.Fatalf("open the session registry: %v", err)
	}
	t.Cleanup(sessions.StopWatch)
	allowance := store.InterestReapAllowance(store.InterestReapGrace)
	window := sessions.LastSeenWindow() + allowance
	if lastSeenMaxAge < window {
		t.Fatalf("the last-seen bucket's age is %s, want at least the session's last-seen window (the TTL and its last-seen retention) plus the interest reaper's allowance, %s", lastSeenMaxAge, window)
	}
	makeLastSeenBucket(t, uri, lastSeenMaxAge)
	logs := &cmdtest.LockedBuffer{}
	if _, err := openLastSeen(t.Context(), conn, lastSeenAge(sessions.LastSeenWindow()), logging.NewWithWriter(leaseTestMachine, logs)); err != nil {
		t.Fatalf("open the last-seen bucket: %v", err)
	}
	if warned := linesIn(logs.String(), lastSeenShortAgeLine, nil); len(warned) != 0 {
		t.Fatalf("the open under the default registry warned %v of a bucket made at %s, want no short age", warned, lastSeenMaxAge)
	}
	if got := lastSeenStreamAge(t, conn); got < window {
		t.Fatalf("the last-seen bucket keeps a record for %s, want at least %s", got, window)
	}
}

// A longer session TTL reaches the last-seen bucket's open. The session registry opened under a
// longer ENVOY_SESSION_MAX_AGE (session.WithSessionMaxAge) runs with that TTL, and each try of the
// bucket's open asks for the registry's last-seen window and the interest reaper's allowance at
// that try (lastSeenAge, startLastSeenBucket). No listener changes the bucket's age: a bucket the
// topology Job made at the default age (lastSeenMaxAge) opens, the open logs lastSeenShortAgeLine
// at WARN, naming the bucket, the age it keeps (max_age) and the age the registry needs (needed),
// and the bucket keeps the age its maker set. A bucket made at the longer age opens with no WARN.
func TestALongerSessionTTLWarnsOfALastSeenBucketMadeAtTheDefaultAge(t *testing.T) {
	t.Parallel()
	const configured = 6 * time.Hour
	open := func(t *testing.T, made func(needed time.Duration) time.Duration) (needed time.Duration, logs string, client *bus.Client) {
		t.Helper()
		uri := testnats.URL(t)
		client, err := bus.Connect([]string{uri}, bus.WithName("last-seen-longer-ttl"))
		if err != nil {
			t.Fatalf("connect: %v", err)
		}
		t.Cleanup(client.Close)
		sessions, err := session.OpenSessionRegistry(t.Context(), bustest.Fixture(client.Conn), session.WithSessionReplicas(1), session.WithSessionMaxAge(configured))
		if err != nil {
			t.Fatalf("open the session registry at a %s maximum age: %v", configured, err)
		}
		t.Cleanup(sessions.StopWatch)
		if ttl := sessions.TTL(); ttl != configured {
			t.Fatalf("the session registry runs with a %s TTL, want the configured %s", ttl, configured)
		}
		needed = lastSeenAge(sessions.LastSeenWindow())
		if want := sessions.LastSeenWindow() + store.InterestReapAllowance(store.InterestReapGrace); needed != want || want <= lastSeenMaxAge {
			t.Fatalf("the last-seen bucket's age under a %s session TTL is %s, want %s, the registry's last-seen window and the interest reaper's allowance, longer than the default %s",
				configured, needed, want, lastSeenMaxAge)
		}
		makeLastSeenBucket(t, uri, made(needed))
		written := &cmdtest.LockedBuffer{}
		tried := startLastSeenBucket(t.Context(), client, 1, sessions, logging.NewWithWriter(leaseTestMachine, written))
		testwait.Receive(t, "the last-seen bucket's first try to end", tried)
		if opened := linesIn(written.String(), lastSeenOpenedLine, map[string]any{"bucket": bus.LastSeenBucket}); len(opened) != 1 {
			t.Fatalf("the first try logged %v, want the bucket opened once:\n%s", opened, written.String())
		}
		return needed, written.String(), client
	}

	t.Run("a bucket made at the default age warns and keeps its age", func(t *testing.T) {
		t.Parallel()
		needed, logs, client := open(t, func(time.Duration) time.Duration { return lastSeenMaxAge })
		warned := linesIn(logs, lastSeenShortAgeLine, map[string]any{"level": "WARN", "bucket": bus.LastSeenBucket})
		if len(warned) != 1 || warned[0]["max_age"] != lastSeenMaxAge.String() || warned[0]["needed"] != needed.String() {
			t.Fatalf("the open logged %v, want one WARN %q with max_age %s and needed %s:\n%s", warned, lastSeenShortAgeLine, lastSeenMaxAge, needed, logs)
		}
		if got := lastSeenStreamAge(t, client.Conn); got != lastSeenMaxAge {
			t.Fatalf("the bucket keeps a record for %s after the open, want the %s its maker set: the listener changes no age", got, lastSeenMaxAge)
		}
	})
	t.Run("a bucket made at the longer age opens with no WARN", func(t *testing.T) {
		t.Parallel()
		needed, logs, client := open(t, func(needed time.Duration) time.Duration { return needed })
		if warned := linesIn(logs, lastSeenShortAgeLine, nil); len(warned) != 0 {
			t.Fatalf("the open of a bucket made at the %s it needs warned %v, want nothing", needed, warned)
		}
		if got := lastSeenStreamAge(t, client.Conn); got != needed {
			t.Fatalf("the bucket keeps a record for %s after the open, want the %s its maker set", got, needed)
		}
	})
}

// A last-seen bucket its maker made with a shorter MaxAge than the open asks for opens all the
// same and is used at the age it has: the open logs lastSeenShortAgeLine at WARN, naming the
// bucket, the age it keeps (max_age) and the age the listener needs (needed), and changes nothing
// of it, since the topology Job alone sets its age; a record written through the handle reads back.
// One that keeps its records longer, or for good, opens with no WARN and is left as it is.
func TestOpeningALastSeenBucketWithAShorterMaxAgeWarnsAndKeepsItsAge(t *testing.T) {
	t.Parallel()
	const shorter = 20 * time.Minute
	uri := testnats.URL(t)
	conn := testnats.Connect(t, uri)
	t.Cleanup(conn.Close)
	js, err := conn.JetStream()
	if err != nil {
		t.Fatalf("jetstream: %v", err)
	}
	makeLastSeenBucket(t, uri, shorter)
	logs := &cmdtest.LockedBuffer{}
	logger := logging.NewWithWriter(leaseTestMachine, logs)
	kv, err := openLastSeen(t.Context(), conn, lastSeenMaxAge, logger)
	if err != nil {
		t.Fatalf("open the bucket made at %s: %v", shorter, err)
	}
	warned := func() []map[string]any {
		return linesIn(logs.String(), lastSeenShortAgeLine, map[string]any{"level": "WARN", "bucket": bus.LastSeenBucket})
	}
	if got := warned(); len(got) != 1 || got[0]["max_age"] != shorter.String() || got[0]["needed"] != lastSeenMaxAge.String() {
		t.Fatalf("the open logged %v, want one WARN %q with max_age %s and needed %s:\n%s", got, lastSeenShortAgeLine, shorter, lastSeenMaxAge, logs.String())
	}
	if got := lastSeenStreamAge(t, conn); got != shorter {
		t.Fatalf("the bucket keeps a record for %s after the open, want the %s its maker set: the listener changes no age", got, shorter)
	}
	key := bus.LastSeenKey("ses_last_seen_short_aged")
	const value = `{"at":1763500000000}`
	if _, err := kv.Put(key, []byte(value)); err != nil {
		t.Fatalf("record %s through the handle of the short-aged bucket: %v", key, err)
	}
	if entry, err := kv.Get(key); err != nil || string(entry.Value()) != value {
		t.Fatalf("read %s back through the handle as %v (%v), want %s", key, entry, err, value)
	}
	for _, kept := range []time.Duration{24 * time.Hour, 0} {
		info, err := js.StreamInfo("KV_" + bus.LastSeenBucket)
		if err != nil {
			t.Fatalf("read the bucket's stream: %v", err)
		}
		set := info.Config
		set.MaxAge = kept
		if _, err := js.UpdateStream(&set); err != nil {
			t.Fatalf("set the bucket's age to %s as an operator would: %v", kept, err)
		}
		if _, err := openLastSeen(t.Context(), conn, lastSeenMaxAge, logger); err != nil {
			t.Fatalf("open the bucket an operator set to %s: %v", kept, err)
		}
		if got := lastSeenStreamAge(t, conn); got != kept {
			t.Fatalf("the bucket an operator set to keep a record for %s keeps it for %s after the open, want it left as it was", kept, got)
		}
	}
	if got := warned(); len(got) != 1 {
		t.Fatalf("the opens logged %v, want the one WARN of the shorter age and none for a longer or unlimited one", got)
	}
}

func withoutBuckets(grant testnats.Grant, buckets ...string) testnats.Grant {
	grant.Publish.Allow = slices.DeleteFunc(slices.Clone(grant.Publish.Allow), func(subject string) bool {
		return slices.ContainsFunc(buckets, func(bucket string) bool { return bucketSubject(subject, bucket) })
	})
	return grant
}

type lastSeenRow struct {
	listener  *listenerProcess
	js        natsgo.JetStreamContext
	machineID string
	made      bool
}

func (r lastSeenRow) requireServing(t *testing.T, while string) {
	t.Helper()
	select {
	case <-r.listener.Exited:
		output := r.listener.Output.String()
		t.Fatalf("the listener exited while %s, with %s; its last line was %q:\n%s", while, r.listener.Cmd.ProcessState, lastOutputLine(output), output)
	default:
	}
	if status, body := callListener(t, r.listener.port, http.MethodGet, "/healthz", ""); status != http.StatusOK || !strings.Contains(body, `"status":"healthy"`) {
		t.Fatalf("/healthz while %s = %d %s, want 200 healthy:\n%s", while, status, body, r.listener.Output.String())
	}
}

func (r lastSeenRow) awaitTries(t *testing.T, line string, where map[string]any, want, while string, waits ...string) []map[string]any {
	t.Helper()
	tries := func() []map[string]any { return linesIn(r.listener.Output.String(), line, where) }
	testwait.WithinPolling(t, 30*time.Second, 200*time.Millisecond, fmt.Sprintf("the listener to log %q %v %d times while %s", line, where, len(waits), while), func() bool {
		r.requireServing(t, while)
		return len(tries()) >= len(waits)
	})
	found := tries()
	for index, wait := range waits {
		if text, _ := found[index]["error"].(string); found[index]["retry_in"] != wait || !strings.Contains(text, want) {
			t.Fatalf("try %d of the last-seen bucket logged %v, want retry_in %s and the server's %q", index+1, found[index], wait, want)
		}
	}
	return found
}

func (r lastSeenRow) register(t *testing.T, sessionID string) int64 {
	t.Helper()
	registerThroughListener(t, r.listener, listenerwire.SubscribeRequest{
		SessionID: sessionID, Topics: []string{}, Title: sessionID, Dir: "/test/" + sessionID,
		SelfSubscribed: true, Host: r.machineID,
		Delivery: &listenerwire.SubscribeDelivery{Consumer: true, Epoch: "last-seen-" + id.New()},
	})
	status, body := callListener(t, r.listener.port, http.MethodGet, "/v1/registry/"+sessionID, "")
	var info listenerwire.SessionInfo
	if err := json.Unmarshal([]byte(body), &info); status != http.StatusOK || err != nil || info.LastSeen == 0 {
		t.Fatalf("GET /v1/registry/%s after its registration = %d %s (%v), want 200 with a last_seen", sessionID, status, body, err)
	}
	return info.LastSeen
}

func (r lastSeenRow) requireLastSeenKeptInProcess(t *testing.T, sessionID string) {
	t.Helper()
	registered := r.register(t, sessionID)
	sessions, err := r.js.KeyValue(bus.SessionBucket)
	if err != nil {
		t.Fatalf("open the session bucket: %v", err)
	}
	if err := sessions.Delete(sessionID); err != nil {
		t.Fatalf("take %s's registration out of the session bucket: %v", sessionID, err)
	}
	var refusal listenerwire.NoLiveSessionRefusal
	testwait.WithinPolling(t, 10*time.Second, 100*time.Millisecond, "the listener to answer the lapsed "+sessionID+" 404", func() bool {
		status, body := callListener(t, r.listener.port, http.MethodGet, "/v1/registry/"+sessionID, "")
		return status == http.StatusNotFound && json.Unmarshal([]byte(body), &refusal) == nil
	})
	if refusal.LastSeen != registered {
		t.Fatalf("the listener answers the lapsed %s with last_seen %d, want its registration's %d, kept in its own process: %+v", sessionID, refusal.LastSeen, registered, refusal)
	}
	seen, err := r.js.KeyValue(bus.LastSeenBucket)
	if !r.made {
		if !errors.Is(err, natsgo.ErrBucketNotFound) {
			t.Fatalf("the %s bucket while no maker had made it: %v, want none: the listener makes no last-seen bucket", bus.LastSeenBucket, err)
		}
		return
	}
	if err != nil {
		t.Fatalf("open the %s bucket its maker made: %v", bus.LastSeenBucket, err)
	}
	if entry, err := seen.Get(bus.LastSeenKey(sessionID)); !errors.Is(err, natsgo.ErrKeyNotFound) {
		t.Fatalf("%s's record in %s while the listener could not open the bucket: %v (%v), want none", sessionID, bus.LastSeenBucket, entry, err)
	}
}

func (r lastSeenRow) awaitOpened(t *testing.T, sessionID, while string) {
	t.Helper()
	testwait.WithinPolling(t, refusedRetryCap+lastSeenOpenBound+10*time.Second, 200*time.Millisecond, "the listener to open the last-seen bucket once "+while, func() bool {
		r.requireServing(t, "it waited to open the last-seen bucket once "+while)
		return len(linesIn(r.listener.Output.String(), lastSeenOpenedLine, map[string]any{"level": "INFO", "bucket": bus.LastSeenBucket})) == 1
	})
	if ready := countRecords(r.listener, "envoy-listener ready (NATS connected)", func(map[string]any) bool { return true }); ready != 1 {
		t.Fatalf("the listener logged its readiness %d times, want once: it started again:\n%s", ready, r.listener.Output.String())
	}
	r.register(t, sessionID)
	seen, err := r.js.KeyValue(bus.LastSeenBucket)
	if err != nil {
		t.Fatalf("open the last-seen bucket: %v", err)
	}
	key := bus.LastSeenKey(sessionID)
	testwait.WithinPolling(t, 10*time.Second, 100*time.Millisecond, "the registration of "+sessionID+" to write its record in "+bus.LastSeenBucket, func() bool {
		_, err := seen.Get(key)
		return err == nil
	})
}

// A pod whose grant holds the listener state bucket and not the last-seen bucket (a hub's users an
// earlier envoy-infra rendered) starts and serves: it holds its machine's lease without waiting on
// the last-seen bucket, answers /healthz healthy and active, logs lastSeenRefusedLine at ERROR at
// each try of the bucket, naming the bucket, the grant, the refused subject and the server's text,
// 1 s and then 2 s apart, writes no record there and answers a lapsed session's last_seen from its
// own process. The topology Job made the bucket before the pod started. Once an operator applies
// the grant that carries the bucket, a later try opens it with no restart, and the next
// registration writes its session's record there.
func TestAPodWhoseGrantLacksTheLastSeenBucketServesAndOpensItOnceAGrantCarriesIt(t *testing.T) {
	t.Parallel()
	const machineID, instance = "box-last-seen-grant", "pod-last-seen-grant"
	whole := testnats.ListenerGrant(t, machineID)
	seed, public := testnats.User(t)
	granted := testnats.StartGranted(t, testnats.GrantedUser{Public: public, Grant: withoutBuckets(whole, bus.LastSeenBucket)})
	bustest.ProvisionURL(t, granted.AdminURL, 1)
	makeLastSeenBucket(t, granted.AdminURL, lastSeenMaxAge)
	listener := startListenerProcessAsIs(t, cmdtest.Build(t, "envoy-listener"), granted.URL(), machineID,
		"NATS_NKEY_SEED="+seed, "ENVOY_INSTANCE_ID="+instance)
	listener.waitHealthy(t)

	admin, err := bus.Connect([]string{granted.AdminURL}, bus.WithName("last-seen-grant-admin"))
	if err != nil {
		t.Fatalf("connect as the admin: %v", err)
	}
	t.Cleanup(admin.Close)
	state, err := bus.OpenKeyValue(t.Context(), admin.Conn, admin.JS(), bus.ListenerStateBucket)
	if err != nil {
		t.Fatalf("open the listener state bucket: %v", err)
	}
	entry, err := state.Get(bus.ListenerLeaseKey(machineID))
	if err != nil {
		t.Fatalf("read the lease record: %v", err)
	}
	if record, err := decodeLeaseRecord(entry.Value()); err != nil || record.Holder != instance || record.Released {
		t.Fatalf("the lease record = %+v (%v), want held by %s while the last-seen bucket is refused", record, err, instance)
	}

	row := lastSeenRow{listener: listener, js: admin.JS(), machineID: machineID, made: true}
	const while = "its grant lacked the last-seen bucket"
	for _, refusal := range row.awaitTries(t, lastSeenRefusedLine, map[string]any{"level": "ERROR", "bucket": bus.LastSeenBucket, "grant": listenerGrant}, "Permissions Violation", while, "1s", "2s") {
		if subject, _ := refusal["subject"].(string); !strings.Contains(subject, "KV_"+bus.LastSeenBucket) {
			t.Fatalf("the refusal %v names subject %q, want a call on KV_%s", refusal, subject, bus.LastSeenBucket)
		}
	}
	row.requireLastSeenKeptInProcess(t, "ses_last_seen_grant_lapsed")

	granted.Regrant(t, testnats.GrantedUser{Public: public, Grant: whole})
	row.awaitOpened(t, "ses_last_seen_grant_after", "a grant carried the bucket")
}

// A pod whose grant holds neither the listener state bucket nor the last-seen bucket starts and
// serves: it delivers without a lease, as the machine's one deliverer, /healthz names the lease
// unavailable, and it answers a lapsed session's last_seen from its own process, writing no record
// in the last-seen bucket the topology Job made before it started. Once a grant holds both, with
// no restart, it joins the lease, so /healthz drops the lease field and the lease record names it,
// and it opens the last-seen bucket, where the next registration writes its session's record: the
// lease's join and the last-seen bucket's open each follow the grant on their own.
func TestAPodWhoseGrantLacksBothStateBucketsServesAndOpensBothOnceAGrantCarriesThem(t *testing.T) {
	t.Parallel()
	const (
		machineID = "box-last-seen-neither"
		instance  = "pod-last-seen-neither"
		delivered = "ses_last_seen_neither_delivered"
		topic     = "notifications.github.acme.neither.pr.1"
	)
	whole := testnats.ListenerGrant(t, machineID)
	seed, public := testnats.User(t)
	granted := testnats.StartGranted(t, testnats.GrantedUser{Public: public, Grant: withoutBuckets(whole, bus.ListenerStateBucket, bus.LastSeenBucket)})
	bustest.ProvisionURL(t, granted.AdminURL, 1)
	makeLastSeenBucket(t, granted.AdminURL, lastSeenMaxAge)
	listener := startListenerProcessAsIs(t, cmdtest.Build(t, "envoy-listener"), granted.URL(), machineID,
		"NATS_NKEY_SEED="+seed, "ENVOY_INSTANCE_ID="+instance)
	listener.waitHealthy(t)
	if health := listener.health(t); health["lease"] != listenerwire.LeaseUnavailable {
		t.Fatalf("/healthz without either bucket = %v, want lease %q", health, listenerwire.LeaseUnavailable)
	}

	standIn := startSessionStandIn(t, granted.AdminURL, delivered, answerDone)
	registerThroughListener(t, listener, listenerwire.SubscribeRequest{
		SessionID: delivered, Topics: []string{topic}, Title: delivered, Dir: "/test/" + delivered,
		SelfSubscribed: true, Host: machineID,
		Delivery: &listenerwire.SubscribeDelivery{Consumer: true, Epoch: "neither-" + id.New()},
	})
	item := newEnvelope("github", topic, "pull request 1 was opened")
	publish(t, connectPublisher(t, granted.AdminURL), item)
	if frame := standIn.collect(t, 1, 15*time.Second)[0]; frame.item.EventID != item.EventID {
		t.Fatalf("the frame relayed to %s carries event %s, want %s", delivered, frame.item.EventID, item.EventID)
	}

	admin, err := bus.Connect([]string{granted.AdminURL}, bus.WithName("last-seen-neither-admin"))
	if err != nil {
		t.Fatalf("connect as the admin: %v", err)
	}
	t.Cleanup(admin.Close)
	row := lastSeenRow{listener: listener, js: admin.JS(), machineID: machineID, made: true}
	row.awaitTries(t, lastSeenRefusedLine, map[string]any{"level": "ERROR", "bucket": bus.LastSeenBucket, "grant": listenerGrant}, "Permissions Violation",
		"its grant lacked both state buckets", "1s", "2s")
	row.requireLastSeenKeptInProcess(t, "ses_last_seen_neither_lapsed")

	granted.Regrant(t, testnats.GrantedUser{Public: public, Grant: whole})
	testwait.WithinPolling(t, refusedRetryCap+leaseJoinTry+10*time.Second, 200*time.Millisecond, "the listener to join its lease once a grant carried both buckets", func() bool {
		health := listener.health(t)
		_, named := health["lease"]
		return health["status"] == "healthy" && health["role"] == "active" && !named
	})
	state, err := bus.OpenKeyValue(t.Context(), admin.Conn, admin.JS(), bus.ListenerStateBucket)
	if err != nil {
		t.Fatalf("open the listener state bucket: %v", err)
	}
	entry, err := state.Get(bus.ListenerLeaseKey(machineID))
	if err != nil {
		t.Fatalf("read the lease record: %v", err)
	}
	if record, err := decodeLeaseRecord(entry.Value()); err != nil || record.Holder != instance {
		t.Fatalf("the lease record after the join = %+v (%v), want held by %s", record, err, instance)
	}
	row.awaitOpened(t, "ses_last_seen_neither_after", "a grant carried both buckets")
}

const leaseJoinTry = listenerStateOpenSends*listenerStateRequestWait + time.Second

// A pod that starts before the topology Job has made the last-seen bucket starts and serves: it
// answers /healthz healthy, logs lastSeenOpenFailedLine at WARN at each try of the bucket, naming
// the bucket and the server's "bucket not found", 2 s apart (startRetry), makes no bucket, and
// answers a lapsed session's last_seen from its own process. Once the bucket is made, a later try
// opens it with no restart, and the next registration writes its session's record there.
func TestAPodStartedBeforeTheLastSeenBucketIsMadeServesAndOpensItOnceItIsMade(t *testing.T) {
	t.Parallel()
	const machineID = "box-last-seen-unmade"
	uri := testnats.URL(t)
	listener := startListenerProcess(t, cmdtest.Build(t, "envoy-listener"), uri, machineID, "ENVOY_INSTANCE_ID=pod-last-seen-unmade")
	listener.waitHealthy(t)
	admin := testnats.Connect(t, uri)
	t.Cleanup(admin.Close)
	js, err := admin.JetStream()
	if err != nil {
		t.Fatalf("jetstream as the admin: %v", err)
	}
	row := lastSeenRow{listener: listener, js: js, machineID: machineID}
	const while = "no maker had made the last-seen bucket"
	row.awaitTries(t, lastSeenOpenFailedLine, map[string]any{"level": "WARN", "bucket": bus.LastSeenBucket}, natsgo.ErrBucketNotFound.Error(), while,
		startRetry.String(), startRetry.String())
	row.requireLastSeenKeptInProcess(t, "ses_last_seen_unmade_lapsed")

	makeLastSeenBucket(t, uri, lastSeenMaxAge)
	row.awaitOpened(t, "ses_last_seen_unmade_after", "its maker made the bucket")
}

// The last-seen bucket's open loop (startLastSeenBucket) waits for a bucket no maker has made yet
// and opens it once it is made. Each try on a server that holds no bucket fails with the server's
// "bucket not found": the loop logs lastSeenOpenFailedLine at WARN, naming the bucket and that
// answer, 2 s apart (startRetry), ends its first try without the bucket, so a start would serve,
// and makes no bucket, and the session registry answers a lapsed session's last_seen from its own
// process meanwhile. Once the bucket is made, a later try opens it on the same connection, and the
// next registration writes its session's record there.
func TestTheLastSeenBucketsOpenWaitsForItsMakerAndOpensTheBucketOnceItIsMade(t *testing.T) {
	t.Parallel()
	const machineID = "box-last-seen-waits"
	uri := testnats.URL(t)
	client, err := bus.Connect([]string{uri}, bus.WithName("last-seen-waits"))
	if err != nil {
		t.Fatalf("connect: %v", err)
	}
	t.Cleanup(client.Close)
	sessions, err := session.OpenSessionRegistry(t.Context(), bustest.Fixture(client.Conn), session.WithSessionReplicas(1))
	if err != nil {
		t.Fatalf("open the session registry: %v", err)
	}
	t.Cleanup(sessions.StopWatch)
	logs := &cmdtest.LockedBuffer{}
	ctx, stop := context.WithCancel(context.Background())
	t.Cleanup(stop)
	tried := startLastSeenBucket(ctx, client, 1, sessions, logging.NewWithWriter(machineID, logs))
	testwait.Receive(t, "the last-seen bucket's first try to end", tried)

	tries := func() []map[string]any {
		return linesIn(logs.String(), lastSeenOpenFailedLine, map[string]any{"level": "WARN", "bucket": bus.LastSeenBucket})
	}
	testwait.WithinPolling(t, 30*time.Second, 200*time.Millisecond, "the open to log the missing bucket twice", func() bool { return len(tries()) >= 2 })
	for index, record := range tries()[:2] {
		if text, _ := record["error"].(string); record["retry_in"] != startRetry.String() || !strings.Contains(text, natsgo.ErrBucketNotFound.Error()) {
			t.Fatalf("try %d = %v, want retry_in %s and the server's %q", index+1, record, startRetry, natsgo.ErrBucketNotFound)
		}
	}

	admin := testnats.Connect(t, uri)
	t.Cleanup(admin.Close)
	js, err := admin.JetStream()
	if err != nil {
		t.Fatalf("jetstream as the admin: %v", err)
	}
	const lapsed = "ses_last_seen_waits_lapsed"
	if err := sessions.Put(lapsed, session.SessionEntry{Port: 4242, MachineID: machineID}); err != nil {
		t.Fatalf("register %s: %v", lapsed, err)
	}
	registered, err := sessions.Get(lapsed)
	if err != nil {
		t.Fatalf("read %s's registration: %v", lapsed, err)
	}
	registrations, err := js.KeyValue(bus.SessionBucket)
	if err != nil {
		t.Fatalf("open the session bucket: %v", err)
	}
	if err := registrations.Delete(lapsed); err != nil {
		t.Fatalf("take %s's registration out of the session bucket: %v", lapsed, err)
	}
	testwait.WithinPolling(t, 10*time.Second, 50*time.Millisecond, lapsed+" to lapse in the registry", func() bool {
		_, err := sessions.Get(lapsed)
		return errors.Is(err, natsgo.ErrKeyNotFound)
	})
	if got := sessions.LastSeen(t.Context(), lapsed); got != registered.UpdatedAt {
		t.Fatalf("the registry answers the lapsed %s with last_seen %d, want its registration's %d, kept in process", lapsed, got, registered.UpdatedAt)
	}
	if _, err := js.KeyValue(bus.LastSeenBucket); !errors.Is(err, natsgo.ErrBucketNotFound) {
		t.Fatalf("the %s bucket while no maker had made it: %v, want none: the open makes no bucket", bus.LastSeenBucket, err)
	}

	makeLastSeenBucket(t, uri, lastSeenMaxAge)
	testwait.WithinPolling(t, startRetry+lastSeenOpenBound+10*time.Second, 200*time.Millisecond, "the open to open the bucket once its maker made it", func() bool {
		return len(linesIn(logs.String(), lastSeenOpenedLine, map[string]any{"bucket": bus.LastSeenBucket})) == 1
	})
	const after = "ses_last_seen_waits_after"
	if err := sessions.Put(after, session.SessionEntry{Port: 4243, MachineID: machineID}); err != nil {
		t.Fatalf("register %s: %v", after, err)
	}
	seen, err := js.KeyValue(bus.LastSeenBucket)
	if err != nil {
		t.Fatalf("open the last-seen bucket: %v", err)
	}
	if _, err := seen.Get(bus.LastSeenKey(after)); err != nil {
		t.Fatalf("read %s's last-seen record once the bucket opened: %v\n%s", after, err, logs.String())
	}
}

// The last-seen bucket follows a connection the bus client replaced. When nats.go gives up on the
// client's connection and the client dials a replacement, the open's loop opens the bucket again
// on the replacement and gives the registry that handle (startLastSeenBucket), as the registry's
// own reconnect hook moves its watcher there (session.SessionRegistry.Rewatch): a registration
// through the replacement records its session's last-seen time, the server's time of the
// registration write, and once the session lapsed the registry answers its last_seen from that
// record. A handle left on the closed connection fails every record and every read, so the pod
// would answer no last_seen until it restarted. The topology Job made the bucket before the loop
// started.
func TestTheLastSeenBucketFollowsAConnectionTheBusClientReplaced(t *testing.T) {
	t.Parallel()
	const machineID = "box-last-seen-replaced"
	uri := testnats.URL(t)
	client, err := bus.Connect([]string{uri}, bus.WithName("last-seen-replaced"))
	if err != nil {
		t.Fatalf("connect: %v", err)
	}
	t.Cleanup(client.Close)
	logs := &cmdtest.LockedBuffer{}
	logger := logging.NewWithWriter(machineID, logs)
	sessions, err := session.OpenSessionRegistry(t.Context(), bustest.Fixture(client.Conn), session.WithSessionReplicas(1), session.WithSessionLogger(logger.Slog()))
	if err != nil {
		t.Fatalf("open the session registry: %v", err)
	}
	t.Cleanup(sessions.StopWatch)
	client.AddReconnectHook(sessions.Rewatch)
	makeLastSeenBucket(t, uri, lastSeenMaxAge)
	ctx, stop := context.WithCancel(context.Background())
	t.Cleanup(stop)
	tried := startLastSeenBucket(ctx, client, 1, sessions, logger)
	testwait.Receive(t, "the last-seen bucket's first try to end", tried)

	admin := testnats.Connect(t, uri)
	t.Cleanup(admin.Close)
	js, err := admin.JetStream()
	if err != nil {
		t.Fatalf("jetstream: %v", err)
	}
	registrations, err := js.KeyValue(bus.SessionBucket)
	if err != nil {
		t.Fatalf("open the session bucket: %v", err)
	}
	seen, err := js.KeyValue(bus.LastSeenBucket)
	if err != nil {
		t.Fatalf("open the last-seen bucket: %v\n%s", err, logs.String())
	}
	register := func(sessionID string) (int64, bool) {
		if err := sessions.Put(sessionID, session.SessionEntry{Port: 4242, MachineID: machineID}); err != nil {
			return 0, false
		}
		entry, err := seen.Get(bus.LastSeenKey(sessionID))
		if err != nil {
			return 0, false
		}
		var record struct {
			At int64 `json:"at"`
		}
		if err := json.Unmarshal(entry.Value(), &record); err != nil || record.At == 0 {
			return 0, false
		}
		return record.At, true
	}
	if _, ok := register("ses_last_seen_before_replacement"); !ok {
		t.Fatalf("a registration before the connection was replaced recorded no last-seen time, so the row shows nothing:\n%s", logs.String())
	}

	closed := client.Connection()
	closed.Close()
	testwait.Eventually(t, "the bus client to install a connection in place of the one closed", func() bool {
		return client.Connection() != closed && client.Connected()
	})
	const after = "ses_last_seen_after_replacement"
	bound := listenerWaitBound(t)
	var at int64
	if !testwait.Holds(bound, 100*time.Millisecond, func() bool {
		var recorded bool
		at, recorded = register(after)
		return recorded
	}) {
		t.Fatalf("no registration of %s through the replacement connection recorded its last-seen time within %s; the last log line: %s", after, bound, lastOutputLine(logs.String()))
	}
	written, err := registrations.Get(after)
	if err != nil {
		t.Fatalf("read %s's registration: %v", after, err)
	}
	if want := written.Created().UnixMilli(); at != want {
		t.Fatalf("%s's last-seen record holds %d, want the server's time of its registration write, %d", after, at, want)
	}
	if err := registrations.Delete(after); err != nil {
		t.Fatalf("take %s's registration out of the session bucket: %v", after, err)
	}
	testwait.Eventually(t, after+" to lapse in the registry", func() bool {
		_, err := sessions.Get(after)
		return errors.Is(err, natsgo.ErrKeyNotFound)
	})
	if got := sessions.LastSeen(t.Context(), after); got != at {
		t.Fatalf("the registry answers the lapsed %s with last_seen %d, want its record's %d; the last log line: %s", after, got, at, lastOutputLine(logs.String()))
	}
}
