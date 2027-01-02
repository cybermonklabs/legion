package telemetry_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/dispatch/internal/telemetry"
	"github.com/cybermonklabs/legion/dispatch/internal/telemetry/telemetrytest"
	"github.com/cybermonklabs/legion/packages/envoy/eventstoreaccess"
)

const deliveryLedgerMigration = "schema/20270101115533_delivery_ledger.up.sql"

// deliveryLedgerObjects are the tables and views of the delivery ledger migration,
// 20270101115533_delivery_ledger, less its two materialized views; TestTheDeliveryLedgerSendsNoRequest
// checks the list against the file. legion_dispatch_reader reads each; legion_reader reads none, and
// each reader's own view (delivery_coverage_<login>) is granted to its login by the part that makes
// the readers' logins.
var deliveryLedgerObjects = []string{"ci_job_deliveries", "ci_run_deliveries", "authoritative_reads", "delivery_reader_scopes",
	"delivery_reader_kinds", "authoritative_read_checks", "delivery_record_objects", "delivery_absent_objects", "delivery_windows",
	"delivery_coverage", "delivery_coverage_by_login", "delivery_coverage_spend_loader", "delivery_coverage_ci_lane_alert",
	"delivery_coverage_deploy_state", "delivery_coverage_trial_measure", "delivery_coverage_review_dates", "delivery_coverage_renovate",
	"delivery_coverage_memory_experiment", "delivery_coverage_board_audit", "delivery_coverage_ctx_context_dispatch"}

// ledgerLogins are the readers the tests record reads as: users named as the readers' logins
// are, each with INSERT on events.authoritative_reads alone.
var ledgerLogins = []string{"spend_loader", "renovate", "trial_measure", "ci_lane_alert"}

const (
	illegalColumn      = 44
	violatedConstraint = 469
)

func ledgerLogin(name string) eventstoreaccess.Login {
	return eventstoreaccess.Login{User: name, Password: "ledger"}
}

// ledgerStore is the migrated store with the readers' users of ledgerLogins.
func ledgerStore(t *testing.T) *telemetrytest.Store {
	t.Helper()
	store := migratedStore(t)
	for _, name := range ledgerLogins {
		ledgerUser(t, store, name, "GRANT INSERT ON events.authoritative_reads TO "+name)
	}
	return store
}

// ledgerUser makes the user name with grants, and drops it when the test ends. The drop has a
// context of its own: Go cancels t.Context() before the cleanup functions run.
func ledgerUser(t *testing.T, store *telemetrytest.Store, name string, grants ...string) {
	t.Helper()
	admin := store.Client(telemetrytest.Admin)
	statements := append([]string{"DROP USER IF EXISTS " + name, "CREATE USER " + name + " IDENTIFIED WITH sha256_password BY 'ledger'"}, grants...)
	for _, statement := range statements {
		if err := admin.Exec(t.Context(), statement); err != nil {
			t.Fatalf("%s: %v", statement, err)
		}
	}
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
		defer cancel()
		if err := admin.Exec(ctx, "DROP USER IF EXISTS "+name); err != nil {
			t.Errorf("drop the user %s: %v", name, err)
		}
	})
}

// ledgerBase is 09:00 UTC yesterday: each range the tests record is closed, and the windows up to
// now are few.
func ledgerBase() time.Time {
	return time.Now().UTC().Truncate(24 * time.Hour).Add(-15 * time.Hour)
}

// ledgerSince is the time each test reads the ledger from: before each read it records.
func ledgerSince() time.Time {
	return ledgerBase().Add(-time.Hour)
}

func chTime(at time.Time) string {
	return at.UTC().Format(time.DateTime)
}

// ledgerArgs are the arguments of a ledger view for repository, read from since.
func ledgerArgs(repository string, since time.Time) string {
	return "(repository = '" + repository + "', since = '" + chTime(since) + "')"
}

type ledgerPage struct {
	page, status, total, objects int // total -1 is no total_count
}

type ledgerObject struct {
	page       int
	id         uint64
	attempt    int
	status     string
	conclusion string
	created    time.Time // zero for a job, which carries none
}

type ledgerRecord struct {
	repository, kind, readID string
	request                  string    // "" for the listing the other fields name
	from, to                 time.Time // zero for none
	runID                    uint64
	runAttempt               int
	attemptStatus            string
	perPage, total           int // total -1 is no total_count
	started, finished        time.Time
	pages                    []ledgerPage
	objects                  []ledgerObject
}

func ledgerRun(id uint64, attempt int, created time.Time) ledgerObject {
	return ledgerObject{id: id, attempt: attempt, status: "completed", conclusion: "success", created: created}
}

func ledgerJob(id uint64, attempt int, conclusion string) ledgerObject {
	return ledgerObject{id: id, attempt: attempt, status: "completed", conclusion: conclusion}
}

// runsRead is a whole runs listing of the runs created in [from, to], as GitHub answers it in pages
// of 100, read 10 minutes after to.
func runsRead(repository, readID string, from, to time.Time, runs ...ledgerObject) ledgerRecord {
	record := ledgerRecord{repository: repository, kind: "workflow_run", readID: readID, from: from, to: to, perPage: 100,
		total: len(runs), started: to.Add(10 * time.Minute), finished: to.Add(10*time.Minute + time.Second), objects: runs}
	record.paginate()
	return record
}

// jobsRead is the whole jobs listing of a completed run attempt, in pages of 100.
func jobsRead(repository, readID string, runID uint64, attempt int, jobs ...ledgerObject) ledgerRecord {
	started := ledgerBase().Add(10 * time.Hour)
	record := ledgerRecord{repository: repository, kind: "workflow_job", readID: readID, runID: runID, runAttempt: attempt,
		attemptStatus: "completed", perPage: 100, total: len(jobs), started: started, finished: started.Add(time.Second), objects: jobs}
	record.paginate()
	return record
}

// paginate puts each object on the page GitHub answers it on and gives each page, all answered 200.
func (r *ledgerRecord) paginate() {
	pages := max(1, (len(r.objects)+r.perPage-1)/r.perPage)
	r.pages = nil
	for page := 1; page <= pages; page++ {
		r.pages = append(r.pages, ledgerPage{page: page, status: 200, total: r.total, objects: min(r.perPage, len(r.objects)-(page-1)*r.perPage)})
	}
	for index := range r.objects {
		r.objects[index].page = index/r.perPage + 1
	}
}

// listing is the URL of the listing the record's fields name, as a reader records it: the first
// page's URL without its page parameter.
func (r ledgerRecord) listing() string {
	if r.kind == "workflow_job" {
		return fmt.Sprintf("https://api.github.com/repos/%s/actions/runs/%d/attempts/%d/jobs?per_page=%d", r.repository, r.runID, r.runAttempt, r.perPage)
	}
	const iso = "2006-01-02T15:04:05Z"
	return fmt.Sprintf("https://api.github.com/repos/%s/actions/runs?created=%s..%s&per_page=%d", r.repository, r.from.UTC().Format(iso), r.to.UTC().Format(iso), r.perPage)
}

func nullable(value int) string {
	if value < 0 {
		return "NULL"
	}
	return fmt.Sprint(value)
}

func nullableTime(at time.Time) string {
	if at.IsZero() {
		return "NULL"
	}
	return "'" + chTime(at) + "'"
}

func (r ledgerRecord) values() string {
	pages := make([]string, len(r.pages))
	for index, page := range r.pages {
		pages[index] = fmt.Sprintf("(%d, %d, %s, %d)", page.page, page.status, nullable(page.total), page.objects)
	}
	objects := make([]string, len(r.objects))
	for index, object := range r.objects {
		objects[index] = fmt.Sprintf("(%d, %d, %d, '%s', '%s', %s)", object.page, object.id, object.attempt, object.status, object.conclusion, nullableTime(object.created))
	}
	request := r.request
	if request == "" {
		request = r.listing()
	}
	return fmt.Sprintf("('%s', '%s', '%s', '%s', %s, %s, %d, %d, '%s', %d, %s, '%s', '%s', [%s], [%s])",
		r.repository, r.kind, r.readID, request, nullableTime(r.from), nullableTime(r.to), r.runID, r.runAttempt,
		r.attemptStatus, r.perPage, nullable(r.total), r.started.UTC().Format(time.DateTime+".000"), r.finished.UTC().Format(time.DateTime+".000"),
		strings.Join(pages, ", "), strings.Join(objects, ", "))
}

const recordColumns = "repository, kind, read_id, request, created_from, created_to, run_id, run_attempt, attempt_status, per_page, total_count, started_at, finished_at, pages, objects"

// record inserts each read as login records it.
func record(t *testing.T, store *telemetrytest.Store, login string, records ...ledgerRecord) {
	t.Helper()
	values := make([]string, len(records))
	for index, each := range records {
		values[index] = each.values()
	}
	insert := "INSERT INTO events.authoritative_reads (" + recordColumns + ") VALUES " + strings.Join(values, ", ")
	if err := store.Client(ledgerLogin(login)).Exec(t.Context(), insert); err != nil {
		t.Fatalf("%s records %d reads: %v", login, len(records), err)
	}
}

