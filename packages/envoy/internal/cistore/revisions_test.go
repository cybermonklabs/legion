package cistore

import (
	"context"
	"errors"
	"log/slog"
	"strconv"
	"strings"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/bus/bustest"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/kvwatch"
	"github.com/sjawhar/envoy/internal/logtest"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

func TestRecordRevisionsMoveWithEachWriteOfAHeadsRecords(t *testing.T) {
	t.Parallel()
	url := testnats.URL(t)
	s := openStore(t, bustest.Connect(t, url))
	ctx := context.Background()
	revisions := NewRecordRevisions(bustest.Client(t, url), clock.Real())
	key := RevisionKey(recordRunsOwner, recordRunsRepo, recordRunsNumber, recordRunsSHA)
	absent := RevisionKey(recordRunsOwner, recordRunsRepo, "43", recordRunsSHA)
	if _, _, watched := revisions.Revisions([]string{key}); watched {
		t.Fatal("the revisions read as watched before the watch ran")
	}
	if _, err := s.Record(ctx, suiteRun("test", 7, contracts.GithubActionsAppID, "100")); err != nil {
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
	if _, err := s.Record(ctx, suiteRun("lint", 8, contracts.GithubActionsAppID, "100")); err != nil {
		t.Fatalf("record a second run: %v", err)
	}
	after("the version to move with a write of the record")
	other := suiteRun("test", 9, contracts.GithubActionsAppID, "100")
	other.Owner, other.Repo = strings.ToUpper(recordRunsOwner), strings.ToUpper(recordRunsRepo)
	if _, err := s.Record(ctx, other); err != nil {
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
	t.Parallel()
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
		if _, err := s.Record(ctx, run); err != nil {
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
// leaves the younger record out of the version, and a longer one brings each record the old MaxAge
// left out, and the server still holds, back into the read and into the version. For
// revisionsProbeEvery after the watch reads a change, at a probe or when it attaches again after a
// reconnect in place, while the reader can still fold under the MaxAge it read before, no fence
// around its read stands; then a fence stands around the read of both records.
func TestRecordRevisionsAndTheSettlersReadLeaveOutARecordPastItsMaxAge(t *testing.T) {
	t.Parallel()
	url := testnats.URL(t)
	conn := bustest.Connect(t, url)
	s := openStore(t, conn)
	client := bustest.Client(t, url)
	fake, timers := clocktest.New(time.Now()), clocktest.New(time.Now())
	at := clocktest.WithNow(timers, fake.Now)
	revisions := NewRecordRevisions(client, at)
	rescan, rescanned := make(chan chan struct{}, 1), make(chan struct{}, 1)
	revisions.attaching = func() {
		select {
		case release := <-rescan:
			rescanned <- struct{}{}
			select {
			case <-release:
			case <-t.Context().Done():
			}
		default:
		}
	}
	runRevisions(t, revisions)
	reader, err := OpenReader(t.Context(), client.Connection(), client.JS(), WithSettlerLookup(), WithReaderClock(clocktest.WithNow(clock.Real(), fake.Now)))
	if err != nil {
		t.Fatalf("open the settler's reader: %v", err)
	}
	pair := RevisionKey(recordRunsOwner, recordRunsRepo, recordRunsNumber, recordRunsSHA)
	single := RevisionKey(recordRunsOwner, recordRunsRepo, "43", recordRunsSHA)
	unwritten := untilWatch(t, timers, "the watch to attach", func() (string, bool) {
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
		if _, err := s.Record(context.Background(), run); err != nil {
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
	probedMaxAge(t, timers, revisions, 30*time.Minute, 0)
	fake.Advance(revisionsProbeEvery)
	untilWatch(t, timers, "the version of #"+recordRunsNumber+" to leave out its younger record, older than the bucket's shorter MaxAge", func() (string, bool) {
		version, _, _ := revisions.Revisions([]string{pair})
		return version, version == nonePair
	})

	setMaxAge(t, conn, 2*time.Hour)
	probedMaxAge(t, timers, revisions, 2*time.Hour, 0)
	fake.Set(newerPut.Add(time.Hour + 2*revisionsProbeEvery))
	if _, held := read("43"); !held {
		t.Fatal("past its old MaxAge but within the bucket's longer one the settler's read of #43 answered no record, want its record")
	}
	for _, back := range []struct{ key, version string }{{single, written}, {pair, both}} {
		untilWatch(t, timers, "the version of "+back.key+" to name again the records the bucket's longer MaxAge keeps", func() (string, bool) {
			version, _, watched := revisions.Revisions([]string{back.key})
			return version, watched && version == back.version
		})
	}

	primed := fake.Now().Add(2 * revisionsProbeEvery)
	setMaxAge(t, conn, primed.Sub(olderPut))
	probedMaxAge(t, timers, revisions, primed.Sub(olderPut), 0)
	fake.Set(primed)
	if st, held := read(recordRunsNumber); !held || st.MultiKey || folded(st, "build") || !folded(st, "lint") {
		t.Fatalf("under a MaxAge that ends at the older record's put the settler's read of #%s answered held %t, several keys %t, build %t, lint %t; want the younger record alone",
			recordRunsNumber, held, st.MultiKey, folded(st, "build"), folded(st, "lint"))
	}
	revisions.mu.Lock()
	attached := revisions.generation
	revisions.mu.Unlock()
	setMaxAge(t, conn, 2*time.Hour)
	probedMaxAge(t, timers, revisions, 2*time.Hour, attached+2)
	fence := func() (State, string, bool) {
		_, before, watched := revisions.Revisions(nil)
		st, _ := read(recordRunsNumber)
		version, after, still := revisions.Revisions([]string{pair})
		return st, version, watched && still && after == before
	}
	if st, version, stands := fence(); stands && !folded(st, "build") {
		t.Fatalf("within %s of the longer MaxAge a fence stood at version %s around the settler's read of #%s, which left out the older record under the MaxAge the reader read before; both records are version %s",
			revisionsProbeEvery, version, recordRunsNumber, both)
	}
	fake.Set(primed.Add(revisionsProbeEvery - time.Nanosecond))
	if st, version, stands := fence(); stands && !folded(st, "build") {
		t.Fatalf("a nanosecond short of %s after the longer MaxAge a fence stood at version %s around the settler's read of #%s, which left out the older record",
			revisionsProbeEvery, version, recordRunsNumber)
	}
	fake.Set(primed.Add(revisionsProbeEvery))
	if st, version, stands := fence(); !stands || !folded(st, "build") || !folded(st, "lint") || version != both {
		t.Fatalf("%s after the longer MaxAge a fence around the settler's read of #%s stood %t at version %s with build %t and lint %t; want it to stand around both records at %s",
			revisionsProbeEvery, recordRunsNumber, stands, version, folded(st, "build"), folded(st, "lint"), both)
	}

	reprimed := fake.Now().Add(2 * revisionsProbeEvery)
	setMaxAge(t, conn, reprimed.Sub(olderPut))
	probedMaxAge(t, timers, revisions, reprimed.Sub(olderPut), 0)
	fake.Set(reprimed)
	if st, held := read(recordRunsNumber); !held || folded(st, "build") || !folded(st, "lint") {
		t.Fatalf("under a MaxAge that ends at the older record's put again the settler's read of #%s answered held %t, build %t, lint %t; want the younger record alone",
			recordRunsNumber, held, folded(st, "build"), folded(st, "lint"))
	}
	revisions.mu.Lock()
	attached = revisions.generation
	revisions.mu.Unlock()
	release := make(chan struct{})
	rescan <- release
	connection := client.Connection()
	if err := connection.ForceReconnect(); err != nil {
		t.Fatalf("reconnect in place: %v", err)
	}
	untilWatchScans(t, timers, "the watch's scan after the reconnect", rescanned)
	setMaxAge(t, conn, 2*time.Hour)
	close(release)
	probedMaxAge(t, timers, revisions, 2*time.Hour, attached+2)
	if client.Connection() != connection {
		t.Fatal("the reconnect replaced the client's connection, want a reconnect in place")
	}
	for _, short := range []time.Duration{0, revisionsProbeEvery - time.Nanosecond} {
		fake.Set(reprimed.Add(short))
		if st, version, stands := fence(); stands && !folded(st, "build") {
			t.Fatalf("%s after the watch attached again under the longer MaxAge a fence stood at version %s around the settler's read of #%s, which left out the older record under the MaxAge the reader read before the reconnect",
				short, version, recordRunsNumber)
		}
	}
	fake.Set(reprimed.Add(revisionsProbeEvery))
	if st, version, stands := fence(); !stands || !folded(st, "build") || !folded(st, "lint") || version != both {
		t.Fatalf("%s after the watch attached again a fence around the settler's read of #%s stood %t at version %s with build %t and lint %t; want it to stand around both records at %s",
			revisionsProbeEvery, recordRunsNumber, stands, version, folded(st, "build"), folded(st, "lint"), both)
	}
}

func probedMaxAge(t *testing.T, timers *clocktest.Fake, revisions *RecordRevisions, maxAge time.Duration, past uint64) {
	t.Helper()
	untilWatch(t, timers, "the watch to read the bucket's MaxAge "+maxAge.String()+" at generation "+strconv.FormatUint(past, 10)+" or later", func() (uint64, bool) {
		revisions.mu.Lock()
		defer revisions.mu.Unlock()
		return revisions.generation, revisions.watched && revisions.maxAge == maxAge && revisions.generation >= past
	})
}

// untilWatch ends each wait of the watches on timers, up to its longest wait between failed attempts,
// until read holds.
func untilWatch[T any](t *testing.T, timers *clocktest.Fake, what string, read func() (T, bool)) T {
	t.Helper()
	return untilWaitsEnd(t, timers, what, read, func([]time.Time) bool { return true })
}

// untilWatchScans ends only the waits between a watch's failed attempts until scans is sent to. A
// watch that is attached has two timers armed, and the end of its probe's wait could start the scan
// that the test expects from another cause.
func untilWatchScans(t *testing.T, timers *clocktest.Fake, what string, scans <-chan struct{}) {
	t.Helper()
	untilWaitsEnd(t, timers, what, func() (struct{}, bool) {
		select {
		case <-scans:
			return struct{}{}, true
		default:
			return struct{}{}, false
		}
	}, func(armed []time.Time) bool { return len(armed) == 1 })
}

func untilWaitsEnd[T any](t *testing.T, timers *clocktest.Fake, what string, read func() (T, bool), ends func(armed []time.Time) bool) T {
	t.Helper()
	endWait := func(now time.Time, armed []time.Time) (time.Time, bool) {
		if len(armed) == 0 || armed[0].After(now.Add(revisionsLastRetry)) || !ends(armed) {
			return now, false
		}
		return armed[0], true
	}
	return testwait.Until(t, what, func() (T, bool) {
		value, holds := read()
		if !holds {
			timers.AdvanceWhen(endWait)
		}
		return value, holds
	})
}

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
	t.Parallel()
	url := testnats.URL(t)
	conn := testnats.Connect(t, url)
	key := RevisionKey(recordRunsOwner, recordRunsRepo, recordRunsNumber, recordRunsSHA)
	putFirst(t, ciBucketOn(t, conn), key)
	timers := clocktest.New(time.Now())
	revisions := NewRecordRevisions(bustest.Client(t, url), timers)
	held, release := holdRescan(t, revisions)
	runRevisions(t, revisions)
	old := untilWatch(t, timers, "the watch to attach", func() (string, bool) {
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
	untilWatch(t, timers, "the watch to read unwatched once its bucket is recreated", func() (struct{}, bool) {
		_, _, watched := revisions.Revisions(nil)
		return struct{}{}, !watched
	})
	untilWatchScans(t, timers, "the watch's scan of the recreated bucket", held)
	if _, _, watched := revisions.Revisions([]string{key}); watched {
		t.Fatal("the watch read watched while its scan of the recreated bucket was held")
	}
	close(release)

	fresh := runRevisions(t, NewRecordRevisions(bustest.Client(t, url), timers))
	want := untilWatch(t, timers, "a watch that began on the recreated bucket to attach", func() (string, bool) {
		version, _, watched := fresh.Revisions([]string{key})
		return version, watched
	})
	if want == old {
		t.Fatalf("the recreated bucket's record answers %s, the version of the old bucket's", old)
	}
	untilWatch(t, timers, "the watch to answer the recreated bucket's version", func() (string, bool) {
		version, _, watched := revisions.Revisions([]string{key})
		return version, watched && version == want
	})
}

// A reconnect in place, on the same *nats.Conn, has the watch read unwatched until it has caught up
// with the bucket again, whether it resumed or read every record, and then watched at a later
// generation with the same version, since no record changed.
func TestRecordRevisionsReadUnwatchedUntilCaughtUpAfterAReconnectInPlace(t *testing.T) {
	t.Parallel()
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
	testwait.Receive(t, "the watch's catch-up after the reconnect", held)
	if client.Connection() != connection {
		t.Fatal("the reconnect replaced the client's connection, want a reconnect in place")
	}
	if _, gap, watched := revisions.Revisions([]string{key}); watched || gap <= attached {
		t.Fatalf("while the catch-up after the reconnect was held the watch read generation %d, watched %t; want unwatched past %d", gap, watched, attached)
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

// A reconnect in place, as natscred's keeper makes to renew a login before the hub ends it, does
// not have the watch read every record again: the watch it attaches with afterwards is handed no
// record it read before the reconnect, and answers the same version, since no record changed.
func TestRecordRevisionsReadNoRecordAgainAfterAReconnectInPlace(t *testing.T) {
	t.Parallel()
	url := testnats.URL(t)
	conn := testnats.Connect(t, url)
	bucket := ciBucketOn(t, conn)
	var keys []string
	for _, number := range []string{"42", "43", "44"} {
		key := RevisionKey(recordRunsOwner, recordRunsRepo, number, recordRunsSHA)
		if _, err := bucket.Put(key, []byte("{}")); err != nil {
			t.Fatalf("put %s: %v", key, err)
		}
		keys = append(keys, key)
	}
	client := bustest.Client(t, url)
	revisions := runRevisions(t, NewRecordRevisions(client, clock.Real()))
	var attached uint64
	before := testwait.Until(t, "the watch to attach", func() (string, bool) {
		version, generation, watched := revisions.Revisions(keys)
		attached = generation
		return version, watched
	})

	reconnected := time.Now()
	if err := client.Connection().ForceReconnect(); err != nil {
		t.Fatalf("reconnect in place: %v", err)
	}
	var generation uint64
	after := testwait.Until(t, "the watch to attach again after the reconnect", func() (string, bool) {
		version, sampled, watched := revisions.Revisions(keys)
		generation = sampled
		return version, watched && sampled > attached
	})
	if after != before {
		t.Fatalf("the watch attached again at generation %d with version %s; want %s, since no record changed", generation, after, before)
	}
	consumers := revisionConsumersSince(t, conn, reconnected)
	if len(consumers) != 1 {
		t.Fatalf("the bucket's stream holds %d metadata watches made after the reconnect; want the one the watch attached again with", len(consumers))
	}
	if handed := consumers[0].Delivered.Consumer; handed != 0 {
		t.Fatalf("the watch that attached again after the reconnect was handed %d records, and the bucket holds %d; want none, since none was written while the watch was away", handed, len(keys))
	}
}

// A watch that resumes after a reconnect in place is handed the records written while it was away,
// and only those, and follows the writes after it attached again.
func TestRecordRevisionsResumeWithTheRecordsWrittenWhileTheWatchWasAway(t *testing.T) {
	t.Parallel()
	url := testnats.URL(t)
	conn := testnats.Connect(t, url)
	bucket := ciBucketOn(t, conn)
	kept := RevisionKey(recordRunsOwner, recordRunsRepo, "42", recordRunsSHA)
	rewritten := RevisionKey(recordRunsOwner, recordRunsRepo, "43", recordRunsSHA)
	added := RevisionKey(recordRunsOwner, recordRunsRepo, "44", recordRunsSHA)
	for _, key := range []string{kept, rewritten} {
		if _, err := bucket.Put(key, []byte("{}")); err != nil {
			t.Fatalf("put %s: %v", key, err)
		}
	}
	client := bustest.Client(t, url)
	revisions := NewRecordRevisions(client, clock.Real())
	resumed := make(chan uint64, 1)
	revisions.watching = func(from uint64) {
		if from == 0 {
			return
		}
		for _, key := range []string{rewritten, added} {
			if _, err := bucket.Put(key, []byte(`{"away":true}`)); err != nil {
				t.Errorf("put %s while the watch is away: %v", key, err)
			}
		}
		select {
		case resumed <- from:
		default:
		}
	}
	runRevisions(t, revisions)
	sample := func(key string) (string, uint64, bool) { return revisions.Revisions([]string{key}) }
	var attached uint64
	testwait.Until(t, "the watch to attach", func() (struct{}, bool) {
		_, generation, watched := sample(kept)
		attached = generation
		return struct{}{}, watched
	})
	keptBefore, _, _ := sample(kept)
	rewrittenBefore, _, _ := sample(rewritten)

	reconnected := time.Now()
	if err := client.Connection().ForceReconnect(); err != nil {
		t.Fatalf("reconnect in place: %v", err)
	}
	if from := testwait.Receive(t, "the watch to resume after the reconnect", resumed); from != 3 {
		t.Fatalf("the watch resumed from revision %d; want 3, after the 2 it read", from)
	}
	testwait.Until(t, "the watch to attach again after the reconnect", func() (struct{}, bool) {
		_, generation, watched := sample(kept)
		return struct{}{}, watched && generation > attached
	})
	caughtUp(t, revisions, conn, rewritten, rewritten)
	caughtUp(t, revisions, conn, added, added)
	if keptAfter, _, _ := sample(kept); keptAfter != keptBefore {
		t.Fatalf("the record written before the reconnect alone reads version %s after it; want %s, since it was not written again", keptAfter, keptBefore)
	}
	if rewrittenAfter, _, _ := sample(rewritten); rewrittenAfter == rewrittenBefore {
		t.Fatalf("the record written again while the watch was away reads version %s, the one before; want another", rewrittenAfter)
	}
	consumers := revisionConsumersSince(t, conn, reconnected)
	if len(consumers) != 1 {
		t.Fatalf("the bucket's stream holds %d metadata watches made after the reconnect; want the one the watch resumed with", len(consumers))
	}
	if handed := consumers[0].Delivered.Consumer; handed != 2 {
		t.Fatalf("the watch that resumed was handed %d records; want the 2 written while it was away", handed)
	}

	if _, err := bucket.Put(kept, []byte(`{"after":true}`)); err != nil {
		t.Fatalf("put %s after the resume: %v", kept, err)
	}
	caughtUp(t, revisions, conn, kept, kept)
}

// A watch whose ordered consumer nats.go makes again before its first delivery attaches only once it
// was handed every record written while it was away. nats.go makes that consumer from the stream's
// first sequence and sends its end-of-scan marker once it delivered as many records as the first
// consumer had pending, so the marker comes before the records the first consumer was to deliver.
// A watch that attached at the marker would resume past those records after its next reconnect.
// When a purge takes those records before they reach the watch, nats.go hands it nothing more, and
// the watch reads again and attaches with the version a new watch answers.
func TestRecordRevisionsResumePastNoRecordAnEarlyEndOfScanMarkerLeftUnread(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name   string
		purged bool
	}{
		{name: "the records delivered later"},
		{name: "the records purged before they were delivered", purged: true},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			url := testnats.URL(t)
			conn := testnats.Connect(t, url)
			bucket := ciBucketOn(t, conn)
			var keys []string
			for _, number := range []string{"42", "43", "44", "45"} {
				keys = append(keys, RevisionKey(recordRunsOwner, recordRunsRepo, number, recordRunsSHA))
			}
			put := func(key string) {
				t.Helper()
				if _, err := bucket.Put(key, []byte("{}")); err != nil {
					t.Fatalf("put %s: %v", key, err)
				}
			}
			put(keys[0])
			put(keys[1])
			proxy := testnats.StartProxy(t, url)
			client := bustest.Client(t, proxy.URL())
			revisions := runRevisions(t, NewRecordRevisions(client, clock.Real()))
			sample := func() (uint64, bool) {
				_, generation, watched := revisions.Revisions(nil)
				return generation, watched
			}
			attached := testwait.Until(t, "the watch to attach", sample)

			proxy.Cut()
			testwait.Until(t, "the watch to detach", func() (struct{}, bool) {
				_, watched := sample()
				return struct{}{}, !watched
			})
			put(keys[2])
			put(keys[3])
			third := proxy.WithholdDelivery("$KV."+bus.CIStateBucket+"."+keys[2], "")
			t.Cleanup(third.Release)
			again := proxy.Withhold("", `"opt_start_seq":1`)
			t.Cleanup(again.Release)
			proxy.Restore()
			testwait.Receive(t, "the first consumer's delivery of the third record to be held", third.Held())
			testwait.Receive(t, "nats.go to make the consumer again from the stream's first sequence", again.Held())
			fourth := proxy.WithholdDelivery("$KV."+bus.CIStateBucket+"."+keys[3], "")
			t.Cleanup(fourth.Release)
			again.Release()
			testwait.Receive(t, "the delivery of the fourth record by the consumer made again to be held", fourth.Held())
			if row.purged {
				js, err := conn.JetStream(testnats.MaxWait(t))
				if err != nil {
					t.Fatalf("open JetStream: %v", err)
				}
				if err := js.PurgeStream("KV_" + bus.CIStateBucket); err != nil {
					t.Fatalf("purge the CI bucket's stream: %v", err)
				}
			}
			third.Drop()
			fourth.Drop()
			var version string
			resumed := testwait.Until(t, "the watch to attach again", func() (uint64, bool) {
				sampled, generation, watched := revisions.Revisions(keys)
				version = sampled
				return generation, watched && generation > attached
			})
			if row.purged {
				fresh := runRevisions(t, NewRecordRevisions(bustest.Client(t, url), clock.Real()))
				want := testwait.Until(t, "a new watch to attach", func() (string, bool) {
					sampled, _, watched := fresh.Revisions(keys)
					return sampled, watched
				})
				if version != want {
					t.Fatalf("the watch attached again with version %s; want %s, a new watch's", version, want)
				}
				return
			}

			if err := client.Connection().ForceReconnect(); err != nil {
				t.Fatalf("reconnect in place: %v", err)
			}
			testwait.Until(t, "the watch to attach after the next reconnect", func() (struct{}, bool) {
				generation, watched := sample()
				return struct{}{}, watched && generation > resumed
			})
			for _, key := range keys {
				caughtUp(t, revisions, conn, key, key)
			}
		})
	}
}

// A stream purged while the watch was away holds none of the records the watch read, so the watch
// answers the version a new watch answers, not one with the purged records: it reads every record
// again when the purge left the stream empty, and drops what it held below the stream's first
// sequence when a record was written after the purge.
func TestRecordRevisionsAnswerNoRecordPurgedWhileTheWatchWasAway(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name            string
		purged, written bool
	}{
		{name: "the control, not purged"},
		{name: "purged", purged: true},
		{name: "the control, written and not purged", written: true},
		{name: "purged and then written", purged: true, written: true},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			url := testnats.URL(t)
			conn := testnats.Connect(t, url)
			key := RevisionKey(recordRunsOwner, recordRunsRepo, recordRunsNumber, recordRunsSHA)
			later := RevisionKey(recordRunsOwner, recordRunsRepo, "43", recordRunsSHA)
			bucket := ciBucketOn(t, conn)
			putFirst(t, bucket, key)
			js, err := conn.JetStream(testnats.MaxWait(t))
			if err != nil {
				t.Fatalf("open JetStream: %v", err)
			}
			client := bustest.Client(t, url)
			revisions := NewRecordRevisions(client, clock.Real())
			resumed := make(chan struct{}, 1)
			revisions.watching = func(from uint64) {
				if from == 0 {
					return
				}
				if row.purged {
					if err := js.PurgeStream("KV_" + bus.CIStateBucket); err != nil {
						t.Errorf("purge the CI bucket's stream while the watch is away: %v", err)
					}
				}
				if row.written {
					if _, err := bucket.Put(later, []byte("{}")); err != nil {
						t.Errorf("put %s while the watch is away: %v", later, err)
					}
				}
				select {
				case resumed <- struct{}{}:
				default:
				}
			}
			runRevisions(t, revisions)
			keys := []string{key, later}
			attached := testwait.Until(t, "the watch to attach", func() (uint64, bool) {
				_, generation, watched := revisions.Revisions(keys)
				return generation, watched
			})

			if err := client.Connection().ForceReconnect(); err != nil {
				t.Fatalf("reconnect in place: %v", err)
			}
			testwait.Receive(t, "the watch to resume after the reconnect", resumed)
			after := testwait.Until(t, "the watch to attach again after the reconnect", func() (string, bool) {
				version, generation, watched := revisions.Revisions(keys)
				return version, watched && generation > attached
			})
			fresh := runRevisions(t, NewRecordRevisions(bustest.Client(t, url), clock.Real()))
			want := testwait.Until(t, "a new watch to attach", func() (string, bool) {
				version, _, watched := fresh.Revisions(keys)
				return version, watched
			})
			if after != want {
				info, err := js.StreamInfo("KV_" + bus.CIStateBucket)
				if err != nil {
					t.Fatalf("read the CI bucket's stream: %v", err)
				}
				t.Fatalf("the watch answers version %s after the reconnect; want %s, a new watch's (the stream holds %d messages, sequences %d to %d)",
					after, want, info.State.Msgs, info.State.FirstSeq, info.State.LastSeq)
			}
		})
	}
}

func revisionConsumersSince(t *testing.T, conn *natsgo.Conn, since time.Time) []*jetstream.ConsumerInfo {
	t.Helper()
	js, err := jetstream.New(conn)
	if err != nil {
		t.Fatalf("open JetStream: %v", err)
	}
	stream, err := js.Stream(testnats.Context(t), "KV_"+bus.CIStateBucket)
	if err != nil {
		t.Fatalf("open the CI bucket's stream: %v", err)
	}
	var made []*jetstream.ConsumerInfo
	listed := stream.ListConsumers(testnats.Context(t))
	for info := range listed.Info() {
		if info.Config.HeadersOnly && info.Created.After(since) {
			made = append(made, info)
		}
	}
	if err := listed.Err(); err != nil {
		t.Fatalf("list the CI bucket's consumers: %v", err)
	}
	return made
}

//nolint:paralleltest // it captures the process's default logger, whose records are every test's that logs meanwhile (logtest.SetDefault).
func TestRecordRevisionsWatchAgainOnceTheirFirstReadFallsSilent(t *testing.T) {
	logs := &logtest.Recorder{}
	logtest.SetDefault(t, logs)
	url := testnats.URL(t)
	conn := testnats.Connect(t, url)
	kv := ciBucketOn(t, conn)
	key := RevisionKey(recordRunsOwner, recordRunsRepo, recordRunsNumber, recordRunsSHA)
	putFirst(t, kv, key)
	creates := testnats.FollowConsumerCreates(t, conn, "KV_"+bus.CIStateBucket)
	relay := testnats.StartUnansweredRelayOn(t, url, "")
	relay.OvercountPending(true)
	timers := clocktest.New(time.Now())
	revisions := runRevisions(t, NewRecordRevisions(bustest.Client(t, relay.URL(), bustest.AnsweredOnTheWallClock(t)...), timers))
	awaitFirstEntry(t, timers)

	for n := range 2 {
		timers.Advance(kvwatch.BackoffScanIdleTimeout - 3*time.Second)
		putAnother(t, kv, n)
		timers.AwaitArmedAt(t, "the limit on the first read's silence, begun again at an entry,", timers.Now().Add(kvwatch.BackoffScanIdleTimeout))
	}
	if _, _, watched := revisions.Revisions(nil); watched {
		t.Fatal("the watch attached under a pending count that is too high, so the relay withheld no end marker")
	}
	if made, silences := creates.Take(t), silencesLogged(logs); len(made) != 1 || silences != 0 {
		t.Fatalf("while entries kept coming the watch made the consumers %+v and logged %d silences, want one consumer and none", made, silences)
	}

	relay.OvercountPending(false)
	timers.Advance(kvwatch.BackoffScanIdleTimeout)
	timers.AwaitArmedAt(t, "the silent watch's wait before the next one", timers.Now().Add(revisionsFirstRetry))
	timers.Advance(revisionsFirstRetry)
	testwait.Until(t, "the next watch to attach", func() (string, bool) {
		version, _, watched := revisions.Revisions([]string{key})
		return version, watched
	})
	if made, silences := creates.Take(t), silencesLogged(logs); len(made) != 1 || silences != 1 {
		t.Fatalf("after its silence the watch made the consumers %+v and logged %d silences, want one more consumer and one line", made, silences)
	}
}

func TestRecordRevisionsReadTheEntriesThatCameDuringASlowProbe(t *testing.T) {
	t.Parallel()
	url := testnats.URL(t)
	conn := testnats.Connect(t, url)
	kv := ciBucketOn(t, conn)
	putFirst(t, kv, RevisionKey(recordRunsOwner, recordRunsRepo, recordRunsNumber, recordRunsSHA))
	creates := testnats.FollowConsumerCreates(t, conn, "KV_"+bus.CIStateBucket)
	proxy := testnats.StartProxy(t, url)
	relay := testnats.StartUnansweredRelayOn(t, proxy.URL(), "")
	relay.OvercountPending(true)
	client := bustest.Client(t, relay.URL(), bustest.AnsweredOnTheWallClock(t)...)
	timers := clocktest.New(time.Now())
	runRevisions(t, NewRecordRevisions(client, timers))
	awaitFirstEntry(t, timers)

	for n := range 8 {
		probe := proxy.Withhold("$JS.API.STREAM.INFO.KV_"+bus.CIStateBucket, "")
		timers.Advance(revisionsProbeEvery)
		testwait.Receive(t, "the watch's probe of the stream", probe.Held())
		delivered := relay.Overcounted()
		putAnother(t, kv, n)
		testwait.Until(t, "the entry to reach the watch's connection", func() (int, bool) {
			now := relay.Overcounted()
			return now, now > delivered
		})
		if err := client.Connection().FlushWithContext(testnats.Context(t)); err != nil {
			t.Fatalf("flush the watch's connection: %v", err)
		}
		queued := make(chan struct{})
		if err := client.Connection().Barrier(func() { close(queued) }); err != nil {
			t.Fatalf("queue a barrier behind the entry: %v", err)
		}
		testwait.Receive(t, "the entry to be queued for the watch", queued)
		timers.Advance(kvwatch.BackoffScanIdleTimeout)
		probe.Release()
		timers.AwaitArmedAt(t, "the limit on the first read's silence, begun again at the entry that came during the probe,", timers.Now().Add(kvwatch.BackoffScanIdleTimeout))
	}
	if made := creates.Take(t); len(made) != 1 {
		t.Fatalf("the watch made the consumers %+v, want one: no read of it fell silent", made)
	}
}

func awaitFirstEntry(t *testing.T, timers *clocktest.Fake) {
	t.Helper()
	testwait.Until(t, "the watch to read its first entry (4 timers armed on the fake clock)", func() (int, bool) {
		arms := timers.Arms()
		return arms, arms >= 4
	})
}

func putAnother(t *testing.T, kv natsgo.KeyValue, n int) {
	t.Helper()
	key := RevisionKey(recordRunsOwner, recordRunsRepo, strconv.Itoa(100+n), recordRunsSHA)
	if _, err := kv.Put(key, []byte("{}")); err != nil {
		t.Fatalf("put %s: %v", key, err)
	}
}

func silencesLogged(logs *logtest.Recorder) int {
	silences := 0
	for _, record := range logs.Records() {
		record.Attrs(func(attr slog.Attr) bool {
			if err, ok := attr.Value.Any().(error); ok && errors.Is(err, kvwatch.ErrScanTimedOut) {
				silences++
			}
			return true
		})
	}
	return silences
}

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

func ciBucketOn(t *testing.T, conn *natsgo.Conn) natsgo.KeyValue {
	t.Helper()
	return testnats.CreateKeyValueOn(t, conn, ciBucketConfig())
}

func putFirst(t *testing.T, kv natsgo.KeyValue, key string) {
	t.Helper()
	if revision, err := kv.Put(key, []byte("{}")); err != nil || revision != 1 {
		t.Fatalf("put %s: revision %d (%v), want the bucket's first, 1", key, revision, err)
	}
}
