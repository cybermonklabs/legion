package api

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"maps"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/logtest"
)

type repairIssue struct {
	Key    string   `json:"key"`
	Status string   `json:"status"`
	Parent *string  `json:"parent"`
	Labels []string `json:"labels"`
}

var repairSyntheticIssues = []repairIssue{
	{Key: "ACME-901", Status: "done"},
	{Key: "ACME-902", Status: "backlog", Parent: new("ACME-901")},
	{Key: "ACME-903", Status: "triage", Parent: new("ACME-902")},
	{Key: "ACME-911", Status: "icebox"},
	{Key: "ACME-912", Status: "triage", Parent: new("ACME-911")},
	{Key: "ACME-913", Status: "backlog", Parent: new("ACME-912")},
	{Key: "ACME-914", Status: "in_progress", Parent: new("ACME-913")},
	{Key: "ACME-921", Status: "done"},
	{Key: "ACME-922", Status: "done", Parent: new("ACME-921")},
	{Key: "ACME-923", Status: "todo", Parent: new("ACME-922")},
	{Key: "ACME-931", Status: "done"},
	{Key: "ACME-932", Status: "done", Parent: new("ACME-931")},
	{Key: "ZETA-2001", Status: "done"},
	{Key: "ACME-941", Status: "todo", Parent: new("ZETA-2001")},
	{Key: "ACME-951", Status: "done"},
	{Key: "ZETA-2002", Status: "todo", Parent: new("ACME-951")},
}

var repairMoved = []string{"ACME-22", "ACME-901", "ACME-921", "ACME-922", "ACME-951", "ZETA-1407", "ZETA-1473", "ZETA-2001", "ZETA-60"}

func repairMovedIn(projects ...string) []string {
	var moved []string
	for _, key := range repairMoved {
		project, _, _ := strings.Cut(key, "-")
		if slices.Contains(projects, project) {
			moved = append(moved, key)
		}
	}
	return moved
}

type repairRig struct {
	ruleRig
	loaded map[string]repairIssue
	keys   []string
}

func newRepairRig(t *testing.T) repairRig {
	t.Helper()
	ctx := context.Background()
	rig := newRuleRig(t, false)
	createTestProject(t, rig.handler, "ZETA")
	data, err := os.ReadFile(filepath.Join("testdata", "parent-status-repair", "chains.jsonl"))
	if err != nil {
		t.Fatalf("read the captured chains: %v", err)
	}
	var issues []repairIssue
	for line := range strings.Lines(string(data)) {
		var issue repairIssue
		if err := json.Unmarshal([]byte(line), &issue); err != nil {
			t.Fatalf("decode the captured issue %q: %v", line, err)
		}
		issues = append(issues, issue)
	}
	issues = append(issues, repairSyntheticIssues...)
	loaded := make(map[string]repairIssue, len(issues))
	for _, issue := range issues {
		if issue.Labels == nil {
			issue.Labels = []string{}
		}
		loaded[issue.Key] = issue
	}
	batch := &pgx.Batch{}
	for inserted := map[string]bool{}; len(inserted) < len(issues); {
		progressed := false
		for _, issue := range issues {
			if inserted[issue.Key] || (issue.Parent != nil && !inserted[*issue.Parent]) {
				continue
			}
			project, digits, _ := strings.Cut(issue.Key, "-")
			number, err := strconv.Atoi(digits)
			if err != nil {
				t.Fatalf("the fixture's key %s has no number: %v", issue.Key, err)
			}
			batch.Queue(`
				insert into issues (key, project_key, number, title, status, parent_key, labels, created_by, rank, closed_at)
				values ($1, $2, $3, $4, $5::text, $6, $7, '{"kind":"user","id":"alice"}', $8, case when $5::text = 'done' then now() end)
			`, issue.Key, project, number, "Issue "+issue.Key, issue.Status, issue.Parent, loaded[issue.Key].Labels, fmt.Sprintf("U%06d", number))
			inserted[issue.Key], progressed = true, true
		}
		if !progressed {
			t.Fatalf("the fixture names a parent it does not hold: %d of %d issues loaded", len(inserted), len(issues))
		}
	}
	batch.Queue(`update projects set next_number = (select max(number) + 1 from issues where project_key = projects.key) where key in ('ACME', 'ZETA')`)
	if err := rig.database.Pool.SendBatch(ctx, batch).Close(); err != nil {
		t.Fatalf("load the fixture: %v", err)
	}
	return repairRig{ruleRig: rig, loaded: loaded, keys: slices.Sorted(maps.Keys(loaded))}
}

