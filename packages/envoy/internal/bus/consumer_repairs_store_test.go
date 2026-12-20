package bus

import (
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

// repairStoreOn is the repair bucket's store on a client of the test's own on uri, built through
// answered, so its requests wait to the test's give-up. options name the client's credential where
// the server asks for one.
func repairStoreOn(t *testing.T, uri string, options ...ConnectOption) repairStore {
	t.Helper()
	client, err := Connect([]string{uri}, answered(t, append([]ConnectOption{WithName(t.Name())}, options...)...)...)
	if err != nil {
		t.Fatalf("connect the repair store's client: %v", err)
	}
	t.Cleanup(func() { closeClient(t, client) })
	return repairStore{client: client}
}

// notificationStreamOn connects a client that owns the notification stream on uri, so the stream
// whose copies the repair bucket takes exists, and returns it. It names no credential: on a server
// of a test with users, it is the no_auth_user's.
func notificationStreamOn(t *testing.T, uri string) *Client {
	t.Helper()
	owner, err := ConnectOwningStream([]string{uri}, answered(t, WithName(t.Name()+"-owner"))...)
	if err != nil {
		t.Fatalf("connect the stream's owner: %v", err)
	}
	t.Cleanup(func() { closeClient(t, owner) })
	return owner
}

// repairBucketStream is the repair bucket's stream as the server holds it, read through owner.
func repairBucketStream(t *testing.T, owner *Client) *nats.StreamInfo {
	t.Helper()
	info, err := owner.JS().StreamInfo("KV_"+ConsumerRepairsBucket, nats.Context(testwait.Context(t)))
	if err != nil {
		t.Fatalf("read the repair bucket's stream: %v", err)
	}
	return info
}

// A claim's key is the session's id in unpadded base64url and the consumer's creation time in Unix
// nanoseconds; a write lands only at the revision its writer read, 0 for a key never written; and
// a read answers the claim the bucket's leader holds at its revision.
func TestARepairClaimIsWrittenOnlyAtTheRevisionItsWriterRead(t *testing.T) {
	t.Parallel()
	uri := testnats.URL(t)
	notificationStreamOn(t, uri)
	store := repairStoreOn(t, uri)
	ctx := testwait.Context(t)
	if err := store.createBucket(ctx); err != nil {
		t.Fatalf("create the repair bucket: %v", err)
	}
	key := repairKey("session-a", time.Unix(0, 1234))
	if want := "c2Vzc2lvbi1h.1234"; key != want {
		t.Fatalf("the claim key of session-a's consumer created at 1234 ns = %q, want %q", key, want)
	}
	if entry, err := store.read(ctx, key); err != nil || entry != (repairEntry{key: key}) {
		t.Fatalf("the read of a key never written = %+v, %v; want no live claim at revision 0", entry, err)
	}

	first, err := store.write(ctx, key, repairClaim{Holder: "h1"}, 0)
	if err != nil || first == 0 {
		t.Fatalf("the claim's create = %d, %v; want a revision", first, err)
	}
	if _, err := store.write(ctx, key, repairClaim{Holder: "h2"}, 0); !errors.Is(err, errRepairConflict) {
		t.Fatalf("a second create of the claim = %v, want errRepairConflict: the key exists", err)
	}
	if entry, err := store.read(ctx, key); err != nil || entry != (repairEntry{key: key, revision: first, claim: repairClaim{Holder: "h1"}, live: true}) {
		t.Fatalf("the read after the create = %+v, %v; want h1's claim at revision %d", entry, err, first)
	}

	second, err := store.write(ctx, key, repairClaim{Holder: "h1", Reserved: "s-session-a"}, first)
	if err != nil || second <= first {
		t.Fatalf("the reservation written at revision %d = %d, %v; want a later revision", first, second, err)
	}
	if _, err := store.write(ctx, key, repairClaim{Holder: "h2"}, first); !errors.Is(err, errRepairConflict) {
		t.Fatalf("a write at revision %d after the claim moved to %d = %v, want errRepairConflict", first, second, err)
	}
	if entry, err := store.read(ctx, key); err != nil || entry != (repairEntry{key: key, revision: second, claim: repairClaim{Holder: "h1", Reserved: "s-session-a"}, live: true}) {
		t.Fatalf("the read after the reservation = %+v, %v; want h1's reserved claim at revision %d", entry, err, second)
	}
}

// The listing of a session's claims walks every key under that session's id and no other
// session's, each at the revision its last write left, a key written again read once.
func TestTheListingOfASessionsRepairClaimsReadsEachOfItsKeysAtItsLastRevision(t *testing.T) {
	t.Parallel()
	uri := testnats.URL(t)
	notificationStreamOn(t, uri)
	store := repairStoreOn(t, uri)
	ctx := testwait.Context(t)
	if err := store.createBucket(ctx); err != nil {
		t.Fatalf("create the repair bucket: %v", err)
	}
	a1, a2, b1 := repairKey("session-a", time.Unix(0, 1)), repairKey("session-a", time.Unix(0, 2)), repairKey("session-b", time.Unix(0, 1))
	write := func(key string, claim repairClaim, revision uint64) uint64 {
		t.Helper()
		written, err := store.write(ctx, key, claim, revision)
		if err != nil {
			t.Fatalf("write %s at revision %d: %v", key, revision, err)
		}
		return written
	}
	first := write(a1, repairClaim{Holder: "h1"}, 0)
	write(b1, repairClaim{Holder: "h1"}, 0)
	doneAt := write(a2, repairClaim{Holder: "h2", Done: true}, 0)
	reservedAt := write(a1, repairClaim{Holder: "h1", Reserved: "s-session-a"}, first)

	listed, err := store.list(ctx, "session-a")
	if err != nil {
		t.Fatalf("list session-a's claims: %v", err)
	}
	want := []repairEntry{
		{key: a1, revision: reservedAt, claim: repairClaim{Holder: "h1", Reserved: "s-session-a"}, live: true},
		{key: a2, revision: doneAt, claim: repairClaim{Holder: "h2", Done: true}, live: true},
	}
	if fmt.Sprint(listed) != fmt.Sprint(want) {
		t.Fatalf("session-a's claims = %+v, want %+v", listed, want)
	}
	if listed, err := store.list(ctx, "session-c"); err != nil || len(listed) != 0 {
		t.Fatalf("the claims of a session with none = %+v, %v; want none", listed, err)
	}
}

// A bucket the server reports missing is the one answer a read or a listing gives as
// errRepairBucketMissing: the stream's "stream not found".
func TestAMissingRepairBucketIsReadAsMissing(t *testing.T) {
	t.Parallel()
	uri := testnats.URL(t)
	notificationStreamOn(t, uri)
	store := repairStoreOn(t, uri)
	ctx := testwait.Context(t)
	if _, err := store.read(ctx, repairKey("session-a", time.Unix(0, 1))); !errors.Is(err, errRepairBucketMissing) {
		t.Fatalf("a read with no bucket = %v, want errRepairBucketMissing", err)
	}
	if _, err := store.list(ctx, "session-a"); !errors.Is(err, errRepairBucketMissing) {
		t.Fatalf("a listing with no bucket = %v, want errRepairBucketMissing", err)
	}
}

// Every call of the store, the bucket's create included, goes on the subjects the repair bucket's
// grant holds and no other: a user whose publish grant is those subjects and its reply inbox makes
// each of them, and a listing the grant refuses is the refusal, not a missing bucket.
func TestTheRepairStoreCallsOnlyTheSubjectsItsGrantHolds(t *testing.T) {
	t.Parallel()
	seed, user := testnats.User(t)
	_, admin := testnats.User(t)
	allow := []string{
		"_INBOX.>",
		"$JS.API.INFO",
		jsAPI("STREAM.INFO", Stream),
		jsAPI("STREAM.INFO", "KV_"+ConsumerRepairsBucket),
		jsAPI("STREAM.CREATE", "KV_"+ConsumerRepairsBucket),
		jsAPI("STREAM.MSG.GET", "KV_"+ConsumerRepairsBucket),
		"$KV." + ConsumerRepairsBucket + ".>",
	}
	quoted := make([]string, len(allow))
	for i, subject := range allow {
		quoted[i] = fmt.Sprintf("%q", subject)
	}
	server, uri := testnats.StartConfig(t, fmt.Sprintf("jetstream {}\nauthorization {\n  users = [ { nkey: %q, permissions: { publish: { allow: [%s] } } }, { nkey: %q } ]\n}\nno_auth_user: %q\n",
		user, strings.Join(quoted, ", "), admin, admin), []string{"-DV", "-js"}, true)
	notificationStreamOn(t, uri)
	store := repairStoreOn(t, uri, WithEnvironment(lookupOf(map[string]string{"NATS_NKEY_SEED": seed})))
	ctx := testwait.Context(t)

	if err := store.createBucket(ctx); err != nil {
		t.Fatalf("create the repair bucket under its grant: %v", err)
	}
	key := repairKey("session-a", time.Unix(0, 1))
	revision, err := store.write(ctx, key, repairClaim{Holder: "h1"}, 0)
	if err != nil {
		t.Fatalf("write a claim under the grant: %v", err)
	}
	if entry, err := store.read(ctx, key); err != nil || entry.revision != revision {
		t.Fatalf("read the claim under the grant = %+v, %v; want revision %d", entry, err, revision)
	}
	if listed, err := store.list(ctx, "session-a"); err != nil || len(listed) != 1 {
		t.Fatalf("list the session's claims under the grant = %+v, %v; want the one claim", listed, err)
	}
	if log := server.Log(); strings.Contains(log, "Permissions Violation") {
		t.Fatalf("the server refused a call of the store's: %s", log)
	}

	denied := repairStoreOn(t, testnats.StartNkeyDenied(t, user, jsAPI("STREAM.MSG.GET", "KV_"+ConsumerRepairsBucket)),
		WithEnvironment(lookupOf(map[string]string{"NATS_NKEY_SEED": seed})))
	if _, err := denied.list(ctx, "session-a"); !errors.Is(err, ErrPublishDenied) || errors.Is(err, errRepairBucketMissing) {
		t.Fatalf("a listing the grant refuses = %v, want ErrPublishDenied and not a missing bucket", err)
	}
}

// A missing bucket is created only, with an age of one hour, one value a key and the
// notification stream's copies, as a key-value bucket nats.go opens; a bucket that exists with a
// longer age is used as it is, with no update.
func TestTheRepairBucketIsCreatedOnlyWithAnHourOneValueAKeyAndTheStreamsCopies(t *testing.T) {
	t.Parallel()
	t.Run("missing", func(t *testing.T) {
		t.Parallel()
		uri := testnats.URL(t)
		owner := notificationStreamOn(t, uri)
		store := repairStoreOn(t, uri)
		if err := store.createBucket(testwait.Context(t)); err != nil {
			t.Fatalf("create the repair bucket: %v", err)
		}
		notifications, err := owner.JS().StreamInfo(Stream, nats.Context(testwait.Context(t)))
		if err != nil {
			t.Fatalf("read the notification stream: %v", err)
		}
		config := repairBucketStream(t, owner).Config
		if config.MaxAge != time.Hour || config.MaxMsgsPerSubject != 1 || config.Replicas != notifications.Config.Replicas ||
			config.Storage != nats.FileStorage || len(config.Subjects) != 1 || config.Subjects[0] != "$KV."+ConsumerRepairsBucket+".>" {
			t.Fatalf("the repair bucket's stream = age %s, %d values a key, %d copies, %s storage, subjects %v; want 1h, 1, the notification stream's %d, file, [$KV.%s.>]",
				config.MaxAge, config.MaxMsgsPerSubject, config.Replicas, config.Storage, config.Subjects, notifications.Config.Replicas, ConsumerRepairsBucket)
		}
		kv, err := owner.JS().KeyValue(ConsumerRepairsBucket)
		if err != nil {
			t.Fatalf("open the repair bucket as a key-value bucket: %v", err)
		}
		if status, err := kv.Status(); err != nil || status.TTL() != time.Hour || status.History() != 1 {
			t.Fatalf("the repair bucket's status = %+v, %v; want an age of 1h and a history of 1", status, err)
		}
	})
	t.Run("longer", func(t *testing.T) {
		t.Parallel()
		uri := testnats.URL(t)
		owner := notificationStreamOn(t, uri)
		if _, err := owner.JS().CreateKeyValue(&nats.KeyValueConfig{Bucket: ConsumerRepairsBucket, History: 1, TTL: 2 * time.Hour}); err != nil {
			t.Fatalf("create the repair bucket with a longer age: %v", err)
		}
		if err := repairStoreOn(t, uri).createBucket(testwait.Context(t)); err != nil {
			t.Fatalf("the create of a repair bucket that exists with a longer age = %v, want it used", err)
		}
		if age := repairBucketStream(t, owner).Config.MaxAge; age != 2*time.Hour {
			t.Fatalf("the repair bucket's age after the create = %s, want the 2h it was made with: the create updated it", age)
		}
	})
}

// A bucket found with an age shorter than an hour or more than one value a key, and a create the
// server refuses, count as a bucket the repair cannot write, and the create changes nothing.
func TestARepairBucketThatDiffersOrWhoseCreateIsRefusedCannotBeWritten(t *testing.T) {
	t.Parallel()
	for _, held := range []nats.KeyValueConfig{
		{Bucket: ConsumerRepairsBucket, History: 1, TTL: 30 * time.Minute},
		{Bucket: ConsumerRepairsBucket, History: 2, TTL: time.Hour},
	} {
		t.Run(fmt.Sprintf("age %s history %d", held.TTL, held.History), func(t *testing.T) {
			t.Parallel()
			uri := testnats.URL(t)
			owner := notificationStreamOn(t, uri)
			if _, err := owner.JS().CreateKeyValue(&held); err != nil {
				t.Fatalf("create the repair bucket: %v", err)
			}
			if err := repairStoreOn(t, uri).createBucket(testwait.Context(t)); !errors.Is(err, ErrRepairBucketUnwritable) {
				t.Fatalf("the create of a repair bucket held with age %s and history %d = %v, want ErrRepairBucketUnwritable", held.TTL, held.History, err)
			}
			if config := repairBucketStream(t, owner).Config; config.MaxAge != held.TTL || config.MaxMsgsPerSubject != int64(held.History) {
				t.Fatalf("the repair bucket after the create = age %s, history %d; want it as it was held: the create updated it", config.MaxAge, config.MaxMsgsPerSubject)
			}
		})
	}
	t.Run("refused", func(t *testing.T) {
		t.Parallel()
		seed, user := testnats.User(t)
		uri := testnats.StartNkeyDenied(t, user, jsAPI("STREAM.CREATE", "KV_"+ConsumerRepairsBucket))
		owner := notificationStreamOn(t, uri)
		store := repairStoreOn(t, uri, WithEnvironment(lookupOf(map[string]string{"NATS_NKEY_SEED": seed})))
		if err := store.createBucket(testwait.Context(t)); !errors.Is(err, ErrRepairBucketUnwritable) || !errors.Is(err, ErrPublishDenied) {
			t.Fatalf("a create of the repair bucket the grant refuses = %v, want ErrRepairBucketUnwritable beside ErrPublishDenied", err)
		}
		if _, err := owner.JS().StreamInfo("KV_"+ConsumerRepairsBucket, nats.Context(testwait.Context(t))); !errors.Is(err, nats.ErrStreamNotFound) {
			t.Fatalf("the repair bucket's stream after the refused create = %v, want none", err)
		}
	})
}
