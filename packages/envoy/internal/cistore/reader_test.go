package cistore_test

import (
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/cistore"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/logging"
	"github.com/sjawhar/envoy/internal/testnats"
)

// readerRig is one NATS server whose CI bucket the listener's own store opened (openListener, a
// bucket of an hour's MaxAge), with that store, which writes records as a webhook does
// (Store.Record), a writer, which writes them as Dispatch's reads of GitHub do (Writer), and the
// readers a test opens on it. Nothing in it holds a GitHub client: no read below can reach GitHub.
type readerRig struct {
	t      *testing.T
	conn   *natsgo.Conn
	store  *cistore.Store
	writer *cistore.Writer
}

func newReaderRig(t *testing.T) *readerRig {
	t.Helper()
	_, uri := testnats.Start(t)
	conn := testnats.Connect(t, uri)
	store := openListener(t, conn)
	t.Cleanup(store.StopWatch)
	writer, err := cistore.OpenWriter(conn, writerJS(t, conn), logging.New("writer"), cistore.NewVerifyWatch(logging.New("writer")))
	if err != nil {
		t.Fatalf("open the writer: %v", err)
	}
	return &readerRig{t: t, conn: conn, store: store, writer: writer}
}

// reader opens a reader of the bucket with opts.
func (r *readerRig) reader(opts ...cistore.ReaderOption) *cistore.Reader {
	r.t.Helper()
	reader, err := cistore.OpenReader(r.conn, writerJS(r.t, r.conn), opts...)
	if err != nil {
		r.t.Fatalf("open the reader: %v", err)
	}
	return reader
}

// writerWith opens another writer of the bucket with opts, as Dispatch's CI reconcile opens one
// with its rename pairs' aliases (cistore.WithWriterAliases).
func (r *readerRig) writerWith(opts ...cistore.WriterOption) *cistore.Writer {
	r.t.Helper()
	writer, err := cistore.OpenWriter(r.conn, writerJS(r.t, r.conn), logging.New("writer"), cistore.NewVerifyWatch(logging.New("writer")), opts...)
	if err != nil {
		r.t.Fatalf("open the writer: %v", err)
	}
	return writer
}

// readerHead is one pull request head a row writes and reads, under the owner and repository its
// record is keyed by.
type readerHead struct {
	owner, repo, number string
}

func (h readerHead) sha() string {
	return fmt.Sprintf("%040s", h.number)
}

func (h readerHead) key() string {
	return cistore.Key(h.owner, h.repo, h.number, h.sha())
}

// run is a check run of h as an observation carries it.
func (h readerHead) run(name string, id uint64, status, conclusion, observedAt string) contracts.CIObservation {
	return contracts.CIObservation{Owner: h.owner, Repo: h.repo, Number: h.number, SHA: h.sha(), CheckName: name,
		CheckRunID: id, URL: fmt.Sprintf("https://github.com/%s/%s/runs/%d", h.owner, h.repo, id),
		Status: status, Conclusion: conclusion, ObservedAt: observedAt}
}

// webhook records run as the listener's webhook route does, which marks the record.
func (r *readerRig) webhook(run contracts.CIObservation) {
	r.t.Helper()
	if err := r.store.Record(testnats.Context(r.t), run); err != nil {
		r.t.Fatalf("record %s/%s#%s's run %s as a webhook: %v", run.Owner, run.Repo, run.Number, run.CheckName, err)
	}
}

// read records runs as Dispatch's read of the head does, which leaves the record unmarked.
func (r *readerRig) read(runs ...contracts.CIObservation) {
	r.t.Helper()
	if _, err := r.writer.RecordRuns(testnats.Context(r.t), runs); err != nil {
		r.t.Fatalf("record %d runs as a read: %v", len(runs), err)
	}
}