func repairAtBoot(ctx context.Context, deps Deps, projects []string) error {
	rule, err := NewParentStatusRule(ctx, deps.Store.Pool, projects)
	if err != nil {
		return err
	}
	deps.ParentStatusRule = rule
	boot, err := runParentStatusRepairAtBoot(ctx, deps)
	if boot != nil {
		boot.detached.Wait()
	}
	return err
}

func (rig repairRig) repair(t *testing.T, projects ...string) []slog.Record {
	t.Helper()
	records := &logtest.Recorder{}
	deps := rig.deps
	deps.Logger = slog.New(records)
	if err := repairAtBoot(t.Context(), deps, projects); err != nil {
		t.Fatalf("the repair of %v at a start: %v", projects, err)
	}
	return records.Records()
}

func (rig repairRig) stored(t *testing.T) map[string]repairIssue {
	t.Helper()
	rows, err := rig.database.Pool.Query(context.Background(), `select key, status, parent_key, labels from issues where key = any($1)`, rig.keys)
	if err != nil {
		t.Fatalf("read the fixture's issues: %v", err)
	}
	issues, err := pgx.CollectRows(rows, pgx.RowToStructByPos[repairIssue])
	if err != nil {
		t.Fatalf("read the fixture's issues: %v", err)
	}
	stored := make(map[string]repairIssue, len(issues))
	for _, issue := range issues {
		stored[issue.Key] = issue
	}
	return stored
}

func (rig repairRig) repaired(projects ...string) map[string]repairIssue {
	repaired := maps.Clone(rig.loaded)
	for _, key := range repairMovedIn(projects...) {
		issue := repaired[key]
		issue.Status = "in_progress"
		repaired[key] = issue
	}
	return repaired
}

func (rig repairRig) requireIssues(t *testing.T, want map[string]repairIssue) {
	t.Helper()
	stored := rig.stored(t)
	for _, key := range rig.keys {
		got, wanted := stored[key], want[key]
		if got.Status != wanted.Status || !stringPointersEqual(got.Parent, wanted.Parent) || !slices.Equal(got.Labels, wanted.Labels) {
			t.Errorf("%s is %s under %s with labels %q, want %s under %s with labels %q",
				key, got.Status, repairParentName(got.Parent), got.Labels, wanted.Status, repairParentName(wanted.Parent), wanted.Labels)
		}
	}
}

func repairParentName(parent *string) string {
	if parent == nil {
		return "no parent"
	}
	return *parent
}

func (rig repairRig) requireClosedAtCleared(t *testing.T, keys []string) {
	t.Helper()
	var closed []string
	if err := rig.database.Pool.QueryRow(context.Background(), `
		select coalesce(array_agg(key order by key), '{}') from issues where key = any($1) and closed_at is not null
	`, keys).Scan(&closed); err != nil {
		t.Fatalf("read closed_at: %v", err)
	}
	if len(closed) != 0 {
		t.Errorf("%v still hold a closed_at after the repair, want each reopened", closed)
	}
}