// recordNaming is the insert of read with column named as value, as login sends it with settings.
func recordNaming(read ledgerRecord, settings, column, value string) string {
	return "INSERT INTO events.authoritative_reads (" + recordColumns + ", " + column + ")" + settings + " VALUES " +
		strings.TrimSuffix(read.values(), ")") + ", " + value + ")"
}

func ledgerRunDelivery(t *testing.T, repository string, runID uint64, attempt int, action string, created time.Time, delivery int) telemetrytest.Publish {
	t.Helper()
	status, conclusion := map[string]string{"requested": "queued", "in_progress": "in_progress", "completed": "completed"}[action], any(nil)
	if action == "completed" {
		conclusion = "success"
	}
	body, err := json.Marshal(map[string]any{"action": action, "repository": map[string]any{"full_name": repository, "default_branch": "main"},
		"workflow_run": map[string]any{"id": runID, "run_attempt": attempt, "name": "CI", "path": ".github/workflows/ci.yaml", "event": "push",
			"status": status, "conclusion": conclusion, "head_branch": "main", "head_sha": "abcdefabcdefabcdefabcdefabcdefabcdefabcd",
			"pull_requests": []any{}, "created_at": created.Format(time.RFC3339), "run_started_at": created.Format(time.RFC3339),
			"updated_at": created.Add(time.Minute).Format(time.RFC3339)}})
	if err != nil {
		t.Fatal(err)
	}
	return telemetrytest.Publish{Route: "github-ci", Event: json.RawMessage(`"workflow_run"`), Delivery: ledgerGUID(delivery), Body: body}
}

func ledgerJobDelivery(t *testing.T, repository string, runID uint64, attempt int, jobID uint64, conclusion string, delivery int) telemetrytest.Publish {
	t.Helper()
	created := ledgerBase()
	body, err := json.Marshal(map[string]any{"action": "completed", "repository": map[string]any{"full_name": repository, "default_branch": "main"},
		"workflow_job": map[string]any{"id": jobID, "run_id": runID, "run_attempt": attempt, "name": fmt.Sprintf("job-%d", jobID), "workflow_name": "CI",
			"head_branch": "main", "head_sha": "abcdefabcdefabcdefabcdefabcdefabcdefabcd", "labels": []string{"ubuntu-24.04"},
			"status": "completed", "conclusion": conclusion, "runner_name": "GitHub Actions 1", "runner_group_name": "GitHub Actions",
			"created_at": created.Format(time.RFC3339), "started_at": created.Format(time.RFC3339),
			"completed_at": created.Add(time.Minute).Format(time.RFC3339), "steps": []any{}}})
	if err != nil {
		t.Fatal(err)
	}
	return telemetrytest.Publish{Route: "github-ci", Event: json.RawMessage(`"workflow_job"`), Delivery: ledgerGUID(delivery), Body: body}
}

func ledgerGUID(delivery int) string {
	return fmt.Sprintf("00000000-0000-4000-8000-%012d", delivery)
}

// runCoverage is a repository's workflow_run coverage rows from ledgerSince as a reader reads them:
// the reconciled row (origin, reconciled_through, reason) and each hole before until (start, reason).
func runCoverage(t *testing.T, store *telemetrytest.Store, repository string, until time.Time) string {
	t.Helper()
	return runCoverageFrom(t, store, repository, ledgerSince(), until)
}

func runCoverageFrom(t *testing.T, store *telemetrytest.Store, repository string, since, until time.Time) string {
	t.Helper()
	return store.Query(t, telemetrytest.DispatchRows, "SELECT row, origin, reconciled_through, window_start, reason FROM events.delivery_coverage"+
		ledgerArgs(repository, since)+" WHERE kind = 'workflow_run' AND (row = 'reconciled' OR window_start < '"+chTime(until)+"') ORDER BY row, window_start")
}

// attemptCoverage is a repository's workflow_job coverage rows: run, attempt, covered, reason and
// what the row certifies.
func attemptCoverage(t *testing.T, store *telemetrytest.Store, repository string) string {
	t.Helper()
	return store.Query(t, telemetrytest.DispatchRows, "SELECT run_id, run_attempt, covered, reason, certifies FROM events.delivery_coverage"+
		ledgerArgs(repository, ledgerSince())+" WHERE kind = 'workflow_job' ORDER BY run_id, run_attempt")
}

func absentObjects(t *testing.T, store *telemetrytest.Store, repository string) string {
	t.Helper()
	return store.Query(t, telemetrytest.DispatchRows, "SELECT kind, run_id, run_attempt, job_id, reason, records FROM events.delivery_absent_objects"+
		ledgerArgs(repository, ledgerSince())+" ORDER BY kind, run_id, run_attempt, job_id")
}

func reconciled(origin, through time.Time) string {
	if origin.IsZero() {
		return "reconciled\t\\N\t\\N\t\\N\tno matched window"
	}
	return "reconciled\t" + chTime(origin) + "\t" + chTime(through) + "\t\\N\t"
}

func hole(start time.Time, reason string) string {
	return "hole\t\\N\t\\N\t" + chTime(start) + "\t" + reason
}

func ledgerLines(lines ...string) string {
	return strings.Join(lines, "\n")
}

// Every workflow_job and workflow_run delivery the listener sends, through events.bus_in as the
// reader inserts it, is a row of its own by GUID: three deliveries of one job attempt with
// different GUIDs all stay, two deliveries of one run attempt and action with different GUIDs both
// stay, and the same GUID delivered twice is one row. Control: events.ci_jobs, which keeps one row
// per job attempt, holds one of the three; events.ci_runs one row per attempt.
func TestTheLedgerKeepsEveryDeliveryOfAJobAndARun(t *testing.T) {
	store := migratedStore(t)
	const repository = "cybermonklabs/ledger-deliveries"
	created := ledgerBase()
	insertBusIn(t, store,
		ledgerJobDelivery(t, repository, 91, 1, 911, "failure", 9111),
		ledgerJobDelivery(t, repository, 91, 1, 911, "cancelled", 9112),
		ledgerJobDelivery(t, repository, 91, 1, 911, "success", 9113),
		ledgerJobDelivery(t, repository, 91, 1, 911, "failure", 9111),
		ledgerRunDelivery(t, repository, 91, 1, "requested", created, 9101),
		ledgerRunDelivery(t, repository, 91, 1, "in_progress", created, 9102),
		ledgerRunDelivery(t, repository, 91, 1, "completed", created, 9103),
		ledgerRunDelivery(t, repository, 91, 2, "completed", created, 9104),
		ledgerRunDelivery(t, repository, 91, 1, "completed", created, 9105))
	jobs := store.Query(t, telemetrytest.DispatchRows, "SELECT run_attempt, job_id, delivery_id, conclusion FROM events.ci_job_deliveries FINAL "+
		"WHERE repository = '"+repository+"' ORDER BY delivery_id")
	want := ledgerLines("1\t911\t"+ledgerGUID(9111)+"\tfailure", "1\t911\t"+ledgerGUID(9112)+"\tcancelled", "1\t911\t"+ledgerGUID(9113)+"\tsuccess")
	if jobs != want {
		t.Errorf("events.ci_job_deliveries holds\n%s\nwant each of job 911's three GUIDs once:\n%s", jobs, want)
	}
	if kept := count(t, store, "SELECT count() FROM events.ci_jobs FINAL WHERE repository = '"+repository+"'"); kept != 1 {
		t.Errorf("control: events.ci_jobs holds %d rows of job 911's attempt, want 1, the row the ledger's table keeps beside the others", kept)
	}
	runs := store.Query(t, telemetrytest.DispatchRows, "SELECT run_attempt, action, delivery_id FROM events.ci_run_deliveries FINAL "+
		"WHERE repository = '"+repository+"' ORDER BY delivery_id")
	want = ledgerLines("1\trequested\t"+ledgerGUID(9101), "1\tin_progress\t"+ledgerGUID(9102), "1\tcompleted\t"+ledgerGUID(9103), "2\tcompleted\t"+ledgerGUID(9104),
		"1\tcompleted\t"+ledgerGUID(9105))
	if runs != want {
		t.Errorf("events.ci_run_deliveries holds\n%s\nwant each delivery of each attempt:\n%s", runs, want)
	}
	if kept := count(t, store, "SELECT count() FROM events.ci_runs FINAL WHERE repository = '"+repository+"'"); kept != 2 {
		t.Errorf("control: events.ci_runs holds %d rows of run 91, want 2, one per attempt", kept)
	}
}