// status records a commit status of h alone as Dispatch's read does, which leaves the record
// unmarked.
func (r *readerRig) status(h readerHead) {
	r.t.Helper()
	if _, err := r.writer.RecordStatus(testnats.Context(r.t), contracts.StatusObservation{Owner: h.owner, Repo: h.repo, Number: h.number,
		SHA: h.sha(), Context: "ci/preview", State: "success", CreatedAt: "2026-12-01T09:00:00Z"}); err != nil {
		r.t.Fatalf("record a commit status of %s/%s#%s: %v", h.owner, h.repo, h.number, err)
	}
}

// overflow writes check runs of h through the listener's store until the store refuses one past
// the record's bound, which writes the record marked overflowed (as record_bound_test.go does).
func (r *readerRig) overflow(h readerHead) {
	r.t.Helper()
	for i := range 200 {
		err := r.store.Record(testnats.Context(r.t), h.run(fmt.Sprintf("%s%04d", strings.Repeat("<", 2044), i), uint64(1000+i), "completed", "success", "2026-12-01T09:00:00Z"))
		if errors.Is(err, bus.ErrTooLarge) {
			return
		}
		if err != nil {
			r.t.Fatalf("record a run of %s/%s#%s: %v", h.owner, h.repo, h.number, err)
		}
	}
	r.t.Fatalf("200 runs of %s/%s#%s fit the record, want one refused past its bound", h.owner, h.repo, h.number)
}

// put writes value under h's key itself, a record no writer of this module writes.
func (r *readerRig) put(h readerHead, value string) {
	r.t.Helper()
	if _, err := ciBucket(r.t, r.conn).Put(testnats.Context(r.t), h.key(), []byte(value)); err != nil {
		r.t.Fatalf("put under %s: %v", h.key(), err)
	}
}

// stored is h's key's newest entry: its revision and when it was put.
func (r *readerRig) stored(h readerHead) (revision uint64, created time.Time) {
	r.t.Helper()
	entry, err := ciBucket(r.t, r.conn).Get(testnats.Context(r.t), h.key())
	if err != nil {
		r.t.Fatalf("read %s: %v", h.key(), err)
	}
	return entry.Revision(), entry.Created()
}

// settle claims and marks settled h's record, as the listener's summary loop does once it has
// published it (Store.ClaimSettlement, Store.MarkSettled): two writes of the record that change
// none of its runs and move its revision past every write before them.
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
	if _, claimed, err := r.store.ClaimSettlement(h.key(), st.Hash(), st.Generation, time.Now().UnixMilli(), 0); err != nil || !claimed {
		r.t.Fatalf("claim the settlement of %s: claimed %t (%v)", h.key(), claimed, err)
	}
	if marked, err := r.store.MarkSettled(h.key(), st.Generation); err != nil || !marked {
		r.t.Fatalf("mark %s settled: marked %t (%v)", h.key(), marked, err)
	}
}

// head reads h through reader, asked under owner/repo.
func (r *readerRig) head(reader *cistore.Reader, owner, repo string, h readerHead) (cistore.State, bool, error) {
	return reader.Head(testnats.Context(r.t), owner, repo, h.number, h.sha())
}

// runOf describes the run name a state holds, or says it holds none.
func runOf(st cistore.State, name string) string {
	check, held := st.Checks[name]
	if !held {
		return "no run of " + name
	}
	return fmt.Sprintf("run %d %s/%s", check.CheckRunID, check.Status, check.Conclusion)
}

// spellings are the two ways a row asks for acme/widgets: as Dispatch stores the repository,
// lower-cased, and as GitHub spells it.
var spellings = [][2]string{{"acme", "widgets"}, {"Acme", "Widgets"}}