func requireLoggedReopened(t *testing.T, records []slog.Record, reopened int) {
	t.Helper()
	var counts []string
	for _, record := range records {
		record.Attrs(func(attribute slog.Attr) bool {
			if attribute.Key == "reopened" {
				counts = append(counts, record.Level.String()+" "+attribute.Value.String())
			}
			return true
		})
	}
	if want := []string{"INFO " + strconv.Itoa(reopened)}; !slices.Equal(counts, want) {
		t.Errorf("the repair logged the reopened counts %q, want one line %q", counts, want)
	}
}

func TestTheRepairMovesEachClosedIssueOverAnOpenOneToInProgress(t *testing.T) {
	t.Parallel()
	rig := newRepairRig(t)
	records := rig.repair(t, "ACME", "ZETA")
	rig.requireIssues(t, rig.repaired("ACME", "ZETA"))
	rig.requireClosedAtCleared(t, repairMoved)
	requireLoggedReopened(t, records, len(repairMoved))
}

func TestTheRepairTouchesOnlyTheListedProjects(t *testing.T) {
	t.Parallel()
	rig := newRepairRig(t)
	records := rig.repair(t, "ACME")
	rig.requireIssues(t, rig.repaired("ACME"))
	requireLoggedReopened(t, records, len(repairMovedIn("ACME")))
}

func TestReopenCommentsDoNotNameIssuesOfAnotherProject(t *testing.T) {
	t.Parallel()
	rig := newRepairRig(t)
	seedExec(t, rig.database, "make ZETA private", `update projects set visibility = 'private', owner = 'alice' where key = 'ZETA'`)
	rig.repair(t, "ACME")
	named := storedComments(t, rig.database, "ACME-901")
	if len(named) != 1 || !strings.Contains(named[0], "ACME-902") {
		t.Fatalf("same-project repair comment = %q, want it to name ACME-902", named)
	}
	checkCrossProject := func(t *testing.T, comments []string, hidden string) {
		t.Helper()
		if len(comments) != 1 || !strings.Contains(comments[0], "below it") || strings.Contains(comments[0], hidden) {
			t.Errorf("repair comment = %q, want an explanation that does not name %s", comments, hidden)
		}
	}
	checkCrossProject(t, storedComments(t, rig.database, "ACME-951"), "ZETA-2002")

	other := newListedRuleRig(t)
	parent := other.fileIn(t, ruleProject, "Public parent", "in_progress", "")
	child := other.fileIn(t, ruleUnlistedProject, "Private child", "done", parent)
	setIssueStatus(t, other.handler, parent, "done")
	seedExec(t, other.database, "make the child's project private", `update projects set visibility = 'private', owner = 'alice' where key = $1`, ruleUnlistedProject)
	closedAt := latestIssueSeq(t, other.database, parent)
	setIssueStatus(t, other.handler, child, "todo")
	checkCrossProject(t, storedComments(t, other.database, parent), child)

	wantStatus(t, "Bob cannot read the private child", dispatchRequest(t, other.handler, http.MethodGet,
		"/api/v1/issues/"+child, nil, "bob"), http.StatusNotFound)
	feed := fmt.Sprintf("/api/v1/issues/%s/events?after=%d", parent, closedAt)
	owner := wantStatus(t, "read the parent feed as the child's project owner",
		dispatchRequest(t, other.handler, http.MethodGet, feed, nil, "alice"), http.StatusOK)
	if !strings.Contains(owner.Body.String(), `"type":"child.status"`) || !strings.Contains(owner.Body.String(), child) {
		t.Fatalf("the authorized feed did not supply the private child status: %s", owner.Body)
	}
	readForHistory := func(caption, path string) *httptest.ResponseRecorder {
		request := newDispatchRequest(t, http.MethodGet, path, nil, "bob")
		request.Header.Set("Dispatch-Issue-History", "own")
		answer := httptest.NewRecorder()
		other.handler.ServeHTTP(answer, request)
		return wantStatus(t, caption, answer, http.StatusOK)
	}
	public := readForHistory("read the parent feed without access to the child", feed)
	if strings.Contains(public.Body.String(), child) || strings.Contains(public.Body.String(), `"type":"child.status"`) ||
		!strings.Contains(public.Body.String(), `"id":"parent-status-rule"`) {
		t.Fatalf("the public feed hid the repair or disclosed the private child: %s", public.Body)
	}
	through := fmt.Sprint(latestIssueSeq(t, other.database, parent))
	if got := public.Header().Get("Dispatch-Issue-History"); got != through {
		t.Fatalf("the public feed covers revision %q, want %s", got, through)
	}
	excluded := readForHistory("read the parent feed with explicit event exclusions", feed+"&exclude_types=issue.updated")
	if excluded.Header().Get("Dispatch-Issue-History") != "" {
		t.Fatal("an excluded parent status event cannot certify a complete issue history")
	}
	lost, err := other.database.Pool.Exec(t.Context(), `delete from events
		where issue_key = $1 and type = 'issue.updated' and actor->>'id' = 'parent-status-rule' and seq > $2`, parent, closedAt)
	if err != nil || lost.RowsAffected() != 1 {
		t.Fatalf("remove one stored parent status event from the fixture: %v, changed %d", err, lost.RowsAffected())
	}
	incomplete := readForHistory("read the parent feed with an actual stored hole", feed)
	if got := incomplete.Header().Get("Dispatch-Issue-History"); got != "" {
		t.Fatalf("the feed certified missing parent history through %s", got)
	}
}

