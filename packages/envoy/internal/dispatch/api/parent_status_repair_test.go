// parent_status_repair_test.go holds the tests of the start-up repair of rule 1, a closed issue
// has no open issue below it: at each start, in each project that
// DISPATCH_PARENT_STATUS_RULE_PROJECTS lists, each closed issue with an open issue below it moves
// to in_progress, written as a child's reopen writes each closed issue above it
// (TestAChildsReopenUnderAClosedParentMovesEachClosedAncestorToInProgress), and the start logs how
// many it moved. No link changes, no held issue moves, and a second start changes nothing. The
// tests run it over the chains captured from a deployment on 2026-11-20, stored with neutral keys
// (testdata/parent-status-repair/chains.jsonl), and over a few rows beside them for the cases the
// chains lack.
package api

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"maps"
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

// repairIssue is an issue as the repair's tests load it and read it back.
type repairIssue struct {
	Key    string   `json:"key"`
	Status string   `json:"status"`
	Parent *string  `json:"parent"`
	Labels []string `json:"labels"`
}

// repairSyntheticIssues are the rows beside the captured chains, for the cases the chains lack: a
// closed issue (ACME-901) over a held one (ACME-902) over an open one (ACME-903); held issues
// (ACME-911 to ACME-913) over one in work (ACME-914), under no closed issue; two closed issues
// (ACME-921 over ACME-922) over an open one (ACME-923); a closed tree with nothing open in it
// (ACME-931 over ACME-932); and two trees across the projects, a closed ZETA issue (ZETA-2001)
// over an open ACME one (ACME-941), and a closed ACME issue (ACME-951) over an open ZETA one
// (ZETA-2002).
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

// repairMoved is each closed issue of the fixture that has an open issue below it, which the
// repair moves to in_progress where its project is listed, in key order: ACME-22 over the held
// ACME-79, ACME-901 over the held ACME-902, ACME-921 and ACME-922 over the open ACME-923, ACME-951
// over the open ZETA-2002 of the other project, and ZETA-60, ZETA-1407 and ZETA-1473, each over
// open children, and ZETA-2001 over the open ACME-941 of the other project. Every other closed
// issue of the fixture has nothing open below it and stays closed.
var repairMoved = []string{"ACME-22", "ACME-901", "ACME-921", "ACME-922", "ACME-951", "ZETA-1407", "ZETA-1473", "ZETA-2001", "ZETA-60"}

// repairMovedIn is each issue of repairMoved whose own project is one of projects: the rule reopens
// no issue of a project it does not list, whatever the project of the open issue below it.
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

// repairRig is a server, with the rule off, whose database holds the fixture as a start finds it
// before the repair: the captured chains and the synthetic rows.
type repairRig struct {
	ruleRig
	// loaded is each issue of the fixture as loaded, by key, and keys is their keys.
	loaded map[string]repairIssue
	keys   []string
}

// newRepairRig loads the fixture into a server's database, in one batch: every parent before its
// children, each issue with its key, number, status, parent and labels, a closed one with its
// closed_at, and each project's next_number past its largest number. Every parent that the
// fixture names is in it.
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

// repairAtBoot runs the start-up repair for projects, the projects
// DISPATCH_PARENT_STATUS_RULE_PROJECTS lists, as a process's start does: it makes the rule from
// them (NewParentStatusRule), which refuses a project no row has, and runs the repair with deps
// holding it. It answers the first error.
func repairAtBoot(ctx context.Context, deps Deps, projects []string) error {
	rule, err := NewParentStatusRule(ctx, deps.Store.Pool, projects)
	if err != nil {
		return err
	}
	deps.ParentStatusRule = rule
	return RunParentStatusRepairAtBoot(ctx, deps)
}

// repair runs the start-up repair for projects with a logger of its own, fails t on its error, and
// answers what it logged.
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

// stored is each issue of the fixture as the database holds it now.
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

// repaired is the fixture as the repair for projects leaves it: each issue of repairMovedIn in
// in_progress, and every other status, every link and every label as loaded.
func (rig repairRig) repaired(projects ...string) map[string]repairIssue {
	repaired := maps.Clone(rig.loaded)
	for _, key := range repairMovedIn(projects...) {
		issue := repaired[key]
		issue.Status = "in_progress"
		repaired[key] = issue
	}
	return repaired
}

// requireIssues fails t for each issue of the fixture that the database does not hold as want
// holds it: its status, its parent and its labels.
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

// repairParentName is a parent as a failure names it.
func repairParentName(parent *string) string {
	if parent == nil {
		return "no parent"
	}
	return *parent
}

// requireClosedAtCleared fails t unless no issue of keys holds a closed_at.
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

// requireLoggedReopened requires an INFO record with the repair count and the time to read candidates.
func requireLoggedReopened(t *testing.T, records []slog.Record, reopened int) {
	t.Helper()
	var counts []string
	for _, record := range records {
		if record.Message != "dispatch: parent status repair finished" {
			continue
		}
		var count, elapsed slog.Value
		record.Attrs(func(attribute slog.Attr) bool {
			switch attribute.Key {
			case "reopened":
				count = attribute.Value
			case "read_ms":
				elapsed = attribute.Value
			}
			return true
		})
		counts = append(counts, record.Level.String()+" "+count.String())
		if elapsed.Kind() != slog.KindInt64 || elapsed.Int64() < 0 {
			t.Errorf("the repair reported reopened=%s with read_ms=%v, want a nonnegative integer duration in milliseconds", count, elapsed)
		}
	}
	if want := []string{"INFO " + strconv.Itoa(reopened)}; !slices.Equal(counts, want) {
		t.Errorf("the repair logged the reopened counts %q, want one line %q", counts, want)
	}
}

