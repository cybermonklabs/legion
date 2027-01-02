//go:build testhooks

package cistore

import (
	"log/slog"
	"testing"
	"time"

	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/bus/bustest"
	"github.com/sjawhar/envoy/internal/kvwatch"
	"github.com/sjawhar/envoy/internal/kvwatch/kvwatchtest"
	"github.com/sjawhar/envoy/internal/logtest"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

const damagedRecord = `{"damaged":true}`

func unreadWarnings(logs *logtest.Recorder, key string) int {
	warned := 0
	for _, record := range logs.Records() {
		named := map[string]string{}
		record.Attrs(func(attr slog.Attr) bool {
			named[attr.Key] = attr.Value.String()
			return true
		})
		if record.Level == slog.LevelWarn && named["key"] == key && named["bucket"] == bus.CIStateBucket {
			warned++
		}
	}
	return warned
}

func TestRecordRevisionsAttachBesideADamagedRecord(t *testing.T) {
	keyOf := func(number string) string {
		return RevisionKey(recordRunsOwner, recordRunsRepo, number, recordRunsSHA)
	}
	first, second, damaged := [2]string{keyOf("41"), "{}"}, [2]string{keyOf("42"), "{}"}, [2]string{keyOf("43"), damagedRecord}
	for _, row := range []struct {
		name   string
		rows   [][2]string
		writes bool
	}{
		{name: "the newest record", rows: [][2]string{first, second, damaged}},
		{name: "an older record", rows: [][2]string{first, damaged, second}},
		{name: "an older record, while others are written", rows: [][2]string{first, damaged, second}, writes: true},
	} {
		t.Run(row.name, func(t *testing.T) {
			logs := &logtest.Recorder{}
			logtest.SetDefault(t, logs)
			conn := kvwatchtest.StartDamaged(t, *ciBucketConfig(), []string{damagedRecord}, row.rows...)
			js, err := conn.JetStream(testnats.MaxWait(t))
			if err != nil {
				t.Fatal(err)
			}
			bucket, err := js.KeyValue(bus.CIStateBucket)
			if err != nil {
				t.Fatal(err)
			}
			timers := clocktest.New(time.Now())
			revisions := runRevisions(t, NewRecordRevisions(bustest.Client(t, conn.ConnectedUrl(), bustest.AnsweredOnTheWallClock(t)...), timers))
			testwait.Until(t, "the watch to read both whole records (5 timers armed on the fake clock)", func() (int, bool) {
				arms := timers.Arms()
				return arms, arms >= 5
			})
			versionOf := func(keys ...string) (string, bool) {
				version, _, watched := revisions.Revisions(keys)
				return version, watched
			}
			if !row.writes {
				timers.Advance(kvwatch.BackoffScanIdleTimeout)
			}
			written := 0
			whole := testwait.Until(t, "the watch to attach", func() (string, bool) {
				if row.writes {
					putAnother(t, bucket, written)
					written++
				}
				return versionOf(first[0], second[0])
			})
			unread, watched := versionOf(damaged[0])
			if again, _ := versionOf(damaged[0]); watched || unread == "" || again != unread {
				t.Errorf("the damaged record's key answers the versions %q and %q, watched %t; want one version, unwatched", unread, again, watched)
			}
			if _, watched := versionOf(first[0], damaged[0]); watched {
				t.Error("a whole record's key beside the damaged one's reads watched, want it unwatched")
			}

			if _, err := bucket.Put(first[0], []byte(`{"again":true}`)); err != nil {
				t.Fatalf("write %s again: %v", first[0], err)
			}
			testwait.Until(t, "the watch to read the write of a whole record", func() (string, bool) {
				version, watched := versionOf(first[0], second[0])
				return version, watched && version != whole
			})
			timers.Advance(ciBucketConfig().TTL)
			testwait.Until(t, "the damaged record's key to read watched once the bucket's age limit has passed", func() (string, bool) {
				version, watched := versionOf(damaged[0])
				return version, watched && version != unread
			})
			if warned := unreadWarnings(logs, damaged[0]); warned != 1 {
				t.Errorf("the watch warned %d times of %s, want once", warned, damaged[0])
			}
		})
	}
}

func TestRecordRevisionsReadInFullOnceARecordWrittenWhileTheyWereAwayIsDamaged(t *testing.T) {
	logs := &logtest.Recorder{}
	logtest.SetDefault(t, logs)
	server, url := testnats.Start(t)
	bucket := ciBucketOn(t, testnats.Connect(t, url))
	kept, rewritten := RevisionKey(recordRunsOwner, recordRunsRepo, "42", recordRunsSHA), RevisionKey(recordRunsOwner, recordRunsRepo, "43", recordRunsSHA)
	put := func(key, value string) {
		t.Helper()
		if _, err := bucket.Put(key, []byte(value)); err != nil {
			t.Fatalf("put %s: %v", key, err)
		}
	}
	put(kept, "{}")
	put(rewritten, "{}")
	proxy := testnats.StartProxy(t, url)
	timers := clocktest.New(time.Now())
	revisions := runRevisions(t, NewRecordRevisions(bustest.Client(t, proxy.URL(), bustest.AnsweredOnTheWallClock(t)...), timers))
	versionOf := func(key string) (string, bool) {
		version, _, watched := revisions.Revisions([]string{key})
		return version, watched
	}
	keptBefore := untilWatch(t, timers, "the watch to attach", func() (string, bool) { return versionOf(kept) })
	rewrittenBefore, _ := versionOf(rewritten)

	away := func() {
		t.Helper()
		proxy.Cut()
		testwait.Until(t, "the watch's connection to end", func() (int, bool) {
			connz, err := server.Connz()
			if err != nil {
				t.Fatal(err)
			}
			named := 0
			for _, client := range connz.Conns {
				if client.Name != "" {
					named++
				}
			}
			_, watched := versionOf(kept)
			return named, named == 0 && !watched
		})
	}
	away()
	put(rewritten, damagedRecord)
	put(RevisionKey(recordRunsOwner, recordRunsRepo, "44", recordRunsSHA), "{}")
	server.FlipStored(t, "KV_"+bus.CIStateBucket, []byte(damagedRecord))
	proxy.Restore()

	if version := untilWatch(t, timers, "the watch to attach again", func() (string, bool) { return versionOf(kept) }); version != keptBefore {
		t.Errorf("the record that was not written again reads version %s, want %s", version, keptBefore)
	}
	unread, watched := versionOf(rewritten)
	if watched || unread == "" || unread == rewrittenBefore {
		t.Errorf("the record written again and damaged reads version %q, watched %t; want another than %q, unwatched", unread, watched, rewrittenBefore)
	}

	away()
	revisions.mu.Lock()
	revisions.resumable = false
	revisions.mu.Unlock()
	proxy.Restore()
	untilWatch(t, timers, "the watch to attach after one more full read", func() (string, bool) { return versionOf(kept) })
	if version, watched := versionOf(rewritten); watched || version == "" {
		t.Errorf("after one more full read the damaged record reads version %q, watched %t; want one, unwatched", version, watched)
	}
	if warned := unreadWarnings(logs, rewritten); warned != 1 {
		t.Errorf("two full reads warned %d times of %s, want once", warned, rewritten)
	}

	away()
	server.FlipStored(t, "KV_"+bus.CIStateBucket, []byte(damagedRecord))
	proxy.Restore()
	untilWatch(t, timers, "the watch to attach once the record is whole", func() (string, bool) { return versionOf(kept) })
	bucket = ciBucketOn(t, testnats.Connect(t, server.URL()))
	put(rewritten, "{}")
	testwait.Until(t, "the record to read watched again, under a version that it never had", func() (string, bool) {
		version, watched := versionOf(rewritten)
		return version, watched && version != unread && version != rewrittenBefore
	})
}