func TestASecondStartRepairsNothing(t *testing.T) {
	t.Parallel()
	rig := newRepairRig(t)
	rig.repair(t, "ACME", "ZETA")
	rig.requireIssues(t, rig.repaired("ACME", "ZETA"))
	repaired := databaseFingerprint(t, rig.database)
	rig.repair(t, "ACME", "ZETA")
	assertUnchanged(t, "a second start's repair", repaired, databaseFingerprint(t, rig.database))
}

func TestTheRepairWritesWhatAReopenWrites(t *testing.T) {
	t.Parallel()
	rig := newRepairRig(t)
	asked := rig.file(t, "Closed over its open child with an ask", "in_progress", "")
	ask := createSessionAsk(t, rig.handler, asked, "Is this still needed?")
	rig.file(t, "Open child of the asked issue", "todo", asked)
	setIssueStatus(t, rig.handler, asked, "done")
	if got := readBlockAsk(t, rig.handler, ask); got.State == "open" {
		t.Fatalf("the close of %s left its ask %s open, want it withdrawn", asked, ask)
	}
	var after int64
	if err := rig.database.Pool.QueryRow(context.Background(), `select coalesce(max(id), 0) from events`).Scan(&after); err != nil {
		t.Fatalf("read the last event: %v", err)
	}
	rig.repair(t, "ACME", "ZETA")
	if got := readBlockAsk(t, rig.handler, ask); got.State != "open" {
		t.Errorf("the ask %s that the close of %s withdrew is %s after the repair, want it open again", ask, asked, got.State)
	}

	moved := append(slices.Clone(repairMoved), asked)
	var want []string
	for _, key := range moved {
		parent := "null"
		if above := rig.loaded[key].Parent; above != nil {
			parent = strconv.Quote(*above)
			want = append(want, fmt.Sprintf(`child.status %s child_key="%s" from="done" to="in_progress"`, *above, key))
		}
		want = append(want, fmt.Sprintf(`issue.updated %s key="%s" status="in_progress" parent=%s changed=["status","closed_at"]`, key, key, parent))
	}
	slices.Sort(want)
	rows, err := rig.database.Pool.Query(context.Background(), `
		select type, issue_key, actor ->> 'kind', actor ->> 'id', payload from events
		where type in ('issue.updated', 'child.status', 'child.removed') and id > $1
		order by id
	`, after)
	if err != nil {
		t.Fatalf("read the repair's events: %v", err)
	}
	type storedEvent struct {
		kind, issue, actorKind, actorID string
		payload                         map[string]json.RawMessage
	}
	stored, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (storedEvent, error) {
		var event storedEvent
		err := row.Scan(&event.kind, &event.issue, &event.actorKind, &event.actorID, &event.payload)
		return event, err
	})
	if err != nil {
		t.Fatalf("read the repair's events: %v", err)
	}
	got := make([]string, 0, len(stored))
	for _, event := range stored {
		if event.actorKind != parentStatusRuleActor.Kind || event.actorID != parentStatusRuleActor.ID {
			t.Errorf("the %s of %s was written by %s:%s, want Dispatch's system actor %s:%s",
				event.kind, event.issue, event.actorKind, event.actorID, parentStatusRuleActor.Kind, parentStatusRuleActor.ID)
		}
		fields := []string{"key", "status", "parent", "changed"}
		switch event.kind {
		case "child.removed":
			fields = []string{"child_key"}
		case "child.status":
			fields = []string{"child_key", "from", "to"}
		}
		line := event.kind + " " + event.issue
		for _, field := range fields {
			compact := string(event.payload[field])
			if field == "changed" {
				var changed []string
				_ = json.Unmarshal(event.payload[field], &changed)
				encoded, _ := json.Marshal(changed)
				compact = string(encoded)
			}
			line += " " + field + "=" + compact
		}
		got = append(got, line)
	}
	slices.Sort(got)
	if !slices.Equal(got, want) {
		t.Errorf("the repair's events are\n%s\nwant\n%s", strings.Join(got, "\n"), strings.Join(want, "\n"))
	}
}

