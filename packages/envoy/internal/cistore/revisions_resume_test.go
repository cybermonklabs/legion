//go:build testhooks

package cistore

import (
	"errors"
	"slices"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/bus/bustest"
	"github.com/sjawhar/envoy/internal/kvwatch"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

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
// When a purge takes those records before they reach the watch, nats.go hands it nothing more, so
// its read falls silent, and the watch reads again and attaches with the version a new watch answers.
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
			timers := clocktest.New(time.Now())
			retryOnly := func(armed []time.Time) bool { return len(armed) == 1 }
			var attempts, attachments atomic.Int64
			var endsMu sync.Mutex
			var ends []error
			revisions := NewRecordRevisions(client, timers)
			revisions.watching = func(uint64) { attempts.Add(1) }
			revisions.attaching = func() { attachments.Add(1) }
			revisions.ended = func(err error) {
				endsMu.Lock()
				defer endsMu.Unlock()
				ends = append(ends, err)
			}
			ended := func() []error {
				endsMu.Lock()
				defer endsMu.Unlock()
				return slices.Clone(ends)
			}
			runRevisions(t, revisions)
			sample := func() (uint64, bool) {
				_, generation, watched := revisions.Revisions(nil)
				return generation, watched
			}
			attached := untilWaitsEnd(t, timers, "the watch to attach", sample, retryOnly)
			initialAttachments := attachments.Load()

			proxy.Cut()
			testwait.Until(t, "the watch to detach", func() (struct{}, bool) {
				_, watched := sample()
				return struct{}{}, !watched
			})
			untilWaitsEnd(t, timers, "the watch to wait for its connection, its retry armed, while the proxy is cut", func() (struct{}, bool) {
				tries := ended()
				return struct{}{}, len(tries) > 0 && errors.Is(tries[len(tries)-1], errRevisionsNotConnected) && len(timers.Armed()) == 1
			}, retryOnly)
			put(keys[2])
			put(keys[3])
			third := proxy.WithholdDelivery("$KV."+bus.CIStateBucket+"."+keys[2], "")
			t.Cleanup(third.Release)
			again := proxy.Withhold("", `"opt_start_seq":1`)
			t.Cleanup(again.Release)
			reconnected := client.ConnectionChanged()
			proxy.Restore()
			testwait.Receive(t, "the client to hand on its reconnect", reconnected)
			untilWatchScans(t, timers, "the first consumer's delivery of the third record to be held", third.Held())
			testwait.Receive(t, "nats.go to make the consumer again from the stream's first sequence", again.Held())
			start := timers.Now()
			silenceAt := start.Add(kvwatch.BackoffScanIdleTimeout)
			timers.AwaitArmedAt(t, "the limit on the silence of the read that resumed", silenceAt)
			before, attempt := timers.Arms(), attempts.Load()
			fourth := proxy.WithholdDelivery("$KV."+bus.CIStateBucket+"."+keys[3], "")
			t.Cleanup(fourth.Release)
			again.Release()
			testwait.Receive(t, "the delivery of the fourth record by the consumer made again to be held", fourth.Held())
			testwait.Until(t, "the read to begin the limit on its silence again at the first two records and the early end-of-scan marker", func() (int, bool) {
				resets := timers.Arms() - before
				return resets, resets >= 3
			})
			timers.Advance(revisionsProbeEvery)
			armed := timers.AwaitArmedAt(t, "the next probe of the read that resumed after the early end-of-scan marker", start.Add(2*revisionsProbeEvery))
			if attempts.Load() != attempt {
				t.Fatal("the watch began again while the test counted the resets of the limit on its silence, so the resets need not be the early marker's")
			}
			if attachments.Load() != initialAttachments {
				t.Fatal("the watch tried to attach at the early end-of-scan marker, before it was handed the records written while it was away")
			}
			if len(armed) != 3 || !armed[1].Equal(silenceAt) {
				t.Fatalf("after the early end-of-scan marker the watch has timers at %v, want its probe, silence deadline at %v, and forget timer", armed, silenceAt)
			}
			changed := client.ConnectionChanged()
			if row.purged {
				js, err := conn.JetStream(testnats.MaxWait(t))
				if err != nil {
					t.Fatalf("open JetStream: %v", err)
				}
				if err := js.PurgeStream("KV_" + bus.CIStateBucket); err != nil {
					t.Fatalf("purge the CI bucket's stream: %v", err)
				}
				third.Drop()
				fourth.Drop()
				endsBefore := len(ended())
				timers.Set(silenceAt)
				retry := timers.AwaitArmedWhere(t, "the watch's retry after the silence deadline", func(armed []time.Time) bool {
					return retryOnly(armed) && armed[0].After(silenceAt) && !armed[0].After(silenceAt.Add(revisionsLastRetry))
				})[0]
				if got := ended()[endsBefore:]; len(got) != 1 || !errors.Is(got[0], kvwatch.ErrScanTimedOut) {
					t.Fatalf("the watch's tries ended with %v at the silence deadline, want one end, by the limit on its silence", got)
				}
				select {
				case <-changed:
					t.Fatal("the connection changed while the test waited for the watch to fall silent")
				default:
				}
				timers.Set(retry)
			} else {
				armsBefore := timers.Arms()
				third.Release()
				testwait.Until(t, "the read to begin the limit on its silence again at the third record", func() (int, bool) {
					resets := timers.Arms() - armsBefore
					return resets, resets >= 1
				})
				timers.Advance(revisionsProbeEvery)
				armed := timers.AwaitArmedAt(t, "the next probe of the read after the third record", start.Add(3*revisionsProbeEvery))
				if attempts.Load() != attempt || attachments.Load() != initialAttachments {
					t.Fatal("the watch began again or tried to attach at the third record, before it was handed the fourth")
				}
				if thirdAt := start.Add(revisionsProbeEvery + kvwatch.BackoffScanIdleTimeout); len(armed) != 3 || !armed[1].Equal(thirdAt) {
					t.Fatalf("after the third record the watch has timers at %v, want its probe, silence deadline at %v, and forget timer", armed, thirdAt)
				}
				fourth.Release()
			}
			var version string
			attachAgain := func() (uint64, bool) {
				sampled, generation, watched := revisions.Revisions(keys)
				version = sampled
				return generation, watched && generation > attached
			}
			var resumed uint64
			if row.purged {
				resumed = untilWaitsEnd(t, timers, "the watch to attach again", attachAgain, retryOnly)
			} else {
				resumed = testwait.Until(t, "the watch to attach again", attachAgain)
			}
			if armed := timers.Armed(); len(armed) != 2 {
				t.Fatalf("the attached watch has timers at %v, want only its probe and forget timers", armed)
			}
			fresh := runRevisions(t, NewRecordRevisions(bustest.Client(t, url), clock.Real()))
			want := testwait.Until(t, "a new watch to attach", func() (string, bool) {
				sampled, _, watched := fresh.Revisions(keys)
				return sampled, watched
			})
			if version != want {
				t.Fatalf("the watch attached again with version %s; want %s, a new watch's", version, want)
			}
			if row.purged {
				return
			}
			if attempts.Load() != attempt {
				t.Fatal("the watch began again before attaching with the late records")
			}

			if err := client.Connection().ForceReconnect(); err != nil {
				t.Fatalf("reconnect in place: %v", err)
			}
			untilWaitsEnd(t, timers, "the watch to attach after the next reconnect", func() (struct{}, bool) {
				if attempts.Load() <= attempt {
					return struct{}{}, false
				}
				generation, watched := sample()
				return struct{}{}, watched && generation > resumed
			}, retryOnly)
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
