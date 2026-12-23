package cistore_test

import (
	"encoding/json"
	"fmt"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/cistore"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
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

// status records a commit status of h through the listener's store, as its status route does, and
// answers how many records it wrote: the store writes a status only into the records its copy
// already holds of h's commit.
func (r *readerRig) status(h readerHead) int {
	r.t.Helper()
	records, err := r.store.RecordStatusHeld(testnats.Context(r.t), contracts.StatusObservation{Owner: h.owner, Repo: h.repo, Number: h.number,
		SHA: h.sha(), Context: "ci/preview", State: "success", CreatedAt: "2026-12-01T09:00:00Z"})
	if err != nil {
		r.t.Fatalf("record a commit status of %s/%s#%s: %v", h.owner, h.repo, h.number, err)
	}
	return records
}

// stored is the bucket's revision and put time of h's record.
func (r *readerRig) stored(h readerHead) (revision uint64, created time.Time) {
	r.t.Helper()
	entry, err := ciBucket(r.t, r.conn).Get(testnats.Context(r.t), h.key())
	if err != nil {
		r.t.Fatalf("read %s: %v", h.key(), err)
	}
	return entry.Revision(), entry.Created()
}

// put writes value under h's key itself, as a record the bucket kept from a writer of an older
// build is held there.
func (r *readerRig) put(h readerHead, value string) {
	r.t.Helper()
	if _, err := ciBucket(r.t, r.conn).Put(testnats.Context(r.t), h.key(), []byte(value)); err != nil {
		r.t.Fatalf("put under %s: %v", h.key(), err)
	}
}

// requireRecords fails the test unless the bucket holds a record under each of heads' keys.
func (r *readerRig) requireRecords(heads ...readerHead) {
	r.t.Helper()
	for _, h := range heads {
		if _, err := ciBucket(r.t, r.conn).Get(testnats.Context(r.t), h.key()); err != nil {
			r.t.Fatalf("the bucket holds no record under %s: %v", h.key(), err)
		}
	}
}

// settle claims h's settlement and marks it settled through the listener's store, as the
// listener's settler does once it publishes.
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

// head reads h through reader, asked under owner/repo.
func (r *readerRig) head(reader *cistore.Reader, owner, repo string, h readerHead) (cistore.State, bool, error) {
	return reader.Head(testnats.Context(r.t), owner, repo, h.number, h.sha())
}

// fold is the fold (cistore.MergeStates) of the records reader finds of pull request number at its
// head under each of asked, and how many records it found.
func (r *readerRig) fold(reader *cistore.Reader, number string, asked [][2]string) (cistore.State, int) {
	r.t.Helper()
	var records []cistore.State
	for _, spelling := range asked {
		st, held, err := r.head(reader, spelling[0], spelling[1], readerHead{number: number})
		if err != nil {
			r.t.Fatalf("read #%s under %s/%s: %v", number, spelling[0], spelling[1], err)
		}
		if held {
			records = append(records, st)
		}
	}
	return cistore.MergeStates(records...), len(records)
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

// A reader reads the one key the asked spelling of a head's repository builds, without a GitHub
// client to call, and the fold of what it reads under each spelling of the name that differs in
// case alone (cistore.MergeStates), the lower-cased name Dispatch stores and GitHub's, is one
// answer in either order of the spellings: a webhook's record under GitHub's case alone; a record
// of a commit status alone under the lower-cased name, which the bucket kept from Dispatch's
// deleted writer (retainedStatusRecord, the bytes that writer wrote), beside a webhook's record,
// whose runs it never hides and whose status the fold keeps; an older success under the
// lower-cased name that the listener settled after a newer failure under GitHub's, so the success
// has the higher revision, where the failure, the newer run, is the answer; one run copied under
// both names with no time, completed in one and in progress in the other, in both orders of
// revision, where the completed copy is the answer; and dotted names, whose keys write `.` as `=`.
// Asked under the lower-cased name where the record is under GitHub's alone, the reader finds
// nothing. Mutant: the fold keeping the statuses of the record whose key sorts first alone (the
// retained record's status lost; fails row 72).
func TestAReaderFindsARecordUnderGitHubsCaseWithoutCallingGitHub(t *testing.T) {
	r := newReaderRig(t)
	reader := r.reader()
	upper := func(number string) readerHead { return readerHead{"Acme", "Widgets", number} }
	lower := func(number string) readerHead { return readerHead{"acme", "widgets", number} }
	for _, row := range []struct {
		name     string
		number   string
		asked    [][2]string
		write    func(number string)
		want     string
		statuses int
		multiKey bool
	}{
		{"a webhook's record under GitHub's case alone", "71", spellings, func(n string) {
			r.webhook(upper(n).run("build", 7, "completed", "success", "2026-12-01T09:00:00Z"))
		}, "run 7 completed/success", 0, false},
		{"a retained record of a commit status alone under the lower-cased name beside a webhook's record", retainedStatusHead.number, spellings, func(n string) {
			r.put(lower(n), retainedStatusRecord)
			r.webhook(upper(n).run("build", 7, "completed", "success", "2026-12-01T09:00:00Z"))
			r.requireRecords(lower(n), upper(n))
		}, "run 7 completed/success", 1, true},
		{"an older success settled after a newer failure", "74", spellings, func(n string) {
			r.webhook(lower(n).run("build", 7, "completed", "success", "2026-12-01T09:00:00Z"))
			r.webhook(upper(n).run("build", 8, "completed", "failure", "2026-12-01T09:05:00Z"))
			r.settle(lower(n))
			success, _ := r.stored(lower(n))
			failure, _ := r.stored(upper(n))
			if success <= failure {
				t.Fatalf("the settled success of #%s is at revision %d, not past the failure's %d", n, success, failure)
			}
		}, "run 8 completed/failure", 0, true},
		{"one run with no time, completed at the lower revision", "75", spellings, func(n string) {
			r.webhook(lower(n).run("build", 100, "completed", "success", ""))
			r.webhook(upper(n).run("build", 100, "in_progress", "", ""))
		}, "run 100 completed/success", 0, true},
		{"one run with no time, completed at the higher revision", "76", spellings, func(n string) {
			r.webhook(lower(n).run("build", 100, "in_progress", "", ""))
			r.webhook(upper(n).run("build", 100, "completed", "success", ""))
		}, "run 100 completed/success", 0, true},
		{"a dotted name", "77", [][2]string{{"acme", "example.repo"}, {"Acme", "example.repo"}}, func(n string) {
			r.webhook(readerHead{"Acme", "example.repo", n}.run("build", 7, "completed", "success", "2026-12-01T09:00:00Z"))
		}, "run 7 completed/success", 0, false},
		{"a name that begins with a dot", "78", [][2]string{{"acme", ".github"}, {"Acme", ".github"}}, func(n string) {
			r.webhook(readerHead{"Acme", ".github", n}.run("build", 7, "completed", "success", "2026-12-01T09:00:00Z"))
		}, "run 7 completed/success", 0, false},
	} {
		row.write(row.number)
		reversed := slices.Clone(row.asked)
		slices.Reverse(reversed)
		for _, asked := range [][][2]string{row.asked, reversed} {
			folded, records := r.fold(reader, row.number, asked)
			if got := runOf(folded, "build"); got != row.want || len(folded.Statuses) != row.statuses || (records > 1) != row.multiKey {
				t.Fatalf("%s: the fold under %v of %d records holds %s, %d statuses; want %s, %d statuses, several records %t",
					row.name, asked, records, got, len(folded.Statuses), row.want, row.statuses, row.multiKey)
			}
		}
	}
	for _, asked := range []readerHead{{"acme", "widgets", "71"}, {"acme", "example.repo", "77"}, {"acme", ".github", "78"}} {
		if _, held, err := r.head(reader, asked.owner, asked.repo, asked); held || err != nil {
			t.Fatalf("the reader asked under %s/%s#%s answered held %t (%v), want absent: it reads the asked spelling's key alone", asked.owner, asked.repo, asked.number, held, err)
		}
	}
	if st, held, err := r.head(reader, "Acme", "Widgets", upper("71")); !held || err != nil || runOf(st, "build") != "run 7 completed/success" {
		t.Fatalf("the reader asked under GitHub's spelling answered %s, held %t (%v), want the record", runOf(st, "build"), held, err)
	}
}

// The listener writes a commit status of a head into the record it holds of that commit, whatever
// case the status's repository is spelled in (the commit index case-folds it), and makes no record
// under the status's own spelling: after a webhook's record of acme/widgets#79 under GitHub's case,
// a success of ci/preview spelled lower-cased leaves one record, under GitHub's case, holding the
// run and the status. The status is written again until the store's copy holds the webhook's
// record, which its watch takes up after the put, and it writes the one record. Mutant:
// Store.RecordStatusHeld writing nothing (no record ever written; fails at its wait).
func TestAStatusUnderAnotherSpellingIsWrittenIntoTheHeldRecord(t *testing.T) {
	r := newReaderRig(t)
	reader := r.reader()
	upper, lower := readerHead{"Acme", "Widgets", "79"}, readerHead{"acme", "widgets", "79"}
	r.webhook(upper.run("build", 7, "completed", "success", "2026-12-01T09:00:00Z"))
	testwait.Until(t, "the store to write the status into the record it holds of #79", func() (int, bool) {
		records := r.status(lower)
		return records, records == 1
	})
	folded, records := r.fold(reader, upper.number, spellings)
	if got := runOf(folded, "build"); got != "run 7 completed/success" || len(folded.Statuses) != 1 || records != 1 {
		t.Fatalf("the fold of %d records holds %s, %d statuses; want run 7 completed/success, 1 status, 1 record", records, got, len(folded.Statuses))
	}
	if _, held, err := r.head(reader, lower.owner, lower.repo, lower); held || err != nil {
		t.Fatalf("the reader asked under the status's spelling answered held %t (%v), want no record there", held, err)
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

// TestTheFoldKeepsTheNewestHundredAttemptsOfTwoRecords: the fold of two records of one head keeps
// the newest 100 attempts of a suite that their attempts together outnumber (cistore.MergeStates).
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

// TestTheFoldKeepsEachRunAndEachSuitesFactsAndIsWholeOnlyWhereEachRecordIs: the fold of a head's
// records keeps every run of a name, the run of the highest id in Checks and every other run of
// every record in Runs, sorted by id, each run once; it keeps the facts of each suite any record
// holds, attempts merged by number, a start one record lacks taken from the other; and its runs are
// whole only where each record's are, whichever record comes first (cistore.MergeStates).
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