// A record covers nothing unless it is complete: in the login's scope, of a known kind, its request
// the listing its columns name, every page answered 200 and numbered 1 to N for its total_count,
// one total on every page, no identity twice, as many objects as total_count and fewer than 1,000
// runs, full pages but the last, and a closed interval. Each record below fails one check; the
// first two pass. A total_count far past any page count is a reason, not an error.
func TestARecordIsCompleteOnlyWhenEveryCheckPasses(t *testing.T) {
	store := ledgerStore(t)
	const repository, outside = "cybermonklabs/ledger-checks", "outside-owner/ledger-checks"
	base := ledgerBase()
	from, to := base, base.Add(time.Hour-time.Second)
	runs := func(n int, first uint64) []ledgerObject {
		objects := make([]ledgerObject, n)
		for index := range objects {
			objects[index] = ledgerRun(first+uint64(index), 1, from.Add(time.Duration(index)*time.Second))
		}
		return objects
	}
	read := func(readID string, n int, change func(*ledgerRecord)) ledgerRecord {
		record := runsRead(repository, readID, from, to, runs(n, uint64(1000*(len(readID)+int(readID[0]))))...)
		if change != nil {
			change(&record)
		}
		return record
	}
	jobs := func(readID string, change func(*ledgerRecord)) ledgerRecord {
		record := jobsRead(repository, readID, 91, 1, ledgerJob(91001, 1, "success"))
		change(&record)
		return record
	}
	cases := []struct {
		record ledgerRecord
		want   string
	}{
		{read("complete", 150, nil), ""},
		{read("empty", 0, nil), ""},
		{read("filtered", 2, func(r *ledgerRecord) { r.request = r.listing() + "&status=completed" }), "other request"},
		{read("one-workflow", 2, func(r *ledgerRecord) {
			r.request = strings.Replace(r.listing(), "/actions/runs?", "/actions/workflows/7/runs?", 1)
		}), "other request"},
		{read("another-range", 2, func(r *ledgerRecord) { r.request = strings.Replace(r.listing(), to.Format("15:04:05"), "23:59:59", 1) }), "other request"},
		{read("no-range-end", 2, func(r *ledgerRecord) { r.to = time.Time{} }), "other request"},
		{read("refused-page", 150, func(r *ledgerRecord) { r.pages[1].status = 403 }), "refused page"},
		{read("no-total", 2, func(r *ledgerRecord) { r.total, r.pages[0].total = -1, -1 }), "no total count"},
		{read("missing-page", 150, func(r *ledgerRecord) { r.pages, r.objects = r.pages[:1], r.objects[:100] }), "missing pages"},
		{read("huge-total", 0, func(r *ledgerRecord) { r.total, r.pages[0].total = 50_000_000_100, 50_000_000_100 }), "missing pages"},
		{read("inconsistent-totals", 150, func(r *ledgerRecord) { r.pages[1].total = 151 }), "inconsistent totals"},
		// page 2 repeats the last run of page 1 where GitHub's last run was
		{read("repeated-page", 150, func(r *ledgerRecord) { r.objects[149].id = r.objects[99].id }), "duplicate identities"},
		{read("short", 2, func(r *ledgerRecord) { r.total, r.pages[0].total = 3, 3 }), "short record"},
		{read("thousand", 1000, nil), "short record"},
		{read("moved-object", 150, func(r *ledgerRecord) { r.objects[10].page = 2 }), "page sizes"},
		{read("page-not-full", 150, func(r *ledgerRecord) {
			r.objects[99].page = 2
			r.pages[0].objects, r.pages[1].objects = 99, 51
		}), "page sizes"},
		{read("started-after-finished", 2, func(r *ledgerRecord) { r.started = r.finished.Add(time.Second) }), "open interval"},
		{read("finished-after-recorded", 2, func(r *ledgerRecord) {
			r.started, r.finished = time.Now().Add(time.Hour), time.Now().Add(time.Hour+time.Second)
		}), "open interval"},
		{read("read-too-soon", 2, func(r *ledgerRecord) { r.started = to.Add(time.Minute) }), "open interval"},
		{read("reversed-range", 2, func(r *ledgerRecord) { r.from, r.to = to, from }), "open interval"},
		{read("created-outside-the-range", 2, func(r *ledgerRecord) { r.objects[1].created = to.Add(time.Second) }), "open interval"},
		{read("run-at-attempt-0", 2, func(r *ledgerRecord) { r.objects[1].attempt = 0 }), "open interval"},
		{jobs("jobs-attempt-not-completed", func(r *ledgerRecord) { r.attemptStatus = "in_progress" }), "open interval"},
		{jobs("jobs-of-another-attempt", func(r *ledgerRecord) { r.objects[0].attempt = 2 }), "open interval"},
		{jobs("jobs-not-completed", func(r *ledgerRecord) { r.objects[0].status = "in_progress" }), "open interval"},
		{jobs("jobs-other-request", func(r *ledgerRecord) { r.request = strings.Replace(r.listing(), "/attempts/1/", "/attempts/2/", 1) }), "other request"},
		{jobs("jobs-short", func(r *ledgerRecord) { r.total, r.pages[0].total = 2, 2 }), "short record"},
		{jobs("jobs-duplicate", func(r *ledgerRecord) {
			r.objects = append(r.objects, r.objects[0])
			r.total, r.pages[0].total, r.pages[0].objects = 2, 2, 2
		}), "duplicate identities"},
		{read("pages-repeated", 150, func(r *ledgerRecord) { r.pages[1].page = 1 }), "missing pages"},
		{read("pages-gap", 150, func(r *ledgerRecord) {
			r.pages[1].page = 3
			for index := 100; index < 150; index++ {
				r.objects[index].page = 3
			}
		}), "missing pages"},
		{read("runs-naming-an-attempt", 2, func(r *ledgerRecord) { r.runID, r.runAttempt = 91, 1 }), "open interval"},
		{jobs("jobs-naming-a-range", func(r *ledgerRecord) { r.from, r.to = from, to }), "open interval"},
		{read("unknown-kind", 0, func(r *ledgerRecord) { r.kind = "pull_request" }), "unknown kind"},
	}
	want := map[string]string{}
	var records []ledgerRecord
	for _, each := range cases {
		records = append(records, each.record)
		want[each.record.readID] = each.want
	}
	record(t, store, "spend_loader", records...)
	record(t, store, "renovate", runsRead(repository, "another-readers-scope", from, to))
	want["another-readers-scope"] = "out of scope"
	record(t, store, "spend_loader", runsRead(outside, "another-owner", from, to))

	got := map[string]string{}
	for _, repository := range []string{repository, outside} {
		for line := range strings.Lines(store.Query(t, telemetrytest.DispatchRows, "SELECT read_id, reason, complete FROM events.authoritative_read_checks"+
			ledgerArgs(repository, ledgerSince()))) {
			fields := strings.Split(strings.TrimSuffix(line, "\n"), "\t")
			if len(fields) != 3 || (fields[1] == "") != (fields[2] == "1") {
				t.Errorf("events.authoritative_read_checks row %q: want read_id, reason and complete = (reason = '')", line)
				continue
			}
			got[fields[0]] = fields[1]
		}
	}
	if got["another-owner"] != "out of scope" {
		t.Errorf("spend_loader's record of %s reads %q, want out of scope", outside, got["another-owner"])
	}
	delete(got, "another-owner")
	for readID, reason := range want {
		if got[readID] != reason {
			t.Errorf("record %s reads %q, want %q", readID, got[readID], reason)
		}
	}
	if len(got) != len(want) {
		t.Errorf("events.authoritative_read_checks holds %d records of %s, want %d: %v", len(got), repository, len(want), got)
	}
}

// reconciled_through is the end of the unbroken run of matched windows from origin: an interior
// short record holds it at the short window's start, a later matched window does not move it, and
// every unmatched window after it is a hole with its reason. A complete record of the hole, with
// each run it lists stored, moves it to the end of the new unbroken run.
func TestReconciledThroughStopsAtTheFirstHole(t *testing.T) {
	store := ledgerStore(t)
	const repository = "cybermonklabs/ledger-holes"
	base := ledgerBase()
	at := func(minutes int) time.Time { return base.Add(time.Duration(minutes) * time.Minute) }
	insertBusIn(t, store, ledgerRunDelivery(t, repository, 501, 1, "completed", at(5), 5011))
	short := runsRead(repository, "r2-short", at(30), at(45).Add(-time.Second), ledgerRun(502, 1, at(31)))
	short.total, short.pages[0].total = 2, 2
	refused := runsRead(repository, "r4-refused", at(60), at(75).Add(-time.Second))
	refused.total, refused.pages = 150, []ledgerPage{{page: 1, status: 200, total: 150, objects: 0}, {page: 2, status: 502, total: -1, objects: 0}}
	record(t, store, "spend_loader",
		runsRead(repository, "r1", at(0), at(30).Add(-time.Second), ledgerRun(501, 1, at(5))),
		short,
		runsRead(repository, "r3", at(45), at(60).Add(-time.Second)),
		refused)
	want := ledgerLines(hole(at(30), "short record"), hole(at(60), "refused page"), hole(at(75), "no record yet"), reconciled(at(0), at(30)))
	if got := runCoverage(t, store, repository, at(90)); got != want {
		t.Errorf("coverage with an interior short record:\n%s\nwant:\n%s", got, want)
	}
	if matched := store.Query(t, telemetrytest.DispatchRows, "SELECT matched FROM events.delivery_windows"+ledgerArgs(repository, ledgerSince())+
		" WHERE window_start = '"+chTime(at(45))+"'"); matched != "1" {
		t.Errorf("the window after the hole, which r3 covers, is matched %q, want 1: reconciled_through stays at the hole though a later window matched", matched)
	}

	insertBusIn(t, store, ledgerRunDelivery(t, repository, 502, 1, "completed", at(31), 5021), ledgerRunDelivery(t, repository, 503, 1, "completed", at(40), 5031))
	record(t, store, "spend_loader", runsRead(repository, "r5-fills-the-hole", at(30), at(45).Add(-time.Second), ledgerRun(502, 1, at(31)), ledgerRun(503, 1, at(40))))
	want = ledgerLines(hole(at(60), "refused page"), hole(at(75), "no record yet"), reconciled(at(0), at(60)))
	if got := runCoverage(t, store, repository, at(90)); got != want {
		t.Errorf("coverage once a complete record covers the hole:\n%s\nwant:\n%s", got, want)
	}
}

