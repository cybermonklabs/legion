package cistore_test

import (
	"errors"
	"fmt"
	"reflect"
	"strings"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/cistore"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/testnats"
)

// readerRig is one NATS server whose CI bucket the listener's own store opened (openListener, a
// bucket of an hour's MaxAge), with that store, which writes records as a webhook does
// (Store.Record), and the readers a test opens on it. A record no store of this module writes is
// put into the bucket raw (put). Nothing in it holds a GitHub client: no read below can reach
// GitHub.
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

// reader opens a reader of the bucket, on a legacy JetStream context whose requests wait as long as
// testnats.MaxWait says, so a KV call of the reader's that takes no context is answered late on a
// loaded machine rather than failed.
func (r *readerRig) reader() *cistore.Reader {
	r.t.Helper()
	js, err := r.conn.JetStream(testnats.MaxWait(r.t))
	if err != nil {
		r.t.Fatalf("jetstream: %v", err)
	}
	reader, err := cistore.OpenReader(r.conn, js)
	if err != nil {
		r.t.Fatalf("open the reader: %v", err)
	}
	return reader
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

// webhook records run as the listener's webhook route does.
func (r *readerRig) webhook(run contracts.CIObservation) {
	r.t.Helper()
	if err := r.store.Record(testnats.Context(r.t), run); err != nil {
		r.t.Fatalf("record %s/%s#%s's run %s as a webhook: %v", run.Owner, run.Repo, run.Number, run.CheckName, err)
	}
}

// putRuns puts runs of one head as a record of its own that holds them alone (putRecord).
func (r *readerRig) putRuns(runs ...contracts.CIObservation) {
	r.t.Helper()
	checks := map[string]any{}
	for _, run := range runs {
		checks[run.CheckName] = map[string]any{"name": run.CheckName, "check_run_id": run.CheckRunID, "url": run.URL,
			"status": run.Status, "conclusion": run.Conclusion, "observed_at": run.ObservedAt}
	}
	r.putRecord(readerHead{runs[0].Owner, runs[0].Repo, runs[0].Number}, checks, nil)
}

// putStatus puts a commit status of h as a record of its own that holds it alone (putRecord).
func (r *readerRig) putStatus(h readerHead) {
	r.t.Helper()
	r.putRecord(h, map[string]any{}, map[string]any{"ci/preview": map[string]any{"context": "ci/preview", "state": "success",
		"created_at": "2026-12-01T09:00:00Z", "url": "", "description": "", "observed_at": time.Now().UnixMilli()}})
}

// putRecord puts h's record holding checks and statuses as its JSON, raw, under h's key (put):
// unsettled, at generation 1, its last event now, and with no statuses field where it holds none.
func (r *readerRig) putRecord(h readerHead, checks, statuses map[string]any) {
	r.t.Helper()
	record := map[string]any{"owner": h.owner, "repo": h.repo, "number": h.number, "sha": h.sha(), "checks": checks, "suites": map[string]any{},
		"last_event_at": time.Now().UnixMilli(), "generation": 1, "emitted_count": 0, "settled_emitted": false, "schema": 1}
	if len(statuses) > 0 {
		record["statuses"] = statuses
	}
	value, err := json.Marshal(record)
	if err != nil {
		r.t.Fatalf("encode the record of %s: %v", h.key(), err)
	}
	r.put(h, string(value))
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

// A reader reads the one key the asked spelling of a head builds: a record under GitHub's case is
// found asked under that case and is absent asked under the lower-cased name, dotted names and a
// name that begins with a dot alike. A record under the head's key that names another head, one
// that does not decode and one that overflowed are each a failed read, never the record or an
// absent one. Mutants: Head reading every spelling's key (the lower-cased asks find the records;
// fails); the identity check dropped (the record naming #83 is answered; fails).
func TestAReaderReadsTheOneKeyTheAskedSpellingBuilds(t *testing.T) {
	r := newReaderRig(t)
	reader := r.reader()
	upper := readerHead{"Acme", "Widgets", "71"}
	r.webhook(upper.run("build", 7, "completed", "success", "2026-12-01T09:00:00Z"))
	for _, h := range []readerHead{{"Acme", "example.repo", "77"}, {"Acme", ".github", "78"}} {
		r.webhook(h.run("build", 7, "completed", "success", "2026-12-01T09:00:00Z"))
	}
	for _, asked := range []readerHead{{"acme", "widgets", "71"}, {"acme", "example.repo", "77"}, {"acme", ".github", "78"}} {
		if _, held, err := r.head(reader, asked.owner, asked.repo, asked); held || err != nil {
			t.Fatalf("the reader asked under %s/%s#%s answered held %t (%v), want absent: it reads the asked spelling's key alone", asked.owner, asked.repo, asked.number, held, err)
		}
	}
	if st, held, err := r.head(reader, "Acme", "Widgets", upper); !held || err != nil || runOf(st, "build") != "run 7 completed/success" {
		t.Fatalf("the reader asked under GitHub's spelling answered %s, held %t (%v), want the record", runOf(st, "build"), held, err)
	}

	named := readerHead{"Acme", "Widgets", "82"}
	r.put(named, `{"owner":"Acme","repo":"Widgets","number":"83","sha":"`+readerHead{"Acme", "Widgets", "83"}.sha()+`","checks":{},"suites":{}}`)
	undecodable := readerHead{"Acme", "Widgets", "84"}
	r.put(undecodable, `not a record`)
	overflowed := readerHead{"Acme", "Widgets", "80"}
	r.overflow(overflowed)
	for _, row := range []struct {
		name string
		head readerHead
	}{
		{"a record that names another head", named},
		{"a record that does not decode", undecodable},
		{"a record that overflowed", overflowed},
	} {
		if _, held, err := r.head(reader, row.head.owner, row.head.repo, row.head); held || err == nil {
			t.Fatalf("%s: the reader answered held %t (%v), want a failed read", row.name, held, err)
		}
	}
}

// TestTheFoldKeepsTheAppIDOfTwoCopiesOfARunInEitherOrder: two records' copies of one run that
// differ in the App id alone, one naming it and one written by a writer that drops it, fold to the
// copy that names the App whichever record comes first (cistore.MergeStates).
func TestTheFoldKeepsTheAppIDOfTwoCopiesOfARunInEitherOrder(t *testing.T) {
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