func TestTwoStartsTogetherRepairEachIssueOnce(t *testing.T) {
	t.Parallel()
	rig := newRepairRig(t)
	second := rig.deps
	second.Store = storetest.SecondProcess(t, rig.database)
	starts := []Deps{rig.deps, second}
	failed := make([]error, len(starts))
	begin := make(chan struct{})
	var started sync.WaitGroup
	for index, deps := range starts {
		started.Go(func() {
			<-begin
			failed[index] = repairAtBoot(t.Context(), deps, []string{"ACME", "ZETA"})
		})
	}
	close(begin)
	started.Wait()
	for index, err := range failed {
		if err != nil {
			t.Errorf("start %d of the two answered %v, want no error", index+1, err)
		}
	}
	rig.requireIssues(t, rig.repaired("ACME", "ZETA"))
	rows, err := rig.database.Pool.Query(context.Background(), `
		select issue_key from events where type = 'issue.updated' and payload ->> 'status' = 'in_progress' and issue_key = any($1)
		order by issue_key
	`, repairMoved)
	if err != nil {
		t.Fatalf("read the repair's writes: %v", err)
	}
	written, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		t.Fatalf("read the repair's writes: %v", err)
	}
	if !slices.Equal(written, repairMoved) {
		t.Errorf("the two starts moved %q to in_progress, want each of %q once", written, repairMoved)
	}
}

func TestTheRepairWaitsForItsSetting(t *testing.T) {
	t.Parallel()
	rig := newRepairRig(t)
	before := databaseFingerprint(t, rig.database)
	counter := &storetest.StatementCounter{}
	deps := rig.deps
	deps.Store = storetest.TracedStore(t, rig.database, counter)
	sent := counter.Count()
	if err := repairAtBoot(t.Context(), deps, nil); err != nil {
		t.Fatalf("the repair with no project listed: %v", err)
	}
	if made := counter.Count() - sent; made != 0 {
		t.Errorf("the repair with no project listed sent %d statements, want none", made)
	}
	assertUnchanged(t, "the repair with no project listed", before, databaseFingerprint(t, rig.database))
	rig.requireIssues(t, rig.loaded)
}