// A reader opened for the check states settler (WithSettlerLookup) finds a head's record under any
// spelling of its repository's name that differs in case alone, asked under the lower-cased name
// Dispatch stores and under GitHub's, and folds every such record into one answer, without a
// GitHub client to call: a webhook's record under GitHub's case alone; an unmarked record of a
// commit status alone under the lower-cased name beside a webhook's record, and beside a record
// Dispatch's read recovered, whose runs it never hides; an older success under the lower-cased
// name that the listener settled after a newer failure under GitHub's, so the success has the
// higher revision, where the failure, the newer run, is the answer; one run copied under both
// names with no time, completed in one and in progress in the other, in both orders of revision,
// where the completed copy is the answer; and dotted names, whose keys write `.` as `=`, asked
// lower-cased. The reader opened with no option, the merge window's, keeps main's read of the one
// key the asked spelling builds, and finds nothing under the lower-cased name where the record is
// under GitHub's. It fails at main, which has no WithSettlerLookup, and where its reader is asked
// under the lower-cased name it answers absent.
func TestAReaderFindsARecordUnderGitHubsCaseWithoutCallingGitHub(t *testing.T) {
	r := newReaderRig(t)
	settler, window := r.reader(cistore.WithSettlerLookup(nil)), r.reader()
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
		{"a commit status alone under the lower-cased name beside a read's record", "73", spellings, func(n string) {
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

// A settler's reader tells a record that overflowed from a read that failed: an overflowed record
// answers an *cistore.OverflowError, which wraps cistore.ErrRecordOverflowed, while a record put
// under the head's key that names another head, and one that does not decode, answer an error
// that is no overflow. The overflow carries the expiry of every key the read matched, each its put
// plus the bucket's hour: alone, the overflowed key's for both and one key; beside a key of the
// other spelling put after it that holds a success, the overflowed key's first and the other's
// last, and several keys. Each is asked under the lower-cased name and under GitHub's. It fails at
// main, which has no ErrRecordOverflowed and answers one error for all three.
func TestAReaderTellsAnOverflowedRecordFromOneOfAnotherHead(t *testing.T) {
	r := newReaderRig(t)
	settler := r.reader(cistore.WithSettlerLookup(nil))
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

// Of a head's keys under two spellings of its repository, the writer's CarriesHead answers the
// newest put among the keys whose record carries the head, and HasRecord the newest put of any
// key, while a settler's reader answers the first key's expiry and the last's: an older webhook
// record under the lower-cased name beside a newer one under GitHub's answers the newer put, asked
// under either spelling, and expiries of the older and the newer put plus the bucket's hour; a
// webhook's record beside a newer record of a commit status alone, which carries nothing, answers
// the webhook record's put to CarriesHead and the newer put to HasRecord; dotted names, asked
// lower-cased, carry their head; and a head with no record carries nothing and has none. The
// writer's MaxAge is the bucket's hour. What the settler writes of these at its first start
// (pull_request_heads.ci_record_expires_at, and the mark it schedules at the first key's expiry)
// is the settler's test's. It fails at main, where CarriesHead reads the asked spelling's key
// alone and Carriage holds no time, and the writer has neither HasRecord nor MaxAge.
func TestCarriesHeadAndSettlerUseLatestCreatedAcrossSpellings(t *testing.T) {
	r := newReaderRig(t)
	settler := r.reader(cistore.WithSettlerLookup(nil))
	upper := func(number string) readerHead { return readerHead{"Acme", "Widgets", number} }
	lower := func(number string) readerHead { return readerHead{"acme", "widgets", number} }
	if maxAge, err := r.writer.MaxAge(); err != nil || maxAge != time.Hour {
		t.Fatalf("the writer's MaxAge = %s (%v), want the bucket's hour", maxAge, err)
	}

	r.webhook(lower("90").run("build", 7, "completed", "success", "2026-12-01T09:00:00Z"))
	_, older := r.stored(lower("90"))
	r.webhook(upper("90").run("lint", 9, "completed", "success", "2026-12-01T09:01:00Z"))
	_, newer := r.stored(upper("90"))
	r.webhook(lower("91").run("build", 7, "completed", "success", "2026-12-01T09:00:00Z"))
	_, carried := r.stored(lower("91"))
	r.status(upper("91"))
	_, statusOnly := r.stored(upper("91"))
	if !newer.After(older) || !statusOnly.After(carried) {
		t.Fatalf("the later puts (%s, %s) are not after the earlier ones (%s, %s)", newer, statusOnly, older, carried)
	}
	for _, row := range []struct {
		name             string
		number           string
		carried, created time.Time
	}{
		{"an older record beside a newer one", "90", newer, newer},
		{"a record beside a newer one that carries nothing", "91", carried, statusOnly},
	} {
		for _, asked := range spellings {
			carriage, err := r.writer.CarriesHead(asked[0], asked[1], row.number, readerHead{number: row.number}.sha())
			if err != nil || !carriage.Carried || !carriage.Created.Equal(row.carried) {
				t.Fatalf("%s: CarriesHead under %s/%s = %+v (%v), want carried, put at %s", row.name, asked[0], asked[1], carriage, err, row.carried)
			}
			exists, created, err := r.writer.HasRecord(testnats.Context(t), asked[0], asked[1], row.number, readerHead{number: row.number}.sha())
			if err != nil || !exists || !created.Equal(row.created) {
				t.Fatalf("%s: HasRecord under %s/%s = %t at %s (%v), want a record put at %s", row.name, asked[0], asked[1], exists, created, err, row.created)
			}
		}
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
		_, put := r.stored(h)
		carriage, err := r.writer.CarriesHead("acme", h.repo, h.number, h.sha())
		if err != nil || !carriage.Carried || !carriage.Created.Equal(put) {
			t.Fatalf("CarriesHead under acme/%s = %+v (%v), want carried, put at %s", h.repo, carriage, err, put)
		}
		if st, held, err := r.head(settler, "acme", h.repo, h); err != nil || !held || runOf(st, "build") != "run 7 completed/success" {
			t.Fatalf("the settler's reader under acme/%s answered %s, held %t (%v), want the success", h.repo, runOf(st, "build"), held, err)
		}
	}

	if carriage, err := r.writer.CarriesHead("acme", "widgets", "94", lower("94").sha()); err != nil || carriage != (cistore.Carriage{}) {
		t.Fatalf("CarriesHead of a head with no record = %+v (%v), want nothing carried", carriage, err)
	}
	if exists, created, err := r.writer.HasRecord(testnats.Context(t), "acme", "widgets", "94", lower("94").sha()); err != nil || exists || !created.IsZero() {
		t.Fatalf("HasRecord of a head with no record = %t at %s (%v), want none", exists, created, err)
	}
}

// aliasesOf answers each other name of a repository under pairs, each an old name and its new
// name in lower case, as refs.Renames.RepoAliases answers them: the old name of the pair whose new
// name is asked, and the new name of the pair whose old name is, compared without case.
func aliasesOf(pairs map[string]string) func(owner, repo string) []string {
	return func(owner, repo string) []string {
		var names []string
		for from, to := range pairs {
			switch strings.ToLower(owner + "/" + repo) {
			case to:
				names = append(names, from)
			case from:
				names = append(names, to)
			}
		}
		return names
	}
}

// A settler's reader finds a head's record stored under a repository's name from before a rename,
// through the aliases it was opened with (WithSettlerLookup), as refs.Renames.RepoAliases answers
// them: k3's success under acme/widgets alone, asked as acme/tools in either case, and a dotted
// name, Acme/old.repo, asked as acme/new.repo. A reader with no aliases, and the merge window's
// reader, find neither. It fails at main, which has no WithSettlerLookup.
func TestAReaderFindsARecordUnderARenamedRepositorysOldName(t *testing.T) {
	r := newReaderRig(t)
	aliases := aliasesOf(map[string]string{"acme/widgets": "acme/tools", "acme/old.repo": "acme/new.repo"})
	renamed, unaliased, window := r.reader(cistore.WithSettlerLookup(aliases)), r.reader(cistore.WithSettlerLookup(nil)), r.reader()
	r.webhook(readerHead{"acme", "widgets", "100"}.run("k3", 7, "completed", "success", "2026-12-01T09:00:00Z"))
	r.webhook(readerHead{"Acme", "old.repo", "101"}.run("k3", 8, "completed", "success", "2026-12-01T09:00:00Z"))
	for _, asked := range []readerHead{{"acme", "tools", "100"}, {"Acme", "Tools", "100"}, {"acme", "new.repo", "101"}} {
		st, held, err := r.head(renamed, asked.owner, asked.repo, asked)
		if err != nil || !held || !strings.Contains(runOf(st, "k3"), "completed/success") {
			t.Fatalf("the reader with aliases asked under %s/%s#%s answered %s, held %t (%v), want the success under the old name",
				asked.owner, asked.repo, asked.number, runOf(st, "k3"), held, err)
		}
		for name, other := range map[string]*cistore.Reader{"the reader with no aliases": unaliased, "the merge window's reader": window} {
			if _, held, err := r.head(other, asked.owner, asked.repo, asked); held || err != nil {
				t.Fatalf("%s asked under %s/%s#%s answered held %t (%v), want absent", name, asked.owner, asked.repo, asked.number, held, err)
			}
		}
	}
}

// A marked record of a finished run beside an unmarked record of a newer run of the same check
// still running, under the other spelling of the repository's name that differs in case alone, as
// a read written under that spelling leaves them, no longer carries the head (CarriesHead): the
// settler's reader folds the running run, and neither record is one the listener asks a read of,
// the marked one waiting on nothing and the unmarked one marked by no webhook. Asked under either
// spelling, CarriesHead answers nothing carried, no time and no overflow, while HasRecord still
// finds the unmarked record's newer put. Once a read writes the newer run completed into the
// unmarked record, the head is carried again at the marked record's put, not at the unmarked
// record's later one. Where the newer run still runs in a marked record, which the listener asks a
// read of, the head stays carried, at that record's put. The control is CarriesHead without the
// fold, which carries the head while the folded run still runs.
func TestCarriesHeadLeavesAHeadUncarriedWhileItsFoldedRunRunsInARecordNoListenerReads(t *testing.T) {
	r := newReaderRig(t)
	settler := r.reader(cistore.WithSettlerLookup(nil))
	upper := func(number string) readerHead { return readerHead{"Acme", "Widgets", number} }
	lower := func(number string) readerHead { return readerHead{"acme", "widgets", number} }

	r.webhook(upper("120").run("build", 7, "completed", "success", "2026-12-01T09:00:00Z"))
	_, carrierPut := r.stored(upper("120"))
	r.read(lower("120").run("build", 8, "in_progress", "", "2026-12-01T09:05:00Z"))
	_, runningPut := r.stored(lower("120"))
	for _, asked := range spellings {
		if st, held, err := r.head(settler, asked[0], asked[1], upper("120")); err != nil || !held || runOf(st, "build") != "run 8 in_progress/" {
			t.Fatalf("the settler's reader under %s/%s answered %s, held %t (%v), want the newer run still running",
				asked[0], asked[1], runOf(st, "build"), held, err)
		}
		if carriage, err := r.writer.CarriesHead(asked[0], asked[1], "120", upper("120").sha()); err != nil || carriage != (cistore.Carriage{}) {
			t.Fatalf("CarriesHead under %s/%s while the newer run runs in the unmarked record = %+v (%v), want nothing carried, no time and no overflow",
				asked[0], asked[1], carriage, err)
		}
		if exists, created, err := r.writer.HasRecord(testnats.Context(t), asked[0], asked[1], "120", upper("120").sha()); err != nil || !exists || !created.Equal(runningPut) {
			t.Fatalf("HasRecord under %s/%s = %t at %s (%v), want a record put at %s", asked[0], asked[1], exists, created, err, runningPut)
		}
	}

	r.read(lower("120").run("build", 8, "completed", "success", "2026-12-01T09:10:00Z"))
	if _, completedPut := r.stored(lower("120")); !completedPut.After(carrierPut) {
		t.Fatalf("the read of the completed run was put at %s, not after the marked record's put at %s", completedPut, carrierPut)
	}
	for _, asked := range spellings {
		if carriage, err := r.writer.CarriesHead(asked[0], asked[1], "120", upper("120").sha()); err != nil || !carriage.Carried || carriage.Overflowed || !carriage.Created.Equal(carrierPut) {
			t.Fatalf("CarriesHead under %s/%s once the newer run completed = %+v (%v), want carried at the marked record's put, %s",
				asked[0], asked[1], carriage, err, carrierPut)
		}
	}

	r.webhook(upper("121").run("build", 7, "completed", "success", "2026-12-01T09:00:00Z"))
	r.webhook(lower("121").run("build", 8, "in_progress", "", "2026-12-01T09:05:00Z"))
	_, waitingPut := r.stored(lower("121"))
	for _, asked := range spellings {
		if carriage, err := r.writer.CarriesHead(asked[0], asked[1], "121", upper("121").sha()); err != nil || !carriage.Carried || !carriage.Created.Equal(waitingPut) {
			t.Fatalf("CarriesHead under %s/%s while the newer run runs in a marked record = %+v (%v), want carried at that record's put, %s",
				asked[0], asked[1], carriage, err, waitingPut)
		}
	}
}

// A writer given a rename pair's aliases (WithWriterAliases), as refs.Renames.RepoAliases answers
// them, folds the head's records under the repository's old name beside those under the name
// asked, as the settler's reader opened with those aliases does: a
// marked record of a finished run under acme/tools beside an unmarked record of a newer run still
// running under acme/widgets, its name before the rename, no longer carries the head, asked under
// acme/tools in either case, until a read writes the newer run completed into the old name's
// record, after which the head is carried at the marked record's put. A writer with no aliases
// folds the spellings of the name asked alone and carries the head throughout. A record under the
// old name alone never carries the head and never says it overflowed: neither a marked record of a
// finished run, which the settler's reader holds, nor an overflowed record, which that reader
// answers as an overflow; and HasRecord, which reads the name asked alone, finds no record of
// either head. A marked waiting record under an alias can keep an existing case-domain carrier,
// but its later put never replaces that carrier's Created. The controls are a writer that ignores
// alias eligibility, and one that counts aliases as carriers too, which carries both alias-only
// heads and says the second overflowed.
func TestAWriterUsesAliasesForEffectiveWaitWithoutMakingThemCarriers(t *testing.T) {
	r := newReaderRig(t)
	aliases := aliasesOf(map[string]string{"acme/widgets": "acme/tools"})
	renamed, settler := r.writerWith(cistore.WithWriterAliases(aliases)), r.reader(cistore.WithSettlerLookup(aliases))
	current := func(number string) readerHead { return readerHead{"Acme", "Tools", number} }
	old := func(number string) readerHead { return readerHead{"acme", "widgets", number} }
	asked := [][2]string{{"acme", "tools"}, {"Acme", "Tools"}}

	r.webhook(current("130").run("build", 7, "completed", "success", "2026-12-01T09:00:00Z"))
	_, carrierPut := r.stored(current("130"))
	r.read(old("130").run("build", 8, "in_progress", "", "2026-12-01T09:05:00Z"))
	for _, name := range asked {
		if st, held, err := r.head(settler, name[0], name[1], current("130")); err != nil || !held || runOf(st, "build") != "run 8 in_progress/" {
			t.Fatalf("the settler's reader with the aliases under %s/%s answered %s, held %t (%v), want the newer run still running",
				name[0], name[1], runOf(st, "build"), held, err)
		}
		if carriage, err := renamed.CarriesHead(name[0], name[1], "130", current("130").sha()); err != nil || carriage != (cistore.Carriage{}) {
			t.Fatalf("the writer with the aliases under %s/%s while the newer run runs under the old name = %+v (%v), want nothing carried, no time and no overflow",
				name[0], name[1], carriage, err)
		}
		if carriage, err := r.writer.CarriesHead(name[0], name[1], "130", current("130").sha()); err != nil || !carriage.Carried || !carriage.Created.Equal(carrierPut) {
			t.Fatalf("the writer with no aliases under %s/%s = %+v (%v), want carried at the marked record's put, %s: it reads no old name",
				name[0], name[1], carriage, err, carrierPut)
		}
	}
	r.read(old("130").run("build", 8, "completed", "success", "2026-12-01T09:10:00Z"))
	if _, completedPut := r.stored(old("130")); !completedPut.After(carrierPut) {
		t.Fatalf("the read of the completed run was put at %s, not after the marked record's put at %s", completedPut, carrierPut)
	}
	for _, name := range asked {
		if carriage, err := renamed.CarriesHead(name[0], name[1], "130", current("130").sha()); err != nil || !carriage.Carried || carriage.Overflowed || !carriage.Created.Equal(carrierPut) {
			t.Fatalf("the writer with the aliases under %s/%s once the newer run completed = %+v (%v), want carried at the marked record's put, %s",
				name[0], name[1], carriage, err, carrierPut)
		}
	}

	r.webhook(old("131").run("build", 7, "completed", "success", "2026-12-01T09:00:00Z"))
	r.overflow(old("132"))
	for _, name := range asked {
		if st, held, err := r.head(settler, name[0], name[1], current("131")); err != nil || !held || runOf(st, "build") != "run 7 completed/success" {
			t.Fatalf("the settler's reader with the aliases under %s/%s answered %s, held %t (%v), want the old name's finished run",
				name[0], name[1], runOf(st, "build"), held, err)
		}
		if _, held, err := r.head(settler, name[0], name[1], current("132")); held || !errors.Is(err, cistore.ErrRecordOverflowed) {
			t.Fatalf("the settler's reader with the aliases under %s/%s answered held %t (%v), want the old name's overflow", name[0], name[1], held, err)
		}
		for _, number := range []string{"131", "132"} {
			if carriage, err := renamed.CarriesHead(name[0], name[1], number, current(number).sha()); err != nil || carriage != (cistore.Carriage{}) {
				t.Fatalf("the writer with the aliases under %s/%s#%s, whose records are under the old name alone, = %+v (%v), want nothing carried, no time and no overflow",
					name[0], name[1], number, carriage, err)
			}
			if exists, _, err := renamed.HasRecord(testnats.Context(t), name[0], name[1], number, current(number).sha()); err != nil || exists {
				t.Fatalf("HasRecord under %s/%s#%s = %t (%v), want no record under the name asked", name[0], name[1], number, exists, err)
			}
		}
	}

	r.webhook(current("133").run("build", 7, "completed", "success", "2026-12-01T09:00:00Z"))
	_, eligibleCarrierPut := r.stored(current("133"))
	r.read(readerHead{"acme", "tools", "133"}.run("build", 8, "in_progress", "", "2026-12-01T09:05:00Z"))
	r.webhook(old("133").run("build", 8, "in_progress", "", "2026-12-01T09:05:00Z"))
	_, aliasPut := r.stored(old("133"))
	if !aliasPut.After(eligibleCarrierPut) {
		t.Fatalf("the marked alias was put at %s, not after the case-domain carrier at %s", aliasPut, eligibleCarrierPut)
	}
	for _, name := range asked {
		if carriage, err := r.writer.CarriesHead(name[0], name[1], "133", current("133").sha()); err != nil || carriage != (cistore.Carriage{}) {
			t.Fatalf("the writer without aliases under %s/%s = %+v (%v), want uncarried: its running record is unmarked", name[0], name[1], carriage, err)
		}
		if carriage, err := renamed.CarriesHead(name[0], name[1], "133", current("133").sha()); err != nil || !carriage.Carried || carriage.Overflowed || !carriage.Created.Equal(eligibleCarrierPut) {
			t.Fatalf("the writer with aliases under %s/%s = %+v (%v), want carried at the case-domain carrier's put, %s: the marked alias supplies eligibility only",
				name[0], name[1], carriage, err, eligibleCarrierPut)
		}
	}
}
