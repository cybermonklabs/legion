package cistore

import (
	"context"
	"strings"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/bus/bustest"
	"github.com/sjawhar/envoy/internal/clock"
	"github.com/sjawhar/envoy/internal/clock/clocktest"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

func TestRecordRevisionsMoveWithEachWriteOfAHeadsRecords(t *testing.T) {
	url := testnats.URL(t)
	s := openStore(t, bustest.Connect(t, url))
	ctx := context.Background()
	revisions := NewRecordRevisions(bustest.Client(t, url), clock.Real())
	key := RevisionKey(recordRunsOwner, recordRunsRepo, recordRunsNumber, recordRunsSHA)
	absent := RevisionKey(recordRunsOwner, recordRunsRepo, "43", recordRunsSHA)
	if _, _, watched := revisions.Revisions([]string{key}); watched {
		t.Fatal("the revisions read as watched before the watch ran")
	}
	if err := s.Record(ctx, suiteRun("test", 7, contracts.GithubActionsAppID, "100")); err != nil {
		t.Fatalf("record the run: %v", err)
	}
	runRevisions(t, revisions)
	unwritten := testwait.Until(t, "the watch to attach", func() (string, bool) {
		version, _, watched := revisions.Revisions([]string{absent})
		return version, watched
	})
	var version string
	var generation uint64
	after := func(what string) {
		t.Helper()
		var sampled uint64
		version = testwait.Until(t, what, func() (string, bool) {
			got, at, watched := revisions.Revisions([]string{key})
			sampled = at
			return got, watched && got != version
		})
		if sampled <= generation {
			t.Fatalf("%s left the watch generation at %d, want greater than %d", what, sampled, generation)
		}
		generation = sampled
		if got, _, _ := revisions.Revisions([]string{absent}); got != unwritten {
			t.Fatalf("%s moved the version of a head with no record from %s to %s", what, unwritten, got)
		}
	}
	after("the version of the record the watch found")
	if err := s.Record(ctx, suiteRun("lint", 8, contracts.GithubActionsAppID, "100")); err != nil {
		t.Fatalf("record a second run: %v", err)
	}
	after("the version to move with a write of the record")
	other := suiteRun("test", 9, contracts.GithubActionsAppID, "100")
	other.Owner, other.Repo = strings.ToUpper(recordRunsOwner), strings.ToUpper(recordRunsRepo)
	if err := s.Record(ctx, other); err != nil {
		t.Fatalf("record a run under %s/%s: %v", other.Owner, other.Repo, err)
	}
	after("the version to move with a write of the record under another spelling")

	t.Run("watch-generation", func(t *testing.T) {
		fake := clocktest.New(time.Now())
		revisions := RecordRevisions{clock: fake}
		stream := bus.StreamState{Created: fake.Now().Add(-time.Minute), MaxAge: time.Hour}
		empty := RecordRevisions{clock: fake}
		empty.attach(map[string]revisionAt{}, stream, nil)
		unwritten, _, _ := empty.Revisions([]string{key})
		read := func(wantWatched bool) (string, uint64) {
			t.Helper()
			version, generation, watched := revisions.Revisions([]string{key})
			if watched != wantWatched {
				t.Fatalf("watched = %t; want %t", watched, wantWatched)
			}
			return version, generation
		}
		_, before := read(false)
		revisions.attach(map[string]revisionAt{key: {revision: 5, put: fake.Now()}}, stream, nil)
		first, attached := read(true)
		if first == unwritten || attached <= before {
			t.Fatalf("attach returned version %s, generation %d; want another version than a head with no record's and a generation greater than %d", first, attached, before)
		}
		if version, generation, watched := revisions.Revisions(nil); version != "" || generation != attached || !watched {
			t.Fatalf("generation-only read = %q, %d, %t; want no version, %d, true", version, generation, watched, attached)
		}
		fake.Advance(time.Hour - time.Nanosecond)
		revisions.forget(fake.Now())
		if version, generation := read(true); version != first || generation != attached {
			t.Fatalf("the sweep of a record a nanosecond short of its MaxAge changed version/generation to %s/%d, want %s/%d", version, generation, first, attached)
		}
		fake.Advance(time.Nanosecond)
		revisions.forget(fake.Now())
		version, expired := read(true)
		if version != unwritten || expired <= attached {
			t.Fatalf("the sweep at the record's MaxAge returned version %s, generation %d; want %s, a head with no record's, and a generation greater than %d", version, expired, unwritten, attached)
		}
		revisions.forget(fake.Now().Add(time.Hour))
		if _, generation := read(true); generation != expired {
			t.Fatalf("a sweep with no record changed generation to %d, want %d", generation, expired)
		}
	})

	t.Run("connection-gap", func(t *testing.T) {
		revisions := RecordRevisions{clock: clock.Real()}
		changed := make(chan struct{})
		began := bus.StreamState{Created: time.Now().Add(-time.Minute), MaxAge: time.Hour}
		read := map[string]revisionAt{key: {revision: 1, put: time.Now()}}
		revisions.attach(read, began, changed)
		before, generation, watched := revisions.Revisions([]string{key})
		if !watched || before == "" {
			t.Fatalf("initial watch = %q, watched %t", before, watched)
		}
		close(changed)
		if _, gap, watched := revisions.Revisions([]string{key}); watched || gap <= generation {
			t.Fatalf("connection gap returned generation %d, watched %t; want unwatched, generation greater than %d", gap, watched, generation)
		}
		revisions.attach(read, began, nil)
		if same, _, watched := revisions.Revisions([]string{key}); !watched || same != before {
			t.Fatalf("reattach to the same stream and records returned %s, watched %t; want %s", same, watched, before)
		}
		recreated := began
		recreated.Created = began.Created.Add(time.Second)
		revisions.attach(read, recreated, nil)
		if after, _, watched := revisions.Revisions([]string{key}); !watched || after == before {
			t.Fatalf("reattach to a recreated stream whose revisions started over returned %s, watched %t; want another version than %s", after, watched, before)
		}
	})

	t.Run("older-spelling-expires", func(t *testing.T) {
		fake := clocktest.New(time.Now())
		now := fake.Now()
		stream := bus.StreamState{Created: now.Add(-2 * time.Hour), MaxAge: 2 * time.Hour}
		newer := map[string]revisionAt{strings.ToUpper(key): {revision: 9, put: now}}
		alone := RecordRevisions{clock: fake}
		alone.attach(newer, stream, nil)
		revisions := RecordRevisions{clock: fake}
		revisions.attach(map[string]revisionAt{key: {revision: 5, put: now.Add(-time.Hour)}, strings.ToUpper(key): newer[strings.ToUpper(key)]}, stream, nil)
		before, generation, watched := revisions.Revisions([]string{key})
		if !watched || before == "" {
			t.Fatalf("initial spellings = %q, watched %t", before, watched)
		}
		fake.Advance(time.Hour)
		after, expired, watched := revisions.Revisions([]string{key})
		newerAlone, _, _ := alone.Revisions([]string{key})
		if !watched || after != newerAlone || expired <= generation {
			t.Fatalf("older spelling expired with no write: version %s -> %s, generation %d -> %d, watched %t; want %s, the newer spelling's alone, and the generation to advance", before, after, generation, expired, watched, newerAlone)
		}
		again, quiet, _ := revisions.Revisions([]string{key})
		if again != after || quiet != expired {
			t.Fatalf("quiet newer spelling changed version/generation to %s/%d, want %s/%d", again, quiet, after, expired)
		}
	})
}

// Two watches of one bucket that saw different histories of it, one attached before the writes and
// one after them, answer one version for the same records, as two Dispatch processes must for the
// merge window to judge an input no write changed once (merge_window_passes.completed).
func TestRecordRevisionsOfTwoWatchesOfOneBucketAgree(t *testing.T) {
	url := testnats.URL(t)
	conn := bustest.Connect(t, url)
	s := openStore(t, conn)
	ctx := context.Background()
	key := RevisionKey(recordRunsOwner, recordRunsRepo, recordRunsNumber, recordRunsSHA)
	absent := RevisionKey(recordRunsOwner, recordRunsRepo, "43", recordRunsSHA)
	early := runRevisions(t, NewRecordRevisions(bustest.Client(t, url), clock.Real()))
	testwait.Until(t, "the early watch to attach", func() (struct{}, bool) {
		_, _, watched := early.Revisions(nil)
		return struct{}{}, watched
	})
	upper := suiteRun("test", 9, contracts.GithubActionsAppID, "100")
	upper.Owner, upper.Repo = strings.ToUpper(recordRunsOwner), strings.ToUpper(recordRunsRepo)
	unrelated := suiteRun("test", 10, contracts.GithubActionsAppID, "100")
	unrelated.Number = "44"
	for _, run := range []contracts.CIObservation{
		suiteRun("test", 7, contracts.GithubActionsAppID, "100"),
		suiteRun("lint", 8, contracts.GithubActionsAppID, "100"),
		upper,
		unrelated,
	} {
		if err := s.Record(ctx, run); err != nil {
			t.Fatalf("record %s/%s#%s's run %s: %v", run.Owner, run.Repo, run.Number, run.CheckName, err)
		}
	}
	caughtUp(t, early, conn, key, Key(recordRunsOwner, recordRunsRepo, recordRunsNumber, recordRunsSHA), Key(upper.Owner, upper.Repo, upper.Number, upper.SHA))
	late := runRevisions(t, NewRecordRevisions(bustest.Client(t, url), clock.Real()))
	lateVersion := testwait.Until(t, "the late watch to attach", func() (string, bool) {
		version, _, watched := late.Revisions([]string{key, absent})
		return version, watched
	})
	earlyVersion, earlyGeneration, _ := early.Revisions([]string{absent, key})
	_, lateGeneration, _ := late.Revisions(nil)
	if earlyVersion != lateVersion {
		t.Fatalf("the watch attached before the writes answered version %s (generation %d) and the one attached after them %s (generation %d); want one version for the same records",
			earlyVersion, earlyGeneration, lateVersion, lateGeneration)
	}
}

// A record put the bucket's MaxAge ago or more is gone for the settler's read, which the merge gate
// reads through, and for the record version, while the server still holds it: the read folds only
// the younger record beside it, or answers no record where it was the head's only one, and the
// version is a head with no record's, so no answer is kept from a record the version no longer
// names. Both follow a change of the bucket's MaxAge within revisionsProbeEvery: a shorter one
// leaves the younger record out of the version, and a longer one brings the record the old MaxAge
// left out back into the read.
func TestRecordRevisionsAndTheSettlersReadLeaveOutARecordPastItsMaxAge(t *testing.T) {
	url := testnats.URL(t)
	conn := bustest.Connect(t, url)
	s := openStore(t, conn)
	client := bustest.Client(t, url)
	fake := clocktest.New(time.Now())
	at := clocktest.WithNow(clock.Real(), fake.Now)
	revisions := runRevisions(t, NewRecordRevisions(client, at))
	reader, err := OpenReader(client.Connection(), client.JS(), WithSettlerLookup(), WithReaderClock(at))
	if err != nil {
		t.Fatalf("open the settler's reader: %v", err)
	}
	pair := RevisionKey(recordRunsOwner, recordRunsRepo, recordRunsNumber, recordRunsSHA)
	single := RevisionKey(recordRunsOwner, recordRunsRepo, "43", recordRunsSHA)
	unwritten := testwait.Until(t, "the watch to attach", func() (string, bool) {
		version, _, watched := revisions.Revisions([]string{single})
		return version, watched
	})
	nonePair, _, _ := revisions.Revisions([]string{pair})

	older := suiteRun("build", 7, contracts.GithubActionsAppID, "100")
	alone := suiteRun("test", 8, contracts.GithubActionsAppID, "100")
	alone.Number = "43"
	newer := suiteRun("lint", 9, contracts.GithubActionsAppID, "100")
	newer.Owner, newer.Repo = strings.ToUpper(recordRunsOwner), strings.ToUpper(recordRunsRepo)
	var puts []time.Time
	for _, run := range []contracts.CIObservation{older, alone, newer} {
		if err := s.Record(context.Background(), run); err != nil {
			t.Fatalf("record %s/%s#%s's run %s: %v", run.Owner, run.Repo, run.Number, run.CheckName, err)
		}
		_, put := bucketEntry(t, conn, Key(run.Owner, run.Repo, run.Number, run.SHA))
		puts = append(puts, put)
	}
	olderPut, alonePut, newerPut := puts[0], puts[1], puts[2]
	if !olderPut.Before(alonePut) || !alonePut.Before(newerPut) {
		t.Fatalf("the records were put at %s, %s and %s, not in that order", olderPut, alonePut, newerPut)
	}
	caughtUp(t, revisions, conn, pair, Key(older.Owner, older.Repo, older.Number, older.SHA), Key(newer.Owner, newer.Repo, newer.Number, newer.SHA))
	caughtUp(t, revisions, conn, single, Key(alone.Owner, alone.Repo, alone.Number, alone.SHA))
	both, _, _ := revisions.Revisions([]string{pair})
	written, _, _ := revisions.Revisions([]string{single})
	read := func(number string) (State, bool) {
		t.Helper()
		st, held, err := reader.Head(testnats.Context(t), recordRunsOwner, recordRunsRepo, number, recordRunsSHA)
		if err != nil {
			t.Fatalf("the settler's read of #%s: %v", number, err)
		}
		return st, held
	}
	folded := func(st State, name string) bool {
		_, held := st.Checks[name]
		return held
	}
	if st, held := read(recordRunsNumber); !held || !st.MultiKey || !folded(st, "build") || !folded(st, "lint") {
		t.Fatalf("before any record's MaxAge the settler's read of #%s answered held %t, several keys %t, build %t, lint %t; want both records folded",
			recordRunsNumber, held, st.MultiKey, folded(st, "build"), folded(st, "lint"))
	}

	fake.Set(alonePut.Add(time.Hour - time.Nanosecond))
	if st, held := read(recordRunsNumber); !held || st.MultiKey || folded(st, "build") || !folded(st, "lint") || !st.ExpiresAt.Equal(newerPut.Add(time.Hour)) {
		t.Fatalf("past the older record's MaxAge the settler's read of #%s answered held %t, several keys %t, build %t, lint %t, expiring at %s; want the younger record alone, expiring at %s",
			recordRunsNumber, held, st.MultiKey, folded(st, "build"), folded(st, "lint"), st.ExpiresAt, newerPut.Add(time.Hour))
	}
	if version, _, _ := revisions.Revisions([]string{pair}); version == both {
		t.Fatalf("past the older record's MaxAge the version of #%s stayed %s, the version that names both records", recordRunsNumber, both)
	}
	if _, held := read("43"); !held {
		t.Fatal("a nanosecond short of its MaxAge the settler's read of #43 answered no record, want its record")
	}
	if version, _, _ := revisions.Revisions([]string{single}); version != written {
		t.Fatalf("a nanosecond short of its MaxAge the version of #43 moved from %s to %s", written, version)
	}

	fake.Set(alonePut.Add(time.Hour))
	if _, held := read("43"); held {
		t.Fatal("at its only record's MaxAge the settler's read of #43 answered a record, want none")
	}
	if version, _, _ := revisions.Revisions([]string{single}); version != unwritten {
		t.Fatalf("at its only record's MaxAge the version of #43 is %s, want %s, the version it had before the record was written", version, unwritten)
	}

	setMaxAge(t, conn, 30*time.Minute)
	testwait.Until(t, "the version of #"+recordRunsNumber+" to leave out its younger record, older than the bucket's shorter MaxAge", func() (string, bool) {
		version, _, _ := revisions.Revisions([]string{pair})
		return version, version == nonePair
	})

	setMaxAge(t, conn, 2*time.Hour)
	fake.Set(newerPut.Add(time.Hour + revisionsProbeEvery))
	if _, held := read("43"); !held {
		t.Fatal("past its old MaxAge but within the bucket's longer one the settler's read of #43 answered no record, want its record")
	}
}

// setMaxAge sets the CI bucket's MaxAge, as an operator's change of its TTL does.
func setMaxAge(t *testing.T, conn *natsgo.Conn, maxAge time.Duration) {
	t.Helper()
	js, err := conn.JetStream(testnats.MaxWait(t))
	if err != nil {
		t.Fatalf("open JetStream: %v", err)
	}
	info, err := js.StreamInfo("KV_" + bus.CIStateBucket)
	if err != nil {
		t.Fatalf("read the CI bucket's stream: %v", err)
	}
	config := info.Config
	config.MaxAge = maxAge
	if _, err := js.UpdateStream(&config); err != nil {
		t.Fatalf("set the CI bucket's MaxAge to %s: %v", maxAge, err)
	}
}

// A watch whose bucket is deleted and created again, with no connection event to tell it, reads
// unwatched until its scan of the new bucket attaches, and then answers the version of a watch that
// began on the new bucket, not its version of the old one, though the record's revision is 1 in
// both.
func TestRecordRevisionsStartOverOnABucketRecreatedWithNoConnectionEvent(t *testing.T) {
	url := testnats.URL(t)
	conn := testnats.Connect(t, url)
	key := RevisionKey(recordRunsOwner, recordRunsRepo, recordRunsNumber, recordRunsSHA)
	putFirst(t, ciBucketOn(t, conn), key)
	revisions := NewRecordRevisions(bustest.Client(t, url), clock.Real())
	held, release := holdRescan(t, revisions)
	runRevisions(t, revisions)
	old := testwait.Until(t, "the watch to attach", func() (string, bool) {
		version, _, watched := revisions.Revisions([]string{key})
		return version, watched
	})

	js, err := conn.JetStream(testnats.MaxWait(t))
	if err != nil {
		t.Fatalf("open JetStream: %v", err)
	}
	if err := js.DeleteKeyValue(bus.CIStateBucket); err != nil {
		t.Fatalf("delete the CI bucket: %v", err)
	}
	putFirst(t, testnats.RecreateKeyValue(t, js, ciBucketConfig()), key)
	testwait.Until(t, "the watch to read unwatched once its bucket is recreated", func() (struct{}, bool) {
		_, _, watched := revisions.Revisions(nil)
		return struct{}{}, !watched
	})
	testwait.Receive(t, "the watch's scan of the recreated bucket", held)
	if _, _, watched := revisions.Revisions([]string{key}); watched {
		t.Fatal("the watch read watched while its scan of the recreated bucket was held")
	}
	close(release)

	fresh := runRevisions(t, NewRecordRevisions(bustest.Client(t, url), clock.Real()))
	want := testwait.Until(t, "a watch that began on the recreated bucket to attach", func() (string, bool) {
		version, _, watched := fresh.Revisions([]string{key})
		return version, watched
	})
	if want == old {
		t.Fatalf("the recreated bucket's record answers %s, the version of the old bucket's", old)
	}
	testwait.Until(t, "the watch to answer the recreated bucket's version", func() (string, bool) {
		version, _, watched := revisions.Revisions([]string{key})
		return version, watched && version == want
	})
}

// A reconnect in place, on the same *nats.Conn, has the watch read unwatched until it has scanned
// the bucket again, and then watched at a later generation with the same version, since no record
// changed.
func TestRecordRevisionsScanAgainAfterAReconnectInPlace(t *testing.T) {
	url := testnats.URL(t)
	key := RevisionKey(recordRunsOwner, recordRunsRepo, recordRunsNumber, recordRunsSHA)
	putFirst(t, ciBucketOn(t, testnats.Connect(t, url)), key)
	client := bustest.Client(t, url)
	revisions := NewRecordRevisions(client, clock.Real())
	held, release := holdRescan(t, revisions)
	runRevisions(t, revisions)
	var attached uint64
	before := testwait.Until(t, "the watch to attach", func() (string, bool) {
		version, generation, watched := revisions.Revisions([]string{key})
		attached = generation
		return version, watched
	})

	connection := client.Connection()
	if err := connection.ForceReconnect(); err != nil {
		t.Fatalf("reconnect in place: %v", err)
	}
	testwait.Receive(t, "the watch's scan after the reconnect", held)
	if client.Connection() != connection {
		t.Fatal("the reconnect replaced the client's connection, want a reconnect in place")
	}
	if _, gap, watched := revisions.Revisions([]string{key}); watched || gap <= attached {
		t.Fatalf("while the scan after the reconnect was held the watch read generation %d, watched %t; want unwatched past %d", gap, watched, attached)
	}
	close(release)

	var generation uint64
	after := testwait.Until(t, "the watch to attach again after the reconnect", func() (string, bool) {
		version, sampled, watched := revisions.Revisions([]string{key})
		generation = sampled
		return version, watched
	})
	if generation <= attached || after != before {
		t.Fatalf("the watch attached again at generation %d with version %s; want past %d with %s, since no record changed", generation, after, attached, before)
	}
}

// runRevisions runs revisions' watch until t ends.
func runRevisions(t *testing.T, revisions *RecordRevisions) *RecordRevisions {
	t.Helper()
	ctx, stop := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() {
		defer close(done)
		revisions.Run(ctx)
	}()
	t.Cleanup(func() {
		stop()
		testwait.Receive(t, "the record revision watch to end", done)
	})
	return revisions
}

// holdRescan holds the second scan of revisions' watch, the first after the scan it attached with,
// once that scan has read every record: held is closed then, and the scan goes on once release is
// closed or t ends.
func holdRescan(t *testing.T, revisions *RecordRevisions) (held <-chan struct{}, release chan<- struct{}) {
	holding, releasing := make(chan struct{}), make(chan struct{})
	scans := 0
	revisions.attaching = func() {
		scans++
		if scans != 2 {
			return
		}
		close(holding)
		select {
		case <-releasing:
		case <-t.Context().Done():
		}
	}
	return holding, releasing
}

// caughtUp waits until revisions holds key's spellings, and each at the revision the bucket holds
// it at.
func caughtUp(t *testing.T, revisions *RecordRevisions, conn *natsgo.Conn, key string, spellings ...string) {
	t.Helper()
	want := make(map[string]uint64, len(spellings))
	for _, spelling := range spellings {
		want[spelling], _ = bucketEntry(t, conn, spelling)
	}
	testwait.Until(t, "the watch to hold each spelling of "+key+" at the bucket's revision", func() (struct{}, bool) {
		revisions.mu.Lock()
		defer revisions.mu.Unlock()
		held := revisions.revisions[key]
		if len(held) != len(want) {
			return struct{}{}, false
		}
		for spelling, revision := range want {
			if held[spelling].revision != revision {
				return struct{}{}, false
			}
		}
		return struct{}{}, true
	})
}

// bucketEntry is the revision and the put time of key's entry in the CI bucket.
func bucketEntry(t *testing.T, conn *natsgo.Conn, key string) (uint64, time.Time) {
	t.Helper()
	js, err := jetstream.New(conn)
	if err != nil {
		t.Fatalf("open JetStream: %v", err)
	}
	kv, err := js.KeyValue(testnats.Context(t), bus.CIStateBucket)
	if err != nil {
		t.Fatalf("open the CI bucket: %v", err)
	}
	entry, err := kv.Get(testnats.Context(t), key)
	if err != nil {
		t.Fatalf("read %s: %v", key, err)
	}
	return entry.Revision(), entry.Created()
}

func ciBucketConfig() *natsgo.KeyValueConfig {
	return &natsgo.KeyValueConfig{Bucket: bus.CIStateBucket, Replicas: 1, Storage: natsgo.FileStorage, TTL: time.Hour}
}

// ciBucketOn makes the CI bucket on conn as the listener does, with no store over it: the watch
// reads only the keys' metadata.
func ciBucketOn(t *testing.T, conn *natsgo.Conn) natsgo.KeyValue {
	t.Helper()
	return testnats.CreateKeyValueOn(t, conn, ciBucketConfig())
}

// putFirst puts key into kv as the bucket's first write, at revision 1.
func putFirst(t *testing.T, kv natsgo.KeyValue, key string) {
	t.Helper()
	if revision, err := kv.Put(key, []byte("{}")); err != nil || revision != 1 {
		t.Fatalf("put %s: revision %d (%v), want the bucket's first, 1", key, revision, err)
	}
}