func TestAStartRefusesAProjectNoneHas(t *testing.T) {
	t.Parallel()
	rig := newRepairRig(t)
	before := databaseFingerprint(t, rig.database)
	err := repairAtBoot(t.Context(), rig.deps, []string{"ACME", "NOPE"})
	if err == nil || !strings.Contains(err.Error(), "DISPATCH_PARENT_STATUS_RULE_PROJECTS") || !strings.Contains(err.Error(), "NOPE") ||
		strings.Contains(err.Error(), "ACME") {
		t.Errorf("a start listing ACME and the missing NOPE answered %v, want an error that names the setting and NOPE alone", err)
	}
	assertUnchanged(t, "a start refused for a missing project", before, databaseFingerprint(t, rig.database))
}

func TestARepairReportsFailureAfterRepairingItsOtherIssues(t *testing.T) {
	t.Parallel()
	rig := newRepairRig(t)
	if _, err := rig.database.Pool.Exec(context.Background(), `
		create function refuse_acme_921() returns trigger language plpgsql as $$
		begin
			if new.key = 'ACME-921' then raise exception 'the test refuses the update of ACME-921'; end if;
			return new;
		end $$;
		create trigger refuse_acme_921 before update on issues for each row execute function refuse_acme_921();
	`); err != nil {
		t.Fatalf("refuse the update of ACME-921: %v", err)
	}
	logged := &logtest.Recorder{}
	deps := rig.deps
	deps.Logger = slog.New(logged)
	if err := repairAtBoot(t.Context(), deps, []string{"ACME", "ZETA"}); err == nil {
		t.Fatal("repair returned success while two closed issues still held an open issue")
	}
	want := rig.repaired("ACME", "ZETA")
	for _, key := range []string{"ACME-921", "ACME-922"} {
		want[key] = rig.loaded[key]
	}
	rig.requireIssues(t, want)
	var failed, reopened []string
	for _, record := range logged.Records() {
		record.Attrs(func(attribute slog.Attr) bool {
			switch attribute.Key {
			case "issue":
				if record.Level == slog.LevelError {
					failed = append(failed, attribute.Value.String())
				}
			case "failed":
				reopened = append(reopened, "failed="+attribute.Value.String())
			}
			return true
		})
	}
	if !slices.Equal(failed, []string{"ACME-922", "ACME-921"}) {
		t.Errorf("the repair logged failed reopens of %q, want ACME-922 and then ACME-921, nearest the open ACME-923 first", failed)
	}
	if !slices.Equal(reopened, []string{"failed=2"}) {
		t.Errorf("the repair's count line holds %q, want failed=2", reopened)
	}
}

func TestARepairLeavesAnIssueWhoseOpenIssueClosedSinceItsRead(t *testing.T) {
	t.Parallel()
	rig := newRepairRig(t)
	rule, err := NewParentStatusRule(t.Context(), rig.database.Pool, []string{"ACME", "ZETA"})
	if err != nil {
		t.Fatalf("make the rule: %v", err)
	}
	repairs, err := readParentStatusRepairs(t.Context(), rig.database.Pool, rule)
	if err != nil {
		t.Fatalf("read the repair's candidates: %v", err)
	}
	index := slices.IndexFunc(repairs, func(repair parentStatusRepair) bool { return repair.key == "ACME-921" })
	if index < 0 {
		t.Fatalf("the repair's candidates %+v hold no ACME-921", repairs)
	}
	if _, err := rig.database.Pool.Exec(t.Context(), `update issues set status = 'done', closed_at = now() where key = 'ACME-923'`); err != nil {
		t.Fatalf("close ACME-923: %v", err)
	}
	before := databaseFingerprint(t, rig.database)
	deps := rig.deps
	deps.ParentStatusRule = rule
	s := &server{deps: deps}
	written, err := s.writeIssue(t.Context(), repairs[index].call(t.Context()))
	if err != nil {
		t.Fatalf("the reopen of ACME-921: %v", err)
	}
	if written.wrote {
		t.Errorf("the reopen of ACME-921 wrote, with no open issue below it any more")
	}
	assertUnchanged(t, "the reopen of an issue with nothing open below it", before, databaseFingerprint(t, rig.database))
}