// Lag and gap: a window whose complete record lists a run the store does not hold yet is a hole
// (absent objects) that shows the run, until the store holds that run attempt. A window
// certifies which runs were created, not their status: a run stored at an earlier status than the
// record lists matches the window, and is shown behind the record until the store holds the listed
// status. A delivery the store then loses makes the window a hole again, the lost run shown.
func TestAWindowWithAnAbsentRunIsAHoleUntilTheStoreHoldsIt(t *testing.T) {
	store := ledgerStore(t)
	const repository = "cybermonklabs/ledger-lag"
	base := ledgerBase()
	insertBusIn(t, store, ledgerRunDelivery(t, repository, 601, 1, "completed", base.Add(2*time.Minute), 6011))
	record(t, store, "spend_loader", runsRead(repository, "r1", base, base.Add(15*time.Minute-time.Second),
		ledgerRun(601, 1, base.Add(2*time.Minute)), ledgerRun(602, 1, base.Add(7*time.Minute))))
	unmatched := ledgerLines(hole(base, "absent objects"), hole(base.Add(15*time.Minute), "no record yet"), reconciled(time.Time{}, time.Time{}))
	until := base.Add(30 * time.Minute)
	if got := runCoverage(t, store, repository, until); got != unmatched {
		t.Errorf("coverage before run 602's delivery is stored (lag):\n%s\nwant:\n%s", got, unmatched)
	}
	if got, want := absentObjects(t, store, repository), "workflow_run\t602\t1\t0\tno delivery\t1"; got != want {
		t.Errorf("absent objects before run 602's delivery:\n%s\nwant:\n%s", got, want)
	}
	insertBusIn(t, store, ledgerRunDelivery(t, repository, 602, 1, "requested", base.Add(7*time.Minute), 6021))
	matched := ledgerLines(hole(base.Add(15*time.Minute), "no record yet"), reconciled(base, base.Add(15*time.Minute)))
	if got := runCoverage(t, store, repository, until); got != matched {
		t.Errorf("coverage with run 602 stored as requested:\n%s\nwant:\n%s", got, matched)
	}
	if got, want := absentObjects(t, store, repository), "workflow_run\t602\t1\t0\tbehind the record\t1"; got != want {
		t.Errorf("absent objects with run 602 stored as requested, the record listing it completed:\n%s\nwant:\n%s", got, want)
	}
	insertBusIn(t, store, ledgerRunDelivery(t, repository, 602, 1, "completed", base.Add(7*time.Minute), 6022))
	if got := absentObjects(t, store, repository); got != "" {
		t.Errorf("absent objects once each listed run is stored at its listed status: %q, want none", got)
	}

	if err := store.Client(telemetrytest.Admin).Exec(t.Context(), "ALTER TABLE events.ci_runs DELETE WHERE repository = '"+repository+"' AND run_id = 601 SETTINGS mutations_sync = 2"); err != nil {
		t.Fatalf("lose run 601's stored delivery: %v", err)
	}
	if got := runCoverage(t, store, repository, until); got != unmatched {
		t.Errorf("coverage once run 601's stored delivery is lost (gap):\n%s\nwant:\n%s", got, unmatched)
	}
	if got, want := absentObjects(t, store, repository), "workflow_run\t601\t1\t0\tno delivery\t1"; got != want {
		t.Errorf("absent objects once run 601's stored delivery is lost:\n%s\nwant:\n%s", got, want)
	}
}

// Records that disagree keep the hole: a window that one complete record covers is still a hole
// where another record, of another reader or one a refused page ended, lists a run attempt created
// in it that the store lacks. Once the store holds each such run attempt, the window is matched. Two
// reads with one read_id, started at different times, are two records: the later one, which lists
// fewer runs, does not replace the earlier one that lists a run the store lacks. So is a read sent
// again with the same read_id and started_at but other content: it does not erase the first.
func TestRecordsThatDisagreeKeepTheHole(t *testing.T) {
	store := ledgerStore(t)
	const repository = "cybermonklabs/ledger-disagree"
	base := ledgerBase()
	at := func(minutes int) time.Time { return base.Add(time.Duration(minutes) * time.Minute) }
	insertBusIn(t, store, ledgerRunDelivery(t, repository, 1101, 1, "completed", at(1), 11011))
	refused := runsRead(repository, "refused", at(15), at(30).Add(-time.Second), ledgerRun(1103, 1, at(20)))
	refused.perPage, refused.total = 1, 2
	refused.pages = []ledgerPage{{page: 1, status: 200, total: 2, objects: 1}, {page: 2, status: 403, total: -1, objects: 0}}
	record(t, store, "spend_loader",
		runsRead(repository, "first", at(0), at(15).Add(-time.Second), ledgerRun(1101, 1, at(1))),
		runsRead(repository, "second-empty", at(15), at(30).Add(-time.Second)),
		refused)
	record(t, store, "trial_measure", runsRead(repository, "first-again", at(0), at(15).Add(-time.Second), ledgerRun(1101, 1, at(1)), ledgerRun(1102, 1, at(5))))
	want := ledgerLines(hole(at(0), "absent objects"), hole(at(15), "absent objects"), hole(at(30), "no record yet"), reconciled(time.Time{}, time.Time{}))
	if got := runCoverage(t, store, repository, at(45)); got != want {
		t.Errorf("coverage where records disagree:\n%s\nwant:\n%s", got, want)
	}
	if got, want := absentObjects(t, store, repository), "workflow_run\t1102\t1\t0\tno delivery\t1\nworkflow_run\t1103\t1\t0\tno delivery\t1"; got != want {
		t.Errorf("absent objects where records disagree:\n%s\nwant:\n%s", got, want)
	}
	insertBusIn(t, store, ledgerRunDelivery(t, repository, 1102, 1, "completed", at(5), 11021), ledgerRunDelivery(t, repository, 1103, 1, "completed", at(20), 11031))
	want = ledgerLines(hole(at(30), "no record yet"), reconciled(at(0), at(30)))
	if got := runCoverage(t, store, repository, at(45)); got != want {
		t.Errorf("control: coverage once the store holds runs 1102 and 1103:\n%s\nwant:\n%s", got, want)
	}

	earlier := runsRead(repository, "same-id", at(45), at(60).Add(-time.Second), ledgerRun(1104, 1, at(50)), ledgerRun(1105, 1, at(55)))
	later := runsRead(repository, "same-id", at(45), at(60).Add(-time.Second), ledgerRun(1104, 1, at(50)))
	later.started, later.finished = earlier.started.Add(time.Hour), earlier.finished.Add(time.Hour)
	insertBusIn(t, store, ledgerRunDelivery(t, repository, 1104, 1, "completed", at(50), 11041))
	record(t, store, "spend_loader", earlier)
	record(t, store, "spend_loader", later)
	if got := count(t, store, "SELECT count() FROM events.authoritative_reads FINAL WHERE repository = '"+repository+"' AND read_id = 'same-id'"); got != 2 {
		t.Errorf("the two reads with read_id same-id are %d rows, want 2", got)
	}
	want = ledgerLines(hole(at(30), "no record yet"), hole(at(45), "absent objects"), reconciled(at(0), at(30)))
	if got := runCoverage(t, store, repository, at(60)); got != want {
		t.Errorf("coverage once a later read of the same read_id lists fewer runs:\n%s\nwant:\n%s", got, want)
	}
	insertBusIn(t, store, ledgerRunDelivery(t, repository, 1105, 1, "completed", at(55), 11051))
	want = ledgerLines(hole(at(30), "no record yet"), reconciled(at(0), at(30)))
	if got := runCoverage(t, store, repository, at(60)); got != want {
		t.Errorf("control: coverage once the store holds run 1105:\n%s\nwant:\n%s", got, want)
	}

	first := runsRead(repository, "resent", at(60), at(75).Add(-time.Second), ledgerRun(1106, 1, at(61)), ledgerRun(1107, 1, at(62)))
	resent := runsRead(repository, "resent", at(60), at(75).Add(-time.Second), ledgerRun(1106, 1, at(61)))
	insertBusIn(t, store, ledgerRunDelivery(t, repository, 1106, 1, "completed", at(61), 11061))
	record(t, store, "spend_loader", first)
	record(t, store, "spend_loader", resent)
	record(t, store, "spend_loader", resent)
	if got := count(t, store, "SELECT count() FROM events.authoritative_reads FINAL WHERE repository = '"+repository+"' AND read_id = 'resent'"); got != 2 {
		t.Errorf("a read and the same read_id and started_at sent again with other content, twice, are %d rows, want 2", got)
	}
	want = ledgerLines(hole(at(30), "no record yet"), hole(at(60), "absent objects"), reconciled(at(0), at(30)))
	if got := runCoverage(t, store, repository, at(75)); got != want {
		t.Errorf("coverage once a read is sent again with its started_at and fewer runs:\n%s\nwant:\n%s", got, want)
	}
}