// TestTheRepairMovesEachClosedIssueOverAnOpenOneToInProgress: at a start that lists both of the
// fixture's projects, each closed issue with an open issue below it moves to in_progress and holds
// no closed_at, a closed issue over another closed one over an open one included (ACME-921). No
// link changes, no held issue moves, no other status moves, and a closed issue with nothing open
// below it stays closed. The start logs, at INFO, how many issues it reopened.
func TestTheRepairMovesEachClosedIssueOverAnOpenOneToInProgress(t *testing.T) {
	t.Parallel()
	rig := newRepairRig(t)
	records := rig.repair(t, "ACME", "ZETA")
	rig.requireIssues(t, rig.repaired("ACME", "ZETA"))
	rig.requireClosedAtCleared(t, repairMoved)
	requireLoggedReopened(t, records, len(repairMoved))
}

// TestTheRepairTouchesOnlyTheListedProjects: at a start that lists ACME alone, the repair moves
// ACME's closed issues over open ones to in_progress and leaves every issue of ZETA as loaded,
// its closed issues over open children among them.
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

	// An ordinary reopen restores an ancestor with the same boundary for its comment.
	other := newListedRuleRig(t)
	parent := other.fileIn(t, ruleProject, "Public parent", "in_progress", "")
	child := other.fileIn(t, ruleUnlistedProject, "Private child", "done", parent)
	setIssueStatus(t, other.handler, parent, "done")
	seedExec(t, other.database, "make the child's project private", `update projects set visibility = 'private', owner = 'alice' where key = $1`, ruleUnlistedProject)
	setIssueStatus(t, other.handler, child, "todo")
	checkCrossProject(t, storedComments(t, other.database, parent), child)
}

// TestASecondStartRepairsNothing: the repair runs at every start, and a start after one that
// repaired the fixture changes nothing: no row, no event and no comment is written.
func TestASecondStartRepairsNothing(t *testing.T) {
	t.Parallel()
	rig := newRepairRig(t)
	rig.repair(t, "ACME", "ZETA")
	rig.requireIssues(t, rig.repaired("ACME", "ZETA"))
	repaired := databaseFingerprint(t, rig.database)
	rig.repair(t, "ACME", "ZETA")
	assertUnchanged(t, "a second start's repair", repaired, databaseFingerprint(t, rig.database))
}

// TestTheRepairWritesWhatAReopenWrites: each issue the repair moves gets what a reopen writes: an
// issue.updated of Dispatch's system actor whose payload holds the fields the daemon's
// decodeDispatchEvent reads (packages/daemon/internal/intake/decode.go) - the key, status
// in_progress, the parent kept, and changed status and closed_at - and, where it has a parent, a
// child.status on that parent from done to in_progress. An ask the issue's close withdrew is open
// again: here an issue filed and asked on through the routes, closed over its open child while
// the rule was off.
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

// TestTwoStartsTogetherRepairEachIssueOnce: two processes start together, each with a store pool
// of its own on the one database, and both run the repair, which takes no lease. Each start answers
// no error, and each issue the repair moves gets one issue.updated to in_progress, not one from
// each process: the reopen's owner locks on the issues above put the two passes' reopens of one
// chain one after the other, and the second finds the issue open and writes nothing.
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

// TestTheRepairWaitsForItsSetting: a start whose DISPATCH_PARENT_STATUS_RULE_PROJECTS lists no
// project sends no statement through the store, so it reads nothing and writes no row, event or
// comment.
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

// TestAStartRefusesAProjectNoneHas: a start whose DISPATCH_PARENT_STATUS_RULE_PROJECTS names a
// project that no row has is refused with an error that names the setting and that key, and
// writes nothing, the issues of the projects it names beside it included.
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

func TestTheBootRepairReadErrorIncludesItsDuration(t *testing.T) {
	t.Parallel()
	rig := newRuleRig(t, false)
	deps := rig.deps
	rule, err := NewParentStatusRule(t.Context(), rig.database.Pool, []string{ruleProject})
	if err != nil {
		t.Fatal(err)
	}
	deps.ParentStatusRule = rule

	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	err = RunParentStatusRepairAtBoot(ctx, deps)
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("the failed candidate read returned %v, want the original cancellation", err)
	}
	_, suffix, found := strings.Cut(err.Error(), "read_ms=")
	milliseconds, _, _ := strings.Cut(suffix, ":")
	if _, parseErr := strconv.ParseUint(milliseconds, 10, 64); !found || parseErr != nil {
		t.Fatalf("the failed candidate read returned %v, want read_ms with a nonnegative integer duration", err)
	}
}

// A failed reopen must not stop the pass from repairing unrelated issues or let the server serve
// with the rule still broken. The trigger fails both ACME-921 and ACME-922's planned reopen.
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

// TestARepairLeavesAnIssueWhoseOpenIssueClosedSinceItsRead: the pass reads its candidates once,
// and another process serves meanwhile, so the last open issue below a candidate can close between
// that read and the reopen. The reopen reads again under the candidate's owner lock and leaves it
// closed, writing nothing: no reopen, no event and no comment.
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
	// ACME-923, the one open issue below ACME-921, closes after the read, as a write of another
	// process would close it. ACME-922, the closed issue between them, stays closed, so nothing
	// below ACME-921 is open any more.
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
