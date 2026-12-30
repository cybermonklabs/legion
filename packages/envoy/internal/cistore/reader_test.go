package cistore_test

import (
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"reflect"
	"strings"
	"sync"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/bus/bustest"
	"github.com/sjawhar/envoy/internal/cistore"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/logtest"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

type readerRig struct {
	t     *testing.T
	conn  *natsgo.Conn
	store *cistore.Store
}

func newReaderRig(t *testing.T) *readerRig {
	t.Helper()
	_, uri := testnats.Start(t)
	conn := testnats.Connect(t, uri)
	store := openListener(t, conn)
	t.Cleanup(store.StopWatch)
	return &readerRig{t: t, conn: conn, store: store}
}

func (r *readerRig) reader(opts ...cistore.ReaderOption) *cistore.Reader {
	r.t.Helper()
	js, err := r.conn.JetStream(testnats.MaxWait(r.t))
	if err != nil {
		r.t.Fatalf("jetstream: %v", err)
	}
	reader, err := cistore.OpenReader(r.conn, js, append([]cistore.ReaderOption{cistore.WithReaderClock(clocktest.TimeoutsAtGiveUp(r.t, clock.Real()))}, opts...)...)
	if err != nil {
		r.t.Fatalf("open the reader: %v", err)
	}
	return reader
}

type readerHead struct {
	owner, repo, number string
}

func (h readerHead) sha() string {
	return fmt.Sprintf("%040s", h.number)
}

func (h readerHead) key() string {
	return cistore.Key(h.owner, h.repo, h.number, h.sha())
}

func (h readerHead) run(name string, id uint64, status, conclusion, observedAt string) contracts.CIObservation {
	return contracts.CIObservation{Owner: h.owner, Repo: h.repo, Number: h.number, SHA: h.sha(), CheckName: name,
		CheckRunID: id, URL: fmt.Sprintf("https://github.com/%s/%s/runs/%d", h.owner, h.repo, id),
		Status: status, Conclusion: conclusion, ObservedAt: observedAt}
}

func (r *readerRig) webhook(run contracts.CIObservation) {
	r.t.Helper()
	if _, err := r.store.Record(testnats.Context(r.t), run); err != nil {
		r.t.Fatalf("record %s/%s#%s's run %s as a webhook: %v", run.Owner, run.Repo, run.Number, run.CheckName, err)
	}
}

func (r *readerRig) retain(h readerHead, record map[string]any) {
	r.t.Helper()
	record["owner"], record["repo"], record["number"], record["sha"] = h.owner, h.repo, h.number, h.sha()
	record["last_event_at"], record["schema"] = time.Now().UnixMilli(), 1
	value, err := json.Marshal(record)
	if err != nil {
		r.t.Fatalf("encode the record of %s/%s#%s: %v", h.owner, h.repo, h.number, err)
	}
	r.put(h, string(value))
}

func (r *readerRig) read(run contracts.CIObservation) {
	r.t.Helper()
	r.retain(readerHead{run.Owner, run.Repo, run.Number}, map[string]any{"checks": map[string]any{run.CheckName: map[string]any{
		"name": run.CheckName, "check_run_id": run.CheckRunID, "url": run.URL, "status": run.Status, "conclusion": run.Conclusion, "observed_at": run.ObservedAt,
	}}})
}

func (r *readerRig) status(h readerHead) {
	r.t.Helper()
	r.retain(h, map[string]any{"statuses": map[string]any{"ci/preview": map[string]any{
		"context": "ci/preview", "state": "success", "created_at": "2026-12-01T09:00:00Z",
	}}})
}

func (r *readerRig) overflow(h readerHead) {
	r.t.Helper()
	for i := range 200 {
		_, err := r.store.Record(testnats.Context(r.t), h.run(fmt.Sprintf("%s%04d", strings.Repeat("<", 2044), i), uint64(1000+i), "completed", "success", "2026-12-01T09:00:00Z"))
		if errors.Is(err, bus.ErrTooLarge) {
			return
		}
		if err != nil {
			r.t.Fatalf("record a run of %s/%s#%s: %v", h.owner, h.repo, h.number, err)
		}
	}
	r.t.Fatalf("200 runs of %s/%s#%s fit the record, want one refused past its bound", h.owner, h.repo, h.number)
}

func (r *readerRig) put(h readerHead, value string) {
	r.t.Helper()
	if _, err := ciBucket(r.t, r.conn).Put(testnats.Context(r.t), h.key(), []byte(value)); err != nil {
		r.t.Fatalf("put under %s: %v", h.key(), err)
	}
}

func (r *readerRig) stored(h readerHead) (revision uint64, created time.Time) {
	r.t.Helper()
	entry, err := ciBucket(r.t, r.conn).Get(testnats.Context(r.t), h.key())
	if err != nil {
		r.t.Fatalf("read %s: %v", h.key(), err)
	}
	return entry.Revision(), entry.Created()
}

func (r *readerRig) settle(h readerHead) {
	r.t.Helper()
	entry, err := ciBucket(r.t, r.conn).Get(testnats.Context(r.t), h.key())
	if err != nil {
		r.t.Fatalf("read %s: %v", h.key(), err)
	}
	var st cistore.State
	if err := json.Unmarshal(entry.Value(), &st); err != nil {
		r.t.Fatalf("decode %s: %v", h.key(), err)
	}
	claimed, ok, err := r.store.ClaimSettlement(h.key(), st.Hash(), st.Generation, time.Now().UnixMilli(), 0)
	if err != nil || !ok {
		r.t.Fatalf("claim the settlement of %s: claimed %t (%v)", h.key(), ok, err)
	}
	if marked, err := r.store.MarkSettled(h.key(), claimed); err != nil || !marked {
		r.t.Fatalf("mark %s settled: marked %t (%v)", h.key(), marked, err)
	}
}

func (r *readerRig) head(reader *cistore.Reader, owner, repo string, h readerHead) (cistore.State, bool, error) {
	return reader.Head(testnats.Context(r.t), owner, repo, h.number, h.sha())
}

func runOf(st cistore.State, name string) string {
	check, held := st.Checks[name]
	if !held {
		return "no run of " + name
	}
	return fmt.Sprintf("run %d %s/%s", check.CheckRunID, check.Status, check.Conclusion)
}

var spellings = [][2]string{{"acme", "widgets"}, {"Acme", "Widgets"}}

func missingBucketErrors(logs *logtest.Recorder) []string {
	named := []string{}
	for _, record := range logs.Records() {
		record.Attrs(func(attr slog.Attr) bool {
			if attr.Key == "error" && strings.HasPrefix(record.Message, "cistore: ") {
				named = append(named, attr.Value.String())
			}
			return true
		})
	}
	return named
}

func wantMissingBucketLines(t *testing.T, logs *logtest.Recorder, when string, want int) {
	t.Helper()
	const words = "KV_envoy_ci_state: bucket is missing; only `envoy-infra buckets create` creates it"
	named := missingBucketErrors(logs)
	if len(named) != want {
		t.Fatalf("%s: the reader wrote %d lines, want %d: %q", when, len(named), want, named)
	}
	for _, line := range named {
		if !strings.HasPrefix(line, words) {
			t.Fatalf("%s: a line says %q, want it to begin %q", when, line, words)
		}
	}
}

// TestAClientReaderNamesTheMissingBucketAtMostOnceAMinute: concurrent callers share one spacing of
// the line, a bind that times out neither writes it nor restarts the spacing, a bind that succeeds
// restarts it, and each caller gets the server's own answer.
//
//nolint:paralleltest // it captures the process's default logger, whose records are every test's that logs meanwhile (logtest.SetDefault).
func TestAClientReaderNamesTheMissingBucketAtMostOnceAMinute(t *testing.T) {
	logs := &logtest.Recorder{}
	logtest.SetDefault(t, logs)
	url := testnats.URL(t)
	js, err := testnats.Connect(t, url).JetStream(testnats.MaxWait(t))
	if err != nil {
		t.Fatalf("jetstream: %v", err)
	}
	proxy := testnats.StartProxy(t, url)
	client := bustest.Client(t, proxy.URL(), bus.WithRequestWait(time.Second), bus.WithEnvironment(testnats.SeedOnly("")))
	fake := clocktest.New(time.Now())
	reader := cistore.NewClientReader(client, cistore.WithReaderClock(fake))
	h := readerHead{"acme", "widgets", "7"}
	read := func() error {
		_, _, err := reader.Head(testnats.Context(t), h.owner, h.repo, h.number, h.sha())
		return err
	}
	readMissing := func() {
		t.Helper()
		err := testwait.Until(t, "a read that the server answers with no bucket", func() (error, bool) {
			err := read()
			return err, bus.BucketMissing(err)
		})
		if err.Error() != natsgo.ErrBucketNotFound.Error() {
			t.Fatalf("a read with the bucket missing = %q, want the server's answer %q", err, natsgo.ErrBucketNotFound)
		}
	}

	var callers sync.WaitGroup
	for range 8 {
		callers.Go(func() { _ = read() })
	}
	callers.Wait()
	readMissing()
	wantMissingBucketLines(t, logs, "nine reads at one moment", 1)
	fake.Advance(time.Minute)
	readMissing()
	wantMissingBucketLines(t, logs, "a minute after the first line", 1)
	fake.Advance(time.Nanosecond)
	readMissing()
	wantMissingBucketLines(t, logs, "past a minute after the first line", 2)

	held := proxy.Withhold("$JS.API.STREAM.INFO.KV_"+bus.CIStateBucket, "")
	t.Cleanup(held.Release)
	if err := read(); err == nil || bus.BucketMissing(err) {
		t.Fatalf("a read whose open the server never sees = %v, want its timeout", err)
	}
	held.Release()
	readMissing()
	wantMissingBucketLines(t, logs, "after a read that timed out", 2)

	if _, err := js.CreateKeyValue(&natsgo.KeyValueConfig{Bucket: bus.CIStateBucket}); err != nil {
		t.Fatalf("make the bucket: %v", err)
	}
	testwait.Until(t, "a read of the bucket once it is made", func() (error, bool) {
		err := read()
		return err, err == nil
	})
	if err := js.DeleteKeyValue(bus.CIStateBucket); err != nil {
		t.Fatalf("delete the bucket: %v", err)
	}
	bound := client.Connection()
	bound.Close()
	testwait.Until(t, "the client to serve on another connection", func() (string, bool) {
		conn := client.ConnectedConn()
		return fmt.Sprintf("%p, was %p", conn, bound), conn != nil && conn != bound
	})
	readMissing()
	wantMissingBucketLines(t, logs, "missing again after a bind that succeeded", 3)
}

//nolint:paralleltest // it captures the process's default logger, whose records are every test's that logs meanwhile (logtest.SetDefault).
func TestAClientReaderNamesNoOtherFailureAsTheMissingBucket(t *testing.T) {
	logs := &logtest.Recorder{}
	logtest.SetDefault(t, logs)
	lines := 0
	for _, row := range []struct {
		name    string
		client  func() *bus.Client
		missing bool
	}{
		{"no bucket, asked by a process that makes no store", func() *bus.Client {
			return bustest.Client(t, testnats.URL(t), bus.WithEnvironment(func(name string) (string, bool) {
				return "1", name == bus.StreamsOperatorMadeEnvVar
			}))
		}, true},
		{"a grant that refuses the open", func() *bus.Client {
			seed, public := testnats.User(t)
			url := testnats.StartNkeyDenied(t, public, "$JS.API.STREAM.INFO.KV_"+bus.CIStateBucket)
			return bustest.Client(t, url, bus.WithEnvironment(testnats.SeedOnly(seed)))
		}, false},
		{"no connection", func() *bus.Client {
			client := bustest.Client(t, testnats.URL(t), bus.WithEnvironment(testnats.SeedOnly("")))
			client.Close()
			return client
		}, false},
	} {
		h := readerHead{"acme", "widgets", "7"}
		_, _, err := cistore.NewClientReader(row.client()).Head(testnats.Context(t), h.owner, h.repo, h.number, h.sha())
		if err == nil || bus.BucketMissing(err) != row.missing {
			t.Fatalf("%s: a read = %v, want a failure that reads as a missing bucket: %t", row.name, err, row.missing)
		}
		if row.missing {
			lines++
		}
		wantMissingBucketLines(t, logs, row.name, lines)
	}
}

// If this test fails because it is brittle, delete it.
func TestAReaderFindsARecordUnderGitHubsCaseWithoutCallingGitHub(t *testing.T) {
	t.Parallel()
	r := newReaderRig(t)
	settler, window := r.reader(cistore.WithSettlerLookup()), r.reader()
	upper := func(number string) readerHead { return readerHead{"Acme", "Widgets", number} }
	lower := func(number string) readerHead { return readerHead{"acme", "widgets", number} }
	for _, row := range []struct {
		name     string
		number   string
		asked    [][2]string
		write    func(number string)
		want     string
		webhook  bool
		statuses int
		multiKey bool
	}{
		{"a webhook's record under GitHub's case alone", "71", spellings, func(n string) {
			r.webhook(upper(n).run("build", 7, "completed", "success", "2026-12-01T09:00:00Z"))
		}, "run 7 completed/success", true, 0, false},
		{"a commit status alone under the lower-cased name beside a webhook's record", "72", spellings, func(n string) {
			r.status(lower(n))
			r.webhook(upper(n).run("build", 7, "completed", "success", "2026-12-01T09:00:00Z"))
		}, "run 7 completed/success", true, 1, true},
		{"a commit status alone under the lower-cased name beside the release before's read of the head", "73", spellings, func(n string) {
			r.status(lower(n))
			r.read(upper(n).run("build", 7, "completed", "success", "2026-12-01T09:00:00Z"))
		}, "run 7 completed/success", false, 1, true},
		{"an older success settled after a newer failure", "74", spellings, func(n string) {
			r.webhook(lower(n).run("build", 7, "completed", "success", "2026-12-01T09:00:00Z"))
			r.webhook(upper(n).run("build", 8, "completed", "failure", "2026-12-01T09:05:00Z"))
			r.settle(lower(n))
			success, _ := r.stored(lower(n))
			failure, _ := r.stored(upper(n))
			if success <= failure {
				t.Fatalf("the settled success of #%s is at revision %d, not past the failure's %d", n, success, failure)
			}
		}, "run 8 completed/failure", true, 0, true},
		{"one run with no time, completed at the lower revision", "75", spellings, func(n string) {
			r.webhook(lower(n).run("build", 100, "completed", "success", ""))
			r.webhook(upper(n).run("build", 100, "in_progress", "", ""))
		}, "run 100 completed/success", true, 0, true},
		{"one run with no time, completed at the higher revision", "76", spellings, func(n string) {
			r.webhook(lower(n).run("build", 100, "in_progress", "", ""))
			r.webhook(upper(n).run("build", 100, "completed", "success", ""))
		}, "run 100 completed/success", true, 0, true},
		{"a dotted name", "77", [][2]string{{"acme", "example.repo"}, {"Acme", "example.repo"}}, func(n string) {
			r.webhook(readerHead{"Acme", "example.repo", n}.run("build", 7, "completed", "success", "2026-12-01T09:00:00Z"))
		}, "run 7 completed/success", true, 0, false},
		{"a name that begins with a dot", "78", [][2]string{{"acme", ".github"}, {"Acme", ".github"}}, func(n string) {
			r.webhook(readerHead{"Acme", ".github", n}.run("build", 7, "completed", "success", "2026-12-01T09:00:00Z"))
		}, "run 7 completed/success", true, 0, false},
	} {
		row.write(row.number)
		for _, asked := range row.asked {
			st, held, err := r.head(settler, asked[0], asked[1], readerHead{number: row.number})
			if err != nil || !held {
				t.Fatalf("%s: the settler's reader asked under %s/%s answered held %t (%v), want the record", row.name, asked[0], asked[1], held, err)
			}
			if got := runOf(st, "build"); got != row.want || st.Webhook != row.webhook || len(st.Statuses) != row.statuses || st.MultiKey != row.multiKey {
				t.Fatalf("%s: asked under %s/%s, the record holds %s, webhook %t, %d statuses, several keys %t; want %s, webhook %t, %d statuses, several keys %t",
					row.name, asked[0], asked[1], got, st.Webhook, len(st.Statuses), st.MultiKey, row.want, row.webhook, row.statuses, row.multiKey)
			}
			wantKeys := 1
			if row.multiKey {
				wantKeys++
			}
			if len(st.HeadRecords) != wantKeys {
				t.Errorf("%s: pre-fold listener records = %d, want %d", row.name, len(st.HeadRecords), wantKeys)
			}
		}
	}
	for _, asked := range []readerHead{{"acme", "widgets", "71"}, {"acme", "example.repo", "77"}, {"acme", ".github", "78"}} {
		if _, held, err := r.head(window, asked.owner, asked.repo, asked); held || err != nil {
			t.Fatalf("the merge window's reader asked under %s/%s#%s answered held %t (%v), want absent: it reads the asked spelling's key alone", asked.owner, asked.repo, asked.number, held, err)
		}
	}
	if st, held, err := r.head(window, "Acme", "Widgets", upper("71")); !held || err != nil || runOf(st, "build") != "run 7 completed/success" {
		t.Fatalf("the merge window's reader asked under GitHub's spelling answered %s, held %t (%v), want the record", runOf(st, "build"), held, err)
	}
}

func TestAReaderTellsAnOverflowedRecordFromOneOfAnotherHead(t *testing.T) {
	t.Parallel()
	r := newReaderRig(t)
	settler := r.reader(cistore.WithSettlerLookup())
	upper := func(number string) readerHead { return readerHead{"Acme", "Widgets", number} }
	lower := func(number string) readerHead { return readerHead{"acme", "widgets", number} }

	r.overflow(upper("80"))
	_, alone := r.stored(upper("80"))
	r.overflow(upper("81"))
	_, older := r.stored(upper("81"))
	r.webhook(lower("81").run("build", 7, "completed", "success", "2026-12-01T09:00:00Z"))
	_, newer := r.stored(lower("81"))
	if !newer.After(older) {
		t.Fatalf("the success of #81 was put at %s, not after the overflow at %s", newer, older)
	}
	for _, row := range []struct {
		name                 string
		number               string
		expires, lastExpires time.Time
		multiKey             bool
	}{
		{"an overflowed record alone", "80", alone.Add(time.Hour), alone.Add(time.Hour), false},
		{"an overflowed record beside a later success", "81", older.Add(time.Hour), newer.Add(time.Hour), true},
	} {
		for _, asked := range spellings {
			_, held, err := r.head(settler, asked[0], asked[1], readerHead{number: row.number})
			var overflow *cistore.OverflowError
			if held || !errors.Is(err, cistore.ErrRecordOverflowed) || !errors.As(err, &overflow) {
				t.Fatalf("%s: asked under %s/%s the reader answered held %t (%v), want an overflow", row.name, asked[0], asked[1], held, err)
			}
			if !overflow.ExpiresAt.Equal(row.expires) || !overflow.LastExpiresAt.Equal(row.lastExpires) || overflow.MultiKey != row.multiKey {
				t.Fatalf("%s: asked under %s/%s the overflow expires at %s and last at %s, several keys %t; want %s, %s and %t",
					row.name, asked[0], asked[1], overflow.ExpiresAt, overflow.LastExpiresAt, overflow.MultiKey, row.expires, row.lastExpires, row.multiKey)
			}
		}
	}

	r.put(upper("82"), `{"owner":"Acme","repo":"Widgets","number":"83","sha":"`+upper("83").sha()+`","checks":{},"suites":{}}`)
	r.put(upper("84"), `not a record`)
	for _, row := range []struct{ name, number string }{
		{"a record that names another head", "82"},
		{"a record that does not decode", "84"},
	} {
		for _, asked := range spellings {
			_, held, err := r.head(settler, asked[0], asked[1], readerHead{number: row.number})
			if held || err == nil || errors.Is(err, cistore.ErrRecordOverflowed) {
				t.Fatalf("%s: asked under %s/%s the reader answered held %t (%v), want a failed read that is no overflow", row.name, asked[0], asked[1], held, err)
			}
		}
	}
}

// If this test fails because it is brittle, delete it.
func TestTheSettlerUsesTheLatestPutAcrossSpellings(t *testing.T) {
	t.Parallel()
	r := newReaderRig(t)
	settler := r.reader(cistore.WithSettlerLookup())
	upper := func(number string) readerHead { return readerHead{"Acme", "Widgets", number} }
	lower := func(number string) readerHead { return readerHead{"acme", "widgets", number} }

	r.webhook(lower("90").run("build", 7, "completed", "success", "2026-12-01T09:00:00Z"))
	_, older := r.stored(lower("90"))
	r.webhook(upper("90").run("lint", 9, "completed", "success", "2026-12-01T09:01:00Z"))
	_, newer := r.stored(upper("90"))
	if !newer.After(older) {
		t.Fatalf("the later put (%s) is not after the earlier one (%s)", newer, older)
	}
	for _, asked := range spellings {
		st, held, err := r.head(settler, asked[0], asked[1], lower("90"))
		if err != nil || !held || !st.ExpiresAt.Equal(older.Add(time.Hour)) || !st.LastExpiresAt.Equal(newer.Add(time.Hour)) || !st.MultiKey {
			t.Fatalf("the settler's reader under %s/%s answered held %t (%v), expiring at %s and last at %s, several keys %t; want %s, %s and several",
				asked[0], asked[1], held, err, st.ExpiresAt, st.LastExpiresAt, st.MultiKey, older.Add(time.Hour), newer.Add(time.Hour))
		}
		if runOf(st, "build") != "run 7 completed/success" || runOf(st, "lint") != "run 9 completed/success" {
			t.Fatalf("the settler's reader under %s/%s holds %s and %s, want both runs", asked[0], asked[1], runOf(st, "build"), runOf(st, "lint"))
		}
	}

	for _, h := range []readerHead{{"Acme", "example.repo", "92"}, {"Acme", ".github", "93"}} {
		r.webhook(h.run("build", 7, "completed", "success", "2026-12-01T09:00:00Z"))
		if st, held, err := r.head(settler, "acme", h.repo, h); err != nil || !held || runOf(st, "build") != "run 7 completed/success" {
			t.Fatalf("the settler's reader under acme/%s answered %s, held %t (%v), want the success", h.repo, runOf(st, "build"), held, err)
		}
	}
}

// A record put the bucket's MaxAge ago is gone for the settler's reader while the server still holds
// it: the reader folds only the younger record beside it, and answers no record where it was the
// head's only one.
func TestTheSettlersReaderLeavesOutARecordPastItsMaxAge(t *testing.T) {
	t.Parallel()
	r := newReaderRig(t)
	fake := clocktest.New(time.Now())
	settler := r.reader(cistore.WithSettlerLookup(), cistore.WithReaderClock(clocktest.WithNow(clocktest.TimeoutsAtGiveUp(t, clock.Real()), fake.Now)))
	older, newer := readerHead{"acme", "widgets", "94"}, readerHead{"Acme", "Widgets", "94"}
	r.webhook(older.run("build", 7, "completed", "success", "2026-12-01T09:00:00Z"))
	_, olderPut := r.stored(older)
	r.webhook(newer.run("lint", 9, "completed", "success", "2026-12-01T09:01:00Z"))
	_, newerPut := r.stored(newer)
	for _, row := range []struct {
		name        string
		now         time.Time
		held        bool
		build, lint string
	}{
		{"a nanosecond short of the older record's MaxAge", olderPut.Add(time.Hour - time.Nanosecond), true, "run 7 completed/success", "run 9 completed/success"},
		{"at the older record's MaxAge", olderPut.Add(time.Hour), true, "no run of build", "run 9 completed/success"},
		{"at the younger record's MaxAge", newerPut.Add(time.Hour), false, "no run of build", "no run of lint"},
	} {
		fake.Set(row.now)
		st, held, err := r.head(settler, "acme", "widgets", older)
		if err != nil || held != row.held || runOf(st, "build") != row.build || runOf(st, "lint") != row.lint {
			t.Fatalf("%s the settler's reader answered held %t (%v), %s and %s; want held %t, %s and %s",
				row.name, held, err, runOf(st, "build"), runOf(st, "lint"), row.held, row.build, row.lint)
		}
	}
}

func TestTheFoldKeepsTheAppIDOfTwoCopiesOfARunInEitherOrder(t *testing.T) {
	t.Parallel()
	sha := strings.Repeat("a", 40)
	unnamed := cistore.Check{Name: "unit", CheckRunID: 9001, URL: "https://github.com/acme/widgets/runs/9001",
		Status: "completed", Conclusion: "success", ObservedAt: "2026-12-01T09:00:00Z"}
	named := unnamed
	named.AppID = "15368"
	dropped := cistore.State{Owner: "acme", Repo: "widgets", Number: "7", SHA: sha, Checks: map[string]cistore.Check{"unit": unnamed}}
	kept := cistore.State{Owner: "Acme", Repo: "Widgets", Number: "7", SHA: sha, Checks: map[string]cistore.Check{"unit": named}}
	for _, order := range [][]cistore.State{{dropped, kept}, {kept, dropped}} {
		if got := cistore.MergeStates(order...).Checks["unit"]; got != named {
			t.Fatalf("the fold of %s/%s then %s/%s keeps %+v, want the copy naming App %s, %+v",
				order[0].Owner, order[0].Repo, order[1].Owner, order[1].Repo, got, named.AppID, named)
		}
	}
}

// TestTheFoldKeepsEachRunAndEachSuitesFactsAndIsWholeOnlyWhereEachRecordIs: the fold of a head's
// records keeps every run of a name, the run of the highest id in Checks and every other run of
// every record in Runs, sorted by id, each run once; it keeps the facts of each suite any record
// holds, attempts merged by number, a start one record lacks taken from the other; and its runs are
// whole only where each record's are, whichever record comes first (cistore.MergeStates).
// The fold of two records of one head keeps the newest 100 attempts of a suite that their attempts
// together outnumber.
func TestTheFoldKeepsTheNewestHundredAttemptsOfTwoRecords(t *testing.T) {
	t.Parallel()
	sha := strings.Repeat("a", 40)
	attempts := func(from, to int) []cistore.Attempt {
		var out []cistore.Attempt
		for number := from; number <= to; number++ {
			out = append(out, cistore.Attempt{Number: number, StartedAt: fmt.Sprintf("2026-12-01T%02d:%02d:00Z", number/60, number%60)})
		}
		return out
	}
	lower := cistore.State{Owner: "acme", Repo: "widgets", Number: "7", SHA: sha,
		SuiteFacts: map[string]cistore.SuiteFacts{"100": {Event: "pull_request", Path: ".github/workflows/ci.yaml", RunID: "1", Attempts: attempts(1, 60)}}}
	upper := cistore.State{Owner: "Acme", Repo: "Widgets", Number: "7", SHA: sha,
		SuiteFacts: map[string]cistore.SuiteFacts{"100": {Event: "pull_request", Path: ".github/workflows/ci.yaml", RunID: "1", Attempts: attempts(61, 120)}}}
	for _, order := range [][]cistore.State{{lower, upper}, {upper, lower}} {
		if got, want := cistore.MergeStates(order...).SuiteFacts["100"].Attempts, attempts(21, 120); !reflect.DeepEqual(got, want) {
			t.Fatalf("the fold of %s/%s then %s/%s holds %d attempts from %+v, want the 100 from attempt 21", order[0].Owner, order[0].Repo, order[1].Owner, order[1].Repo, len(got), got[:1])
		}
	}
}

func TestTheFoldKeepsEachRunAndEachSuitesFactsAndIsWholeOnlyWhereEachRecordIs(t *testing.T) {
	t.Parallel()
	sha := strings.Repeat("a", 40)
	r10 := cistore.Check{Name: "unit", AppID: contracts.GithubActionsAppID, Status: "completed", Conclusion: "success", ObservedAt: "2026-12-01T09:00:00Z"}
	r20, r30 := r10, r10
	r10.CheckRunID, r20.CheckRunID, r30.CheckRunID = 10, 20, 30
	r10.SuiteID, r20.SuiteID, r30.SuiteID = "100", "200", "300"
	lower := cistore.State{Owner: "acme", Repo: "widgets", Number: "7", SHA: sha, RunsWhole: true,
		Checks: map[string]cistore.Check{"unit": r30},
		Runs:   map[string][]cistore.Check{"unit": {r10}},
		SuiteFacts: map[string]cistore.SuiteFacts{"100": {Event: "pull_request", Path: ".github/workflows/ci.yaml", RunID: "1",
			Attempts: []cistore.Attempt{{Number: 1, StartedAt: "2026-12-01T08:00:00Z"}, {Number: 2}}},
			"300": {Listed: true}}}
	upper := cistore.State{Owner: "Acme", Repo: "Widgets", Number: "7", SHA: sha,
		Checks: map[string]cistore.Check{"unit": r20},
		Runs:   map[string][]cistore.Check{"unit": {r10}},
		SuiteFacts: map[string]cistore.SuiteFacts{
			"100": {Event: "pull_request", Path: ".github/workflows/ci.yaml", RunID: "1",
				Attempts: []cistore.Attempt{{Number: 1, StartedAt: "2026-12-01T08:10:00Z"}, {Number: 2, StartedAt: "2026-12-01T08:30:00Z"}}},
			"200": {Listed: true},
			"300": {Event: "push", Path: ".github/workflows/push.yaml", RunID: "3"}}}
	wantFacts := map[string]cistore.SuiteFacts{
		"100": {Event: "pull_request", Path: ".github/workflows/ci.yaml", RunID: "1",
			Attempts: []cistore.Attempt{{Number: 1, StartedAt: "2026-12-01T08:00:00Z"}, {Number: 2, StartedAt: "2026-12-01T08:30:00Z"}}},
		"200": {Listed: true},
		"300": {Event: "push", Path: ".github/workflows/push.yaml", RunID: "3"}}
	for _, order := range [][]cistore.State{{lower, upper}, {upper, lower}} {
		folded := cistore.MergeStates(order...)
		if got := folded.Checks["unit"].CheckRunID; got != 30 {
			t.Fatalf("the fold of %s/%s then %s/%s holds run %d in Checks, want 30", order[0].Owner, order[0].Repo, order[1].Owner, order[1].Repo, got)
		}
		runs := folded.Runs["unit"]
		if len(runs) != 2 || runs[0] != r10 || runs[1] != r20 {
			t.Fatalf("the fold of %s/%s then %s/%s holds Runs %+v, want runs 10 and 20 with their suites", order[0].Owner, order[0].Repo, order[1].Owner, order[1].Repo, runs)
		}
		if !reflect.DeepEqual(folded.SuiteFacts, wantFacts) {
			t.Fatalf("the fold of %s/%s then %s/%s holds facts %+v, want %+v", order[0].Owner, order[0].Repo, order[1].Owner, order[1].Repo, folded.SuiteFacts, wantFacts)
		}
		if folded.RunsWhole {
			t.Fatalf("the fold of a whole record and one that is not reads whole")
		}
	}
	upper.RunsWhole = true
	if !cistore.MergeStates(lower, upper).RunsWhole {
		t.Fatal("the fold of two whole records does not read whole")
	}
}