// An attempt's job set is covered only where a complete jobs record of that attempt lists it, no
// record of the attempt lists a job the store lacks, and the store holds the run attempt completed.
// Three deliveries of one job count as one job. A rerun of a failed job copies each passed job into
// the new attempt under a new id, and GitHub sends no delivery for a copy: the attempt stays
// uncovered, each copy shown absent, found in the recorded jobs read alone, and listed once however
// many records name it. A record of another reader that lists one more job keeps the attempt
// uncovered until the store holds it. An attempt no record names has no row. A later listing of
// attempt 3, which no delivery stored, makes the runs window a hole (absent objects), the attempt
// shown absent, until the store holds that attempt at any status.
func TestAnAttemptsJobSetIsCoveredOnlyByItsOwnCompleteRecord(t *testing.T) {
	store := ledgerStore(t)
	const repository = "cybermonklabs/ledger-attempts"
	base := ledgerBase()
	insertBusIn(t, store,
		ledgerRunDelivery(t, repository, 701, 1, "completed", base.Add(time.Minute), 7001),
		ledgerRunDelivery(t, repository, 701, 2, "completed", base.Add(time.Minute), 7002),
		ledgerJobDelivery(t, repository, 701, 1, 7011, "success", 70111),
		ledgerJobDelivery(t, repository, 701, 1, 7011, "success", 70112),
		ledgerJobDelivery(t, repository, 701, 1, 7011, "success", 70113),
		ledgerJobDelivery(t, repository, 701, 1, 7012, "success", 7012),
		ledgerJobDelivery(t, repository, 701, 1, 7013, "failure", 7013),
		ledgerJobDelivery(t, repository, 701, 2, 7023, "success", 7023),
		ledgerRunDelivery(t, repository, 702, 1, "in_progress", base.Add(2*time.Minute), 7200),
		ledgerJobDelivery(t, repository, 702, 1, 7201, "success", 7201),
		ledgerRunDelivery(t, repository, 703, 1, "completed", base.Add(3*time.Minute), 7300),
		ledgerJobDelivery(t, repository, 703, 1, 7301, "success", 7301),
		ledgerJobDelivery(t, repository, 703, 1, 7302, "success", 7302),
		ledgerRunDelivery(t, repository, 704, 1, "completed", base.Add(4*time.Minute), 7400),
		ledgerJobDelivery(t, repository, 704, 1, 7401, "success", 7401))
	record(t, store, "trial_measure",
		jobsRead(repository, "attempt-1", 701, 1, ledgerJob(7011, 1, "success"), ledgerJob(7012, 1, "success"), ledgerJob(7013, 1, "failure")),
		jobsRead(repository, "attempt-2", 701, 2, ledgerJob(7021, 2, "success"), ledgerJob(7022, 2, "success"), ledgerJob(7023, 2, "success")),
		jobsRead(repository, "attempt-702", 702, 1, ledgerJob(7201, 1, "success")),
		jobsRead(repository, "attempt-703", 703, 1, ledgerJob(7301, 1, "success"), ledgerJob(7302, 1, "success")))
	record(t, store, "spend_loader",
		jobsRead(repository, "attempt-2-again", 701, 2, ledgerJob(7021, 2, "success"), ledgerJob(7022, 2, "success"), ledgerJob(7023, 2, "success")),
		jobsRead(repository, "attempt-703-more", 703, 1, ledgerJob(7301, 1, "success"), ledgerJob(7302, 1, "success"), ledgerJob(7303, 1, "success")))
	want := ledgerLines("701\t1\t1\t\tjob set", "701\t2\t0\tabsent objects\tnothing", "702\t1\t0\tattempt not stored as completed\tnothing",
		"703\t1\t0\tabsent objects\tnothing")
	if got := attemptCoverage(t, store, repository); got != want {
		t.Errorf("attempt coverage:\n%s\nwant attempt 1 of run 701 covered, the others not:\n%s", got, want)
	}
	want = ledgerLines("workflow_job\t701\t2\t7021\tno delivery\t2", "workflow_job\t701\t2\t7022\tno delivery\t2", "workflow_job\t703\t1\t7303\tno delivery\t1")
	if got := absentObjects(t, store, repository); got != want {
		t.Errorf("absent objects:\n%s\nwant the two copies of run 701's attempt 2, each once, and job 7303:\n%s", got, want)
	}
	insertBusIn(t, store, ledgerRunDelivery(t, repository, 702, 1, "completed", base.Add(2*time.Minute), 7202), ledgerJobDelivery(t, repository, 703, 1, 7303, "success", 7303))
	want = ledgerLines("701\t1\t1\t\tjob set", "701\t2\t0\tabsent objects\tnothing", "702\t1\t1\t\tjob set", "703\t1\t1\t\tjob set")
	if got := attemptCoverage(t, store, repository); got != want {
		t.Errorf("control: attempt coverage once run 702's attempt is stored completed and job 7303 stored:\n%s\nwant:\n%s", got, want)
	}

	window := base.Add(15*time.Minute - time.Second)
	runs := []ledgerObject{ledgerRun(701, 1, base.Add(time.Minute)), ledgerRun(702, 1, base.Add(2*time.Minute)), ledgerRun(703, 1, base.Add(3*time.Minute))}
	record(t, store, "spend_loader", runsRead(repository, "runs-then", base, window, runs...))
	certified := store.Query(t, telemetrytest.DispatchRows, "SELECT origin, reconciled_through, certifies FROM events.delivery_coverage"+ledgerArgs(repository, ledgerSince())+
		" WHERE row = 'reconciled'")
	if want := chTime(base) + "\t" + chTime(base.Add(15*time.Minute)) + "\tcreated runs"; certified != want {
		t.Errorf("the workflow_run coverage reads %q, want %q", certified, want)
	}
	runs[0].attempt = 3
	record(t, store, "spend_loader", runsRead(repository, "runs-later", base, window, runs...))
	windowAt := "SELECT concat(toString(matched), ':', reason) FROM events.delivery_windows" + ledgerArgs(repository, ledgerSince()) +
		" WHERE window_start = '" + chTime(base) + "'"
	if got := store.Query(t, telemetrytest.DispatchRows, windowAt); got != "0:absent objects" {
		t.Errorf("the window in which run 701 was created, once a listing names its attempt 3 the store lacks, reads %q, want 0:absent objects", got)
	}
	want = ledgerLines("workflow_job\t701\t2\t7021\tno delivery\t2", "workflow_job\t701\t2\t7022\tno delivery\t2", "workflow_run\t701\t3\t0\tno delivery\t1")
	if got := absentObjects(t, store, repository); got != want {
		t.Errorf("absent objects once a listing names attempt 3:\n%s\nwant attempt 3 of run 701 too:\n%s", got, want)
	}
	insertBusIn(t, store, ledgerRunDelivery(t, repository, 701, 3, "in_progress", base.Add(time.Minute), 7003))
	if got := store.Query(t, telemetrytest.DispatchRows, windowAt); got != "1:" {
		t.Errorf("control: the window once the store holds run 701's attempt 3, at an earlier status than listed, reads %q, want 1:", got)
	}
}

// After 13 hours with no record, each window of the 13 hours is a hole (no record yet). The readers'
// catch-up reads, as main sends them, overlap each other and the read before the stop; once they
// are recorded, with each run they list stored, no hole is left and reconciled_through is the end of
// the last one. A short record among them holds nothing back where a complete one covers the same
// windows. Read from a later since, the coverage starts at since: the records and windows before it
// are not read.
func TestACatchUpAfterThirteenHoursDownFillsEachHole(t *testing.T) {
	store := ledgerStore(t)
	const repository = "cybermonklabs/ledger-catch-up"
	base := ledgerBase()
	at := func(hours int) time.Time { return base.Add(time.Duration(hours) * time.Hour) }
	insertBusIn(t, store, ledgerRunDelivery(t, repository, 1001, 1, "completed", at(0).Add(10*time.Minute), 10011),
		ledgerRunDelivery(t, repository, 1002, 1, "completed", at(6).Add(10*time.Minute), 10021),
		ledgerRunDelivery(t, repository, 1003, 1, "completed", at(13).Add(10*time.Minute), 10031))
	record(t, store, "spend_loader", runsRead(repository, "before", at(0), at(1).Add(-time.Second), ledgerRun(1001, 1, at(0).Add(10*time.Minute))))
	if got := store.Query(t, telemetrytest.DispatchRows, "SELECT count(), min(window_start), groupUniqArray(reason) FROM events.delivery_coverage"+ledgerArgs(repository, ledgerSince())+
		" WHERE row = 'hole' AND window_start < '"+chTime(at(14))+"'"); got != "52\t"+chTime(at(1))+"\t['no record yet']" {
		t.Errorf("the holes of the 13 hours with no record: %q, want 52 from %s, each no record yet", got, chTime(at(1)))
	}
	short := runsRead(repository, "catch-up-short", at(5), at(14).Add(-time.Second), ledgerRun(1002, 1, at(6).Add(10*time.Minute)))
	short.total, short.pages[0].total = 2, 2
	record(t, store, "spend_loader",
		runsRead(repository, "catch-up-1", at(0), at(7).Add(-time.Second), ledgerRun(1001, 1, at(0).Add(10*time.Minute)), ledgerRun(1002, 1, at(6).Add(10*time.Minute))),
		short,
		runsRead(repository, "catch-up-2", at(6), at(14).Add(-time.Second), ledgerRun(1002, 1, at(6).Add(10*time.Minute)), ledgerRun(1003, 1, at(13).Add(10*time.Minute))))
	want := ledgerLines(hole(at(14), "no record yet"), reconciled(at(0), at(14)))
	if got := runCoverage(t, store, repository, at(14).Add(15*time.Minute)); got != want {
		t.Errorf("coverage after the catch-up:\n%s\nwant:\n%s", got, want)
	}
	want = ledgerLines(hole(at(14), "no record yet"), reconciled(at(6), at(14)))
	if got := runCoverageFrom(t, store, repository, at(6), at(14).Add(15*time.Minute)); got != want {
		t.Errorf("coverage read from %s:\n%s\nwant:\n%s", chTime(at(6)), got, want)
	}
}

// A record is the inserting login's: login and recorded_at are the server's, and an insert that
// names either is refused. Where insert_allow_materialized_columns = 1 lets an insert name them, the
// table's constraints refuse a login other than the inserting user, a recorded_at ahead of the
// store's clock and a repository not in lower case, so no reader records a read as another's;
// controls: the same inserts naming the login's own name and a past recorded_at are taken. The same
// read recorded again is one row. A refused insert sent again is refused again, and it and an
// incomplete record recorded twice advance no coverage. A record of a repository or kind outside
// the login's scope advances nothing, where the same record in its scope covers the windows.
func TestARecordIsTheInsertingLoginsAndCountsOnlyInItsScope(t *testing.T) {
	store := ledgerStore(t)
	const repository, outside, inside, rejected = "cybermonklabs/ledger-logins", "cybermonklabs/ledger-scope", "cybermonklabs/ledger-scope-control", "cybermonklabs/ledger-refused"
	base := ledgerBase()
	read := runsRead(repository, "r1", base, base.Add(15*time.Minute-time.Second))
	spendLoader := store.Client(ledgerLogin("spend_loader"))
	for column, value := range map[string]string{"login": "'renovate'", "recorded_at": "'" + chTime(base) + "'"} {
		if err := spendLoader.Exec(t.Context(), recordNaming(read, "", column, value)); !eventstoreaccess.IsCode(err, illegalColumn) {
			t.Errorf("spend_loader's insert that names %s = %v, want exception %d", column, err, illegalColumn)
		}
	}
	record(t, store, "spend_loader", read)
	record(t, store, "spend_loader", read)
	if got := store.Query(t, telemetrytest.DispatchRows, "SELECT login, count() FROM events.authoritative_reads FINAL WHERE repository = '"+repository+"' GROUP BY login"); got != "spend_loader\t1" {
		t.Errorf("the read spend_loader recorded twice is %q, want one row of login spend_loader", got)
	}

	const allow = " SETTINGS insert_allow_materialized_columns = 1"
	upper := runsRead("Cybermonklabs/Ledger-Logins", "upper-case", base, base.Add(15*time.Minute-time.Second))
	for _, refused := range []struct{ name, insert string }{
		{"naming the login trial_measure, whose scope holds the record", recordNaming(runsRead(rejected, "forged", base, base.Add(15*time.Minute-time.Second)), allow, "login", "'trial_measure'")},
		{"naming a recorded_at a day ahead", recordNaming(runsRead(rejected, "ahead", base, base.Add(15*time.Minute-time.Second)), allow, "recorded_at", "now64(3, 'UTC') + INTERVAL 1 DAY")},
		{"of a repository not in lower case", "INSERT INTO events.authoritative_reads (" + recordColumns + ") VALUES " + upper.values()},
	} {
		for attempt := range 2 {
			if err := spendLoader.Exec(t.Context(), refused.insert); !eventstoreaccess.IsCode(err, violatedConstraint) {
				t.Errorf("spend_loader's insert %s, sent %d times, = %v, want exception %d", refused.name, attempt+1, err, violatedConstraint)
			}
		}
	}
	for _, taken := range []struct{ name, insert string }{
		{"naming its own login", recordNaming(runsRead(repository, "own-login", base, base.Add(15*time.Minute-time.Second)), allow, "login", "'spend_loader'")},
		{"naming a recorded_at an hour back", recordNaming(runsRead(repository, "past", base, base.Add(15*time.Minute-time.Second)), allow, "recorded_at", "now64(3, 'UTC') - INTERVAL 1 HOUR")},
	} {
		if err := spendLoader.Exec(t.Context(), taken.insert); err != nil {
			t.Errorf("control: spend_loader's insert %s: %v", taken.name, err)
		}
	}
	if got := store.Query(t, telemetrytest.DispatchRows, "SELECT read_id, login FROM events.authoritative_reads FINAL WHERE lower(repository) = '"+repository+"' ORDER BY read_id"); got != "own-login\tspend_loader\npast\tspend_loader\nr1\tspend_loader" {
		t.Errorf("the records of %s are\n%s\nwant own-login, past and r1, each spend_loader's", repository, got)
	}
	short := runsRead(rejected, "short", base.Add(15*time.Minute), base.Add(30*time.Minute-time.Second), ledgerRun(901, 1, base.Add(16*time.Minute)))
	short.total, short.pages[0].total = 2, 2
	record(t, store, "spend_loader", short)
	record(t, store, "spend_loader", short)
	if got := store.Query(t, telemetrytest.DispatchRows, "SELECT read_id, count() FROM events.authoritative_reads FINAL WHERE repository = '"+rejected+"' GROUP BY read_id"); got != "short\t1" {
		t.Errorf("the records of %s are %q, want the short record alone, once: no refused insert is stored", rejected, got)
	}
	if got, want := runCoverage(t, store, rejected, base.Add(30*time.Minute)), ledgerLines(hole(base.Add(15*time.Minute), "short record"), reconciled(time.Time{}, time.Time{})); got != want {
		t.Errorf("coverage of %s after refused inserts and a short record, each sent twice:\n%s\nwant:\n%s", rejected, got, want)
	}

	record(t, store, "renovate", runsRead(outside, "runs", base, base.Add(time.Hour-time.Second)), jobsRead(outside, "jobs", 92, 1))
	record(t, store, "spend_loader", runsRead(inside, "runs", base, base.Add(time.Hour-time.Second)))
	if got := store.Query(t, telemetrytest.DispatchRows, "SELECT DISTINCT reason FROM events.authoritative_read_checks"+ledgerArgs(outside, ledgerSince())); got != "out of scope" {
		t.Errorf("renovate's records of workflow runs and jobs read %q, want out of scope", got)
	}
	if got := store.Query(t, telemetrytest.DispatchRows, "SELECT row, reason FROM events.delivery_coverage"+ledgerArgs(outside, ledgerSince())); got != "reconciled\tno matched window" {
		t.Errorf("renovate's records give the coverage %q, want no attempt row and no matched window", got)
	}
	if got := store.Query(t, telemetrytest.DispatchRows, "SELECT row, origin, reconciled_through FROM events.delivery_coverage"+ledgerArgs(inside, ledgerSince())+
		" WHERE row = 'reconciled'"); got != "reconciled\t"+chTime(base)+"\t"+chTime(base.Add(time.Hour)) {
		t.Errorf("control: spend_loader's same record in its scope gives %q, want the hour reconciled", got)
	}
}

// Each reader's view holds, for a repository, the coverage rows of the kinds its scope names there
// alone, and one scope row per such kind, which says what the store can certify for it. The scopes
// are the store reads of each reader's plan row, written out here. A login granted its own view
// alone reads it, as the view runs as its definer, and is refused the coverage of every reader.
// legion_reader, which holds no grant on the ledger, reads no object of it with either planner: with
// enable_analyzer = 0, ClickHouse 26.8.34.13 lets a login with no grant read a parameterized view of
// SQL SECURITY DEFINER (20270101010323_stored_views_one_snapshot), so each parameterized view that
// reads no other is of SQL SECURITY INVOKER. With the former planner each read is refused, or fails
// as it fails for legion_dispatch_reader, which holds the grant: that planner reads the view for no
// login. Controls: legion_dispatch_reader answers each read with the analyzer, and legion_reader
// reads, with the former planner, a parameterized view of SQL SECURITY DEFINER made here, as
// events.delivery_reader_kinds was.
func TestEachReaderViewHoldsItsOwnScopeAlone(t *testing.T) {
	store := ledgerStore(t)
	const mine, lane, sample, other = "cybermonklabs/ledger-views", "theorem-labs/agent-infra", "theorem-labs/ledger-sample", "other-owner/ledger-views"
	base := ledgerBase()
	insertBusIn(t, store, ledgerJobDelivery(t, mine, 801, 1, 8011, "success", 8011), ledgerJobDelivery(t, lane, 802, 1, 8021, "success", 8021))
	record(t, store, "spend_loader", runsRead(mine, "runs", base, base.Add(time.Hour-time.Second)))
	record(t, store, "trial_measure", jobsRead(mine, "jobs", 801, 1, ledgerJob(8011, 1, "success")))
	record(t, store, "ci_lane_alert", jobsRead(lane, "jobs", 802, 1, ledgerJob(8021, 1, "success")))

	githubKinds := "pull_request push repository repository_ruleset"
	scopes := []struct{ login, repository, kinds string }{
		{"spend_loader", sample, githubKinds + " workflow_job workflow_run"},
		{"spend_loader", mine, githubKinds + " workflow_job workflow_run"},
		{"spend_loader", other, githubKinds},
		{"ci_lane_alert", lane, "check_run deployment_review workflow_job workflow_run"},
		{"ci_lane_alert", sample, "check_run deployment_review"},
		{"deploy_state", lane, "deployment_status workflow_job workflow_run"},
		{"deploy_state", mine, "deployment_status"},
		{"trial_measure", sample, "workflow_job workflow_run"},
		{"trial_measure", mine, "workflow_job workflow_run"},
		{"trial_measure", other, ""},
		{"review_dates", mine, "issues"},
		{"renovate", lane, "pull_request push release"},
		{"memory_experiment", mine, "issue_comment pull_request pull_request_review"},
		{"board_audit", other, "push"},
		{"ctx_context_dispatch", sample, "issue_comment pull_request_review pull_request_review_comment"},
	}
	for _, scope := range scopes {
		got := strings.ReplaceAll(store.Query(t, telemetrytest.DispatchRows, "SELECT kind FROM events.delivery_coverage_"+scope.login+
			ledgerArgs(scope.repository, ledgerSince())+" WHERE row = 'scope' ORDER BY kind"), "\n", " ")
		if got != scope.kinds {
			t.Errorf("events.delivery_coverage_%s holds the kinds %q for %s, want %q", scope.login, got, scope.repository, scope.kinds)
		}
	}

	held := func(login, repository string) string {
		return strings.ReplaceAll(store.Query(t, telemetrytest.DispatchRows, "SELECT DISTINCT row, kind, run_id FROM events.delivery_coverage_"+login+
			ledgerArgs(repository, ledgerSince())+" WHERE row != 'scope' ORDER BY ALL"), "\t", " ")
	}
	for _, view := range []struct{ login, repository, want string }{
		{"spend_loader", mine, "attempt workflow_job 801\nhole workflow_run 0\nreconciled workflow_run 0"},
		{"spend_loader", lane, "attempt workflow_job 802\nreconciled workflow_run 0"},
		{"trial_measure", mine, "attempt workflow_job 801\nhole workflow_run 0\nreconciled workflow_run 0"},
		{"ci_lane_alert", mine, ""},
		{"ci_lane_alert", lane, "attempt workflow_job 802\nreconciled workflow_run 0"},
		{"deploy_state", lane, "attempt workflow_job 802\nreconciled workflow_run 0"},
		{"renovate", mine, ""},
		{"renovate", lane, ""},
	} {
		if got := held(view.login, view.repository); got != view.want {
			t.Errorf("events.delivery_coverage_%s holds of %s\n%s\nwant:\n%s", view.login, view.repository, got, view.want)
		}
	}
	if rows := count(t, store, "SELECT count() FROM events.delivery_coverage"+ledgerArgs(mine, ledgerSince())); rows == 0 {
		t.Error("control: the coverage of every reader holds no row of the test's repository, so the views' empty answers above prove nothing")
	}

	ledgerUser(t, store, "ledger_view_probe", "GRANT SELECT ON events.delivery_coverage_renovate TO ledger_view_probe")
	probe := ledgerLogin("ledger_view_probe")
	if got := store.Query(t, probe, "SELECT count() FROM events.delivery_coverage_renovate"+ledgerArgs(mine, ledgerSince())); got != "3" {
		t.Errorf("a login granted events.delivery_coverage_renovate alone reads %s rows of it, want renovate's 3 scope rows", got)
	}
	if _, err := store.Client(probe).Query(t.Context(), "SELECT count() FROM events.delivery_coverage"+ledgerArgs(mine, ledgerSince())); !eventstoreaccess.IsCode(err, accessDenied) {
		t.Errorf("that login reading events.delivery_coverage = %v, want ACCESS_DENIED", err)
	}

	const former = " SETTINGS enable_analyzer = 0"
	code := func(err error) int {
		var refused *eventstoreaccess.Error
		if errors.As(err, &refused) {
			return refused.Code
		}
		return 0
	}
	for _, object := range deliveryLedgerObjects {
		query := "SELECT count() FROM events." + object + ledgerObjectArgs(object, mine)
		store.Query(t, telemetrytest.DispatchRows, query)
		if got, err := store.Client(telemetrytest.Reader).Query(t.Context(), query); !eventstoreaccess.IsCode(err, accessDenied) {
			t.Errorf("%s as %s gave %q (%v), want ACCESS_DENIED", query, telemetrytest.Reader.User, strings.TrimSpace(got), err)
		}
		got, err := store.Client(telemetrytest.ReaderPlans).Query(t.Context(), query+former)
		if eventstoreaccess.IsCode(err, accessDenied) {
			continue
		}
		if _, granted := store.Client(telemetrytest.DispatchRows).Query(t.Context(), query+former); code(err) == 0 || code(err) != code(granted) {
			t.Errorf("%s as %s%s gave %q (%v), and as %s (%v): want ACCESS_DENIED, or the error the former planner gives the login that holds the grant",
				query, telemetrytest.ReaderPlans.User, former, strings.TrimSpace(got), err, telemetrytest.DispatchRows.User, granted)
		}
	}

	admin := store.Client(telemetrytest.Admin)
	const planted = "events.ledger_planner_probe"
	if err := admin.Exec(t.Context(), "CREATE OR REPLACE VIEW "+planted+" DEFINER = CURRENT_USER SQL SECURITY DEFINER AS "+
		"SELECT DISTINCT login, kind FROM events.delivery_reader_scopes WHERE repository = '*' OR repository = lower({repository:String})"); err != nil {
		t.Fatalf("control: make %s: %v", planted, err)
	}
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
		defer cancel()
		if err := admin.Exec(ctx, "DROP VIEW IF EXISTS "+planted); err != nil {
			t.Errorf("drop %s: %v", planted, err)
		}
	})
	query := "SELECT count() FROM " + planted + "(repository = '" + mine + "')"
	if got, err := store.Client(telemetrytest.ReaderPlans).Query(t.Context(), query+" SETTINGS enable_analyzer = 0"); err != nil || strings.TrimSpace(got) == "0" {
		t.Errorf("control: legion_reader reading %s with enable_analyzer = 0 gave %q (%v), want its rows: the engine no longer lets a login "+
			"with no grant read a parameterized view of SQL SECURITY DEFINER, so the refusals above do not show that the ledger guards against it",
			query, strings.TrimSpace(got), err)
	}
	if _, err := store.Client(telemetrytest.Reader).Query(t.Context(), query); !eventstoreaccess.IsCode(err, accessDenied) {
		t.Errorf("control: legion_reader reading %s with the analyzer = %v, want ACCESS_DENIED", query, err)
	}
}

// ledgerObjectArgs are the arguments a read of the ledger's object names, for repository.
func ledgerObjectArgs(object, repository string) string {
	switch object {
	case "ci_job_deliveries", "ci_run_deliveries", "authoritative_reads", "delivery_reader_scopes":
		return ""
	case "delivery_reader_kinds":
		return "(repository = '" + repository + "')"
	case "delivery_coverage_by_login":
		return "(login = 'renovate', repository = '" + repository + "', since = '" + chTime(ledgerSince()) + "')"
	default:
		return ledgerArgs(repository, ledgerSince())
	}
}

// requestSource matches what lets a ClickHouse query reach another host or run a program: a table
// function or engine that reads a URL, an object store, a remote server, a database, a dictionary
// or a program, and a refreshable view, which runs on a schedule.
var requestSource = regexp.MustCompile(`(?i)\b(url|urlCluster|s3|s3Cluster|gcs|azureBlobStorage|azureBlobStorageCluster|hdfs|hdfsCluster|remote|remoteSecure|cluster|clusterAllReplicas|mysql|postgresql|mongodb|redis|jdbc|odbc|executable|dictionary|dictGet\w*|iceberg\w*|deltaLake\w*|hudi\w*)\s*\(|\bREFRESH\b`)

// madeObject matches each table and view a migration makes, and names it.
var madeObject = regexp.MustCompile(`(?m)^CREATE (?:TABLE IF NOT EXISTS|MATERIALIZED VIEW IF NOT EXISTS|OR REPLACE VIEW) events\.(\w+)`)

// anyCreate matches each CREATE statement of a migration, whatever it makes.
var anyCreate = regexp.MustCompile(`(?im)^[ \t]*CREATE\b`)

// madeObjects names each table and view text makes, and counts its CREATE statements: a count above
// the names is a statement madeObject cannot read.
func madeObjects(text string) (made []string, creates int) {
	for _, match := range madeObject.FindAllStringSubmatch(text, -1) {
		made = append(made, match[1])
	}
	return made, len(anyCreate.FindAllString(text, -1))
}

// ledgerRequestSources names each of objects whose engine is none of the store's own or whose
// definition can send a request, and each object it could not read, as UNKNOWN.
func ledgerRequestSources(t *testing.T, store *telemetrytest.Store, objects []string) []string {
	t.Helper()
	answer := store.Query(t, telemetrytest.Admin, "SELECT name, engine, replaceAll(create_table_query, '\\n', ' ') FROM system.tables "+
		"WHERE database = 'events' AND name IN ('"+strings.Join(objects, "', '")+"') ORDER BY name")
	var found, read []string
	for line := range strings.Lines(answer) {
		fields := strings.SplitN(strings.TrimSuffix(line, "\n"), "\t", 3)
		if len(fields) != 3 {
			found = append(found, "UNKNOWN: unreadable row "+line)
			continue
		}
		read = append(read, fields[0])
		if !slices.Contains([]string{"ReplicatedReplacingMergeTree", "View", "MaterializedView"}, fields[1]) {
			found = append(found, fields[0]+" (engine "+fields[1]+")")
		}
		if match := requestSource.FindString(fields[2]); match != "" {
			found = append(found, fields[0]+" ("+match+")")
		}
	}
	for _, object := range objects {
		if !slices.Contains(read, object) {
			found = append(found, "UNKNOWN: events."+object+" is not in system.tables")
		}
	}
	return found
}

// usedTableFunctions reads each of views, with its arguments where it takes parameters, with the
// log comment, then answers the table functions system.query_log records for those reads, and how
// many of the reads it records.
func usedTableFunctions(t *testing.T, store *telemetrytest.Store, comment string, views []string, arguments map[string]string) (string, int) {
	t.Helper()
	for _, view := range views {
		if _, err := store.Client(telemetrytest.Admin).Query(t.Context(), "SELECT count() FROM events."+view+arguments[view]+" SETTINGS log_comment = '"+comment+"'"); err != nil {
			t.Errorf("read events.%s: %v", view, err)
		}
	}
	store.FlushLogs(t)
	answer := store.Query(t, telemetrytest.Admin, "SELECT arraySort(arrayDistinct(arrayMap(f -> lower(f), groupArrayArray(used_table_functions)))), count() FROM system.query_log "+
		"WHERE log_comment = '"+comment+"' AND type = 'QueryFinish'")
	functions, reads, _ := strings.Cut(answer, "\t")
	n, err := strconv.Atoi(reads)
	if err != nil {
		t.Fatalf("system.query_log's count of the reads: %q: %v", answer, err)
	}
	return functions, n
}

// The ledger sends no GitHub request, nor any other: its tables are the store's own engine, no
// definition of its tables and views names a table function, engine or dictionary that reaches
// another host or runs a program, and none is refreshed on a schedule. Reading every view uses no
// table function but values, the readers' scopes. The objects checked are each object the
// migration file makes. Controls: a view planted beside them that reads a URL is named by the same
// check, an object the store lacks is UNKNOWN, and a view planted over a table function is seen in
// the reads.
func TestTheDeliveryLedgerSendsNoRequest(t *testing.T) {
	store := migratedStore(t)
	objects := slices.Concat(deliveryLedgerObjects, []string{"ci_job_deliveries_mv", "ci_run_deliveries_mv"})
	text, err := telemetry.SchemaFiles.ReadFile(deliveryLedgerMigration)
	if err != nil {
		t.Fatal(err)
	}
	made, creates := madeObjects(string(text))
	if len(made) == 0 {
		t.Fatalf("UNKNOWN: found no CREATE statement in %s, so which objects it makes is not known", deliveryLedgerMigration)
	}
	if creates != len(made) {
		t.Errorf("UNKNOWN: %s holds %d CREATE statements, and the test names %d: each must make a table or view it reads", deliveryLedgerMigration, creates, len(made))
	}
	plantedText := string(text) + "\nCREATE DICTIONARY events.ledger_planted_dictionary (k UInt64) PRIMARY KEY k SOURCE(HTTP(url 'http://127.0.0.1:9/ledger' format 'CSV')) LAYOUT(FLAT()) LIFETIME(0);\n"
	if planted, plantedCreates := madeObjects(plantedText); plantedCreates != len(planted)+1 {
		t.Errorf("control: with a CREATE DICTIONARY planted, the file holds %d CREATE statements and the test names %d, want one statement more than names", plantedCreates, len(planted))
	}
	if got, want := slices.Sorted(slices.Values(made)), slices.Sorted(slices.Values(objects)); !slices.Equal(got, want) {
		t.Errorf("%s makes %v, and the test checks %v: each object it makes must be checked", deliveryLedgerMigration, got, want)
	}
	if found := ledgerRequestSources(t, store, objects); len(found) > 0 {
		t.Errorf("the ledger's objects that could send a request: %v", found)
	}
	views := slices.DeleteFunc(slices.Clone(deliveryLedgerObjects), func(name string) bool {
		return slices.Contains([]string{"ci_job_deliveries", "ci_run_deliveries", "authoritative_reads"}, name)
	})
	arguments, problems := sampleArguments(t, store)
	for _, problem := range problems {
		t.Error(problem)
	}
	comment := fmt.Sprintf("ledger-requests-%d", time.Now().UnixNano())
	if functions, reads := usedTableFunctions(t, store, comment, views, arguments); functions != "['values']" || reads != len(views) {
		t.Errorf("the reads of the ledger's %d views used the table functions %s in %d logged reads, want ['values'] in %d", len(views), functions, reads, len(views))
	}

	admin := store.Client(telemetrytest.Admin)
	planted := []string{"CREATE VIEW events.ledger_planted_request AS SELECT * FROM url('http://127.0.0.1:9/ledger', 'CSV', 'x String')",
		"CREATE VIEW events.ledger_planted_function AS SELECT * FROM numbers(1)"}
	for _, statement := range planted {
		if err := admin.Exec(t.Context(), statement); err != nil {
			t.Fatalf("control: %s: %v", statement, err)
		}
	}
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
		defer cancel()
		for _, view := range []string{"ledger_planted_request", "ledger_planted_function"} {
			if err := admin.Exec(ctx, "DROP VIEW IF EXISTS events."+view); err != nil {
				t.Errorf("drop events.%s: %v", view, err)
			}
		}
	})
	if found := ledgerRequestSources(t, store, slices.Concat(objects, []string{"ledger_planted_request"})); !slices.ContainsFunc(found, func(name string) bool { return strings.HasPrefix(name, "ledger_planted_request (url(") }) {
		t.Errorf("control: the check names %v, not the planted view that reads a URL", found)
	}
	if found := ledgerRequestSources(t, store, slices.Concat(objects, []string{"ledger_missing"})); !slices.Contains(found, "UNKNOWN: events.ledger_missing is not in system.tables") {
		t.Errorf("control: the check names %v, not the object it could not read as UNKNOWN", found)
	}
	control := fmt.Sprintf("ledger-requests-control-%d", time.Now().UnixNano())
	if functions, reads := usedTableFunctions(t, store, control, slices.Concat(views, []string{"ledger_planted_function"}), arguments); functions != "['numbers','values']" || reads != len(views)+1 {
		t.Errorf("control: the reads with a view over numbers() used %s in %d logged reads, want ['numbers','values'] in %d", functions, reads, len(views)+1)
	}
}
