package admit

import (
	"context"
	"encoding/json"
	"fmt"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/legion/daemon/internal/blockers"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/workflow"
)

// The rows of the priority Dispatch resolves (C1 of dispatch://INFRA-5636): an issue is P0 for
// the waiting line's band when Dispatch resolves it to P0, by its own priority (explicit) or from
// an issue above it (inherited), and every store, order and reason treats the two alike, through
// Issue.AdmissionPriority alone. No level starts a run outside the ceiling or counts a holder
// apart (dispatch://INFRA-8575). Every resolved value a row reads is taken from p0Priorities and
// every kind of P0 issue from p0Kinds, never a sample of them.

// p0Kind is one way an issue is P0 for admission.
type p0Kind struct {
	name string
	// own is the issue's own priority and resolved the one Dispatch resolves it to: an explicit
	// P0 is its own, which Dispatch resolves to itself, and an inherited one has none of its own
	// and comes from outside.
	own      record.Priority
	resolved record.Resolved
}

// p0Kinds is every kind of P0 issue.
var p0Kinds = []p0Kind{
	{name: "explicit", own: record.P0, resolved: record.Resolved{Priority: record.P0, Known: true}},
	{name: "inherited", own: record.NoPriority, resolved: resolvedFrom(record.P0)},
}

// shape writes the kind's priorities on issue.
func (k p0Kind) shape(issue *record.Issue) { issue.Priority, issue.Resolved = k.own, k.resolved }

// resolvedTo is the shape of an issue with no priority of its own that Dispatch resolves to
// priority (resolvedFrom).
func resolvedTo(priority record.Priority) func(*record.Issue) {
	return func(issue *record.Issue) { issue.Priority, issue.Resolved = record.NoPriority, resolvedFrom(priority) }
}

// matrixMember records key under root standing in stands at status, as p0Member records one,
// with no legion label, and with what shape says of its priorities.
func matrixMember(t *testing.T, pool *pgxpool.Pool, root, key, rank string, stands phase.Phase, status string, shape func(*record.Issue)) {
	t.Helper()
	parent := root
	member := record.Issue{Key: key, Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets", Project: testProject,
		Title: key, Tree: root, Parent: &parent, Phase: stands, Generation: 1, Status: status, DispatchStatus: status, Rank: rank,
		LastDispatchSeq: 2}
	if shape != nil {
		shape(&member)
	}
	putIssue(t, pool, member)
}

// resolveAsOwn writes on key's record the resolved priority Dispatch gives an issue whose own
// priority it has: that own priority itself.
func resolveAsOwn(t *testing.T, pool *pgxpool.Pool, key string) {
	t.Helper()
	stored := issue(t, pool, key)
	stored.Resolved = record.Resolved{Priority: stored.Priority, Known: true}
	putIssue(t, pool, stored)
}

// echoOf is a Dispatch issue.updated of stored at seq, decoded by the daemon's own decoder
// (intake.DecodeDispatchEvent) from the bytes Dispatch writes. It shows the issue as its record
// holds it — status, parent, rank and label — with title, its own priority own and its resolved
// priority resolved (resolvedPayload); changed is its `changed` as JSON, "" for a payload with
// none at all. The decoder reads only an issue key of the project, a number after it.
func echoOf(t *testing.T, stored record.Issue, seq int64, title string, own record.Priority, resolved record.Resolved, changed string) intake.DispatchIssue {
	t.Helper()
	parent, labels, ownLevel := "null", "[]", "null"
	if stored.Parent != nil {
		parent = strconv.Quote(*stored.Parent)
	}
	if stored.HandedOver {
		labels = fmt.Sprintf("[%q]", dispatch.LegionLabel)
	}
	if l := own.Level(); l != nil {
		ownLevel = strconv.Itoa(*l)
	}
	if changed != "" {
		changed = `,"changed":` + changed
	}
	payload := fmt.Sprintf(`{"key":%q,"status":%q,"title":%q,"parent":%s,"rank":%q,"priority":%s%s,"labels":%s,"resolved_repo":"acme/widgets","blocked_by":[],"claim":null%s}`,
		stored.Key, stored.Status, title, parent, stored.Rank, ownLevel, resolvedPayload(resolved), labels, changed)
	event := fmt.Sprintf(`{"id":%d,"issue_key":%q,"seq":%d,"actor":{"kind":"user","id":"human"},"notify":true,"type":"issue.updated","created_at":"2026-09-23T11:00:00Z","payload":%s}`,
		seq, stored.Key, seq, payload)
	fact, unread, err := intake.DecodeDispatchEvent(testProject, stored.Key, []byte(event))
	if err != nil || len(unread) != 0 {
		t.Fatalf("decode the event of %s: %v, unread %v", stored.Key, err, unread)
	}
	decoded, ok := fact.(intake.DispatchIssue)
	if !ok {
		t.Fatalf("the event of %s decoded to %#v, want a Dispatch issue: is %s an issue key of %s?", stored.Key, fact, stored.Key, testProject)
	}
	return decoded
}

// engineAt is the workflow engine of quiet's admission reading the clock at, for a case that reads
// the movement an event marks: the store moves a mark forward only (record's MarkIssueMoved), so
// the clock must stand past the mark the case seeded for a mark the event writes to show.
func engineAt(at time.Time) *workflow.Engine {
	return workflow.New(record.NewStore(), workflow.Config{Project: testProject, Repositories: testRepositories,
		Steps: config.DesignGate("").Steps(), Clock: func() time.Time { return at }}, nil)
}

// lineEntryOf is key's entry in the test project's waiting line, judged as waitingLine judges it,
// and false where the line holds none.
func lineEntryOf(t *testing.T, pool *pgxpool.Pool, key string) (record.LineEntry, bool) {
	t.Helper()
	var found record.LineEntry
	var stands bool
	inTx(t, pool, func(tx pgx.Tx) {
		records, ctx := record.NewStore(), context.Background()
		issues, err := records.Issues(ctx, tx)
		if err != nil {
			t.Fatalf("list issues: %v", err)
		}
		slots, err := records.Slots(ctx, tx)
		if err != nil {
			t.Fatalf("list slots: %v", err)
		}
		facts, err := record.ReadLineFacts(ctx, tx, records, testProject, issues, nil)
		if err != nil {
			t.Fatalf("read the line facts: %v", err)
		}
		_, _, line, _, err := blockers.JudgeLine(ctx, tx, records, testProject, issues, slots, facts, nil, time.Now())
		if err != nil {
			t.Fatalf("judge the waiting line: %v", err)
		}
		for _, entry := range line {
			if entry.Issue.Key == key {
				found, stands = entry, true
			}
		}
	})
	return found, stands
}

// assertStandsAs reads that key stands in the waiting line as kind, in part, holding a slot or
// not as holds says: the place a row of the line's kinds is about, read before the pass that
// promotes it.
func assertStandsAs(t *testing.T, pool *pgxpool.Pool, key string, kind record.LineKind, part record.LinePart, holds bool) {
	t.Helper()
	entry, stands := lineEntryOf(t, pool, key)
	if !stands {
		t.Fatalf("%s stands nowhere in the waiting line %v, want it there as %s", key, waitingLine(t, pool, testProject, nil), kind)
	}
	if entry.Kind != kind || entry.Part != part || entry.Holds != holds {
		t.Fatalf("%s stands in the line as %s in part %s holding a slot %t, want %s in part %s holding a slot %t",
			key, entry.Kind, entry.Part, entry.Holds, kind, part, holds)
	}
}

// levelOf is priority as the state's JSON carries it: its number, or nil for none.
func levelOf(priority record.Priority) any {
	if l := priority.Level(); l != nil {
		return float64(*l)
	}
	return nil
}

// waitingView is key's `waitingLine` in the state the projection gives now.
func waitingView(t *testing.T, pool *pgxpool.Pool, key string) map[string]any {
	t.Helper()
	view, ok := issueView(t, stateBody(t, pool), key)["waitingLine"].(map[string]any)
	if !ok {
		t.Fatalf("the state gives %s no waitingLine", key)
	}
	return view
}

// loggedAs is every line of logged, a JSON log, whose message is msg.
func loggedAs(t *testing.T, logged fmt.Stringer, msg string) []map[string]any {
	t.Helper()
	var lines []map[string]any
	for line := range strings.Lines(logged.String()) {
		var entry map[string]any
		if err := json.Unmarshal([]byte(line), &entry); err != nil {
			t.Fatalf("read the log line %q: %v", line, err)
		}
		if entry["msg"] == msg {
			lines = append(lines, entry)
		}
	}
	return lines
}

// holdersNow is the test project's slot holders as every reader of the cap counts them
// (record.HoldersOf over its live records and the slots).
func holdersNow(t *testing.T, pool *pgxpool.Pool) record.SlotHolders {
	t.Helper()
	var held record.SlotHolders
	inTx(t, pool, func(tx pgx.Tx) {
		issues, err := record.NewStore().LiveIssues(context.Background(), tx, testProject)
		if err != nil {
			t.Fatalf("list issues: %v", err)
		}
		slots, err := record.NewStore().Slots(context.Background(), tx)
		if err != nil {
			t.Fatalf("list slots: %v", err)
		}
		held = record.HoldersOf(issues, slots)
	})
	return held
}

// A newer observation with no `resolved_priority` sets the record's resolved priority unknown over
// a known one, whichever path brought it, and a present null sets a known none (decision 1 of the
// plan): an event, a boot-listing row and the held summary a newer event refreshes. After a
// rollback to a Dispatch release that resolves no priority, its listing leaves every resolved
// priority unknown, and the issue whose own priority is P0 still waits at the full cap.
func TestAMissingResolvedPriorityReplacesAKnownOne(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name string
		sent record.Resolved
		// listed is the listing row's resolved priority, nil where the row carries none.
		listed *dispatch.ResolvedPriority
		// changed is the event's `changed`: an older Dispatch writes none.
		changed string
	}{
		{name: "missing"},
		{name: "a present null", sent: record.Resolved{Known: true}, listed: &dispatch.ResolvedPriority{}, changed: `["resolved_priority","priority_from"]`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			check := func(t *testing.T, pool *pgxpool.Pool, path string) {
				t.Helper()
				if got := issue(t, pool, "LEGION-9").Resolved; got != tc.sent {
					t.Fatalf("after %s LEGION-9 holds the resolved priority %s, want %s", path, resolvedName(got), resolvedName(tc.sent))
				}
				if holdsSlot(t, pool, "LEGION-9") {
					t.Fatalf("LEGION-9 holds a slot at a full cap after %s replaced its inherited P0", path)
				}
			}
			t.Run("an issue event", func(t *testing.T) {
				pool := migratedPool(t)
				admission := quiet(t, 1)
				p0Holder(t, pool, "LEGION-1", "A", record.P1)
				inheritedQueued(t, pool, "LEGION-9", "C", resolvedFrom(record.P0))
				stored := issue(t, pool, "LEGION-9")
				apply(t, pool, admission, "event", echoOf(t, stored, 2, stored.Title, record.NoPriority, tc.sent, tc.changed), admission.engine)
				check(t, pool, "the event")
			})
			t.Run("a boot-listing row", func(t *testing.T) {
				pool := migratedPool(t)
				admission := quiet(t, 1)
				p0Holder(t, pool, "LEGION-1", "A", record.P1)
				inheritedQueued(t, pool, "LEGION-9", "C", resolvedFrom(record.P0))
				reconcileWithPosition(t, pool, admission, []dispatch.IssueSummary{{Key: "LEGION-9", Title: "LEGION-9", Status: "todo", Rank: "C",
					HandedOver: handed, LastSeq: 2, ResolvedRepo: "acme/widgets", Resolved: tc.listed}}, 2, 2, true)
				check(t, pool, "the listing")
			})
			t.Run("a held summary", func(t *testing.T) {
				admission := New(record.NewStore(), nil, 1, testProject, nil)
				admission.holdDeferred(map[string]intake.DispatchIssue{"LEGION-9": {Key: "LEGION-9", Status: "todo", Seq: 5, Resolved: resolvedFrom(record.P0)}}, 10)
				admission.refreshHeldSummary(intake.DispatchIssue{Key: "LEGION-9", Status: "todo", Seq: 7, Resolved: tc.sent})
				if got := stillHeld(admission)["LEGION-9"].Resolved; got != tc.sent {
					t.Fatalf("the held summary after a newer event holds %s, want %s", resolvedName(got), resolvedName(tc.sent))
				}
			})
		})
	}
	t.Run("an older Dispatch's listing after a rollback", func(t *testing.T) {
		pool := migratedPool(t)
		admission := quiet(t, 1)
		p0Holder(t, pool, "LEGION-1", "A", record.P1)
		inheritedQueued(t, pool, "LEGION-8", "C", resolvedFrom(record.P0))
		p0Queued(t, pool, "LEGION-9", "D", record.NoPriority, func(issue *record.Issue) { p0Kinds[0].shape(issue); issue.LastDispatchSeq = 1 })

		reconcileWithPosition(t, pool, admission, []dispatch.IssueSummary{
			{Key: "LEGION-8", Title: "LEGION-8", Status: "todo", Rank: "C", HandedOver: handed, LastSeq: 2, ResolvedRepo: "acme/widgets"},
			{Key: "LEGION-9", Title: "LEGION-9", Status: "todo", Rank: "D", HandedOver: handed, LastSeq: 2, ResolvedRepo: "acme/widgets", Priority: level(record.P0)},
		}, 2, 2, true)

		for _, key := range []string{"LEGION-8", "LEGION-9"} {
			if got := issue(t, pool, key).Resolved; got.Known {
				t.Fatalf("%s after the older listing holds the resolved priority %s, want it unknown", key, resolvedName(got))
			}
		}
		assertRowHolders(t, pool, "LEGION-1")
	})
}

// A boot listing's todo echo of a running tree's member, at the record's own sequence, keeps the
// status and the Dispatch status the record holds, as it always did, and still takes the
// priorities Dispatch now gives the member, so the first boot after Dispatch resolves priorities
// reads a member's newly resolved P0 with no edit of its own. The member's P0 changes no capacity:
// the member keeps the row it holds, the tree's root in accepting counts its own runnable work
// once (R2), and the root below P0 that has never started still waits at the full ceiling.
func TestAnEqualSequenceTodoEchoOfARunningMemberRefreshesItsPriorityAndKeepsItsStatus(t *testing.T) {
	t.Parallel()
	const root, member = "LEGION-A", "LEGION-A1"
	for _, tc := range []struct {
		name     string
		before   record.Priority
		own      *int
		resolved dispatch.ResolvedPriority
		wantOwn  record.Priority
		want     record.Resolved
	}{
		{name: "a newly inherited P0", resolved: dispatch.ResolvedPriority{Priority: level(record.P0), From: outside},
			want: resolvedFrom(record.P0)},
		{name: "a newly own P0", before: record.P2, own: level(record.P0), resolved: dispatch.ResolvedPriority{Priority: level(record.P0)},
			wantOwn: record.P0, want: record.Resolved{Priority: record.P0, Known: true}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			pool := migratedPool(t)
			admission := quiet(t, 1)
			p0Tree(t, pool, root, "A", record.P1, true)
			matrixMember(t, pool, root, member, "A1", phase.Implementing, "in_progress", func(issue *record.Issue) {
				issue.Priority, issue.LastDispatchSeq = tc.before, 5
			})
			takeSlot(t, pool, member)
			p0Queued(t, pool, "LEGION-9", "C", record.P2, nil)
			memberRow := slots(t, pool)[0]
			tick(t, pool, admission, "tick")
			assertRowHolders(t, pool, root, member)
			held := slots(t, pool)
			if !slices.ContainsFunc(held, func(slot record.Slot) bool {
				return slot.Issue == memberRow.Issue && slot.Index == memberRow.Index && slot.AdmittedAt.Equal(memberRow.AdmittedAt)
			}) {
				t.Fatalf("slots = %+v, want the member's row %+v kept as it was", held, memberRow)
			}
			before := issue(t, pool, member)

			parent := root
			reconcileWithPosition(t, pool, admission, []dispatch.IssueSummary{{Key: member, Title: member, Status: "todo", Parent: &parent,
				Rank: "A1", LastSeq: 5, ResolvedRepo: "acme/widgets", Priority: tc.own, Resolved: &tc.resolved}}, 5, 5, true)

			got := issue(t, pool, member)
			if got.Status != before.Status || got.DispatchStatus != before.DispatchStatus || got.Phase != before.Phase || got.LastDispatchSeq != before.LastDispatchSeq {
				t.Fatalf("%s after the echo stands at %s, Dispatch status %s, in %s at sequence %d; want %s, %s, %s and %d as before it",
					member, got.Status, got.DispatchStatus, got.Phase, got.LastDispatchSeq, before.Status, before.DispatchStatus, before.Phase, before.LastDispatchSeq)
			}
			if got.Priority != tc.wantOwn || got.Resolved != tc.want {
				t.Fatalf("%s after the echo holds own %s and resolved %s, want own %s and resolved %s", member,
					priorityName(got.Priority), resolvedName(got.Resolved), priorityName(tc.wantOwn), resolvedName(tc.want))
			}
			assertSlots(t, pool, held)
			unstartedAtCeiling(t, pool, "LEGION-9")
		})
	}
}

// An update of a member's resolved priority alone — each `changed` the decoder reads as one
// (intake's resolvedOnly) — is no work of the member's own (C1 of dispatch://INFRA-5636): a held
// child of a tree already told to the controller as stopped keeps its movement mark, the tree its
// quiet time and the root its stall mark, and the next pass tells no second stall. A title edit,
// an own-priority edit and an update whose `changed` is missing, empty or names a field beside the
// resolved priority each move all three: the child's mark and the tree's measure to the moment of
// the update, and the root's stall mark to that moment once the tree is quiet past the bound again.
// Each update is applied by an engine whose clock stands past every mark, so a mark it wrote would
// show.
func TestAResolvedOnlyUpdateMovesNoTreeClock(t *testing.T) {
	t.Parallel()
	const root, child = "LEGION-600", "LEGION-601"
	pool := migratedPool(t)
	bound := deploymentBound(t, "")
	admission := quiet(t, 4)
	admission.UseStalledTreeNotice(bound)
	registerController(t, pool)
	seedQuietRoot(t, pool, root, "A", phase.Implementing)
	held := record.Issue{Key: child, Tree: root, Parent: new(root), Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets",
		Project: testProject, Title: child, Phase: phase.Held, Hold: &record.Hold{From: phase.Implementing, Reason: record.HoldEscalated},
		Generation: 1, Status: "in_progress", DispatchStatus: "in_progress", Rank: "A1", LastDispatchSeq: 1, Resolved: resolvedFrom(record.P2)}
	putIssue(t, pool, held)
	if record.KeepsSlot(held) {
		takeSlot(t, pool, child)
	}
	records := claimStore(t, pool)
	seedClaim(t, records, root, root, claim.RoleArchitect, supervise.StateIdle)
	seedClaim(t, records, root, child, claim.RoleImplementer, supervise.StateIdle)
	settled := settleMovements(t, pool, root, child)
	now := settled.Add(7 * time.Hour)
	admission.now = func() time.Time { return now }
	tick(t, pool, admission, "stall-1")
	if got := stalledRoots(t, pool); !reflect.DeepEqual(got, []string{root}) {
		t.Fatalf("the controller was told of %v, want %s: the case is about a tree already told as stopped", got, root)
	}
	publishStalledNotices(t, pool)

	// assertClocks reads that the child last moved at moved, the tree's measure stands there too,
	// and the root's stall mark is told.
	assertClocks := func(t *testing.T, what string, moved, told time.Time) {
		t.Helper()
		if got := issue(t, pool, child).MovedAt; !got.Equal(moved) {
			t.Fatalf("after %s %s last moved at %s, want %s", what, child, got.Format(time.RFC3339Nano), moved.Format(time.RFC3339Nano))
		}
		var trees map[string]record.TreeQuiet
		inTx(t, pool, func(tx pgx.Tx) {
			issues, err := record.NewStore().TreeIssues(context.Background(), tx, root)
			if err != nil {
				t.Fatalf("read the issues of %s: %v", root, err)
			}
			if trees, _, err = admission.quietTrees(context.Background(), tx, issues, admission.now()); err != nil {
				t.Fatalf("measure the trees: %v", err)
			}
		})
		if got := trees[root].MovedAt; !got.Equal(moved) {
			t.Fatalf("after %s the tree %s last moved at %s, want %s", what, root, got.Format(time.RFC3339Nano), moved.Format(time.RFC3339Nano))
		}
		if got := issue(t, pool, root).TreeStalledToldAt; got == nil || !got.Equal(told) {
			t.Fatalf("after %s %s carries the stall mark %v, want %s", what, root, got, told.Format(time.RFC3339Nano))
		}
	}
	assertClocks(t, "the first notice", settled, settled)

	seq := int64(1)
	for i, update := range []struct {
		changed  string
		resolved record.Resolved
	}{
		{changed: `["resolved_priority"]`, resolved: resolvedFrom(record.P0)},
		{changed: `["priority_from"]`, resolved: record.Resolved{Priority: record.P0, From: "OTHER-6", Known: true}},
		{changed: `["resolved_priority","priority_from"]`, resolved: record.Resolved{Priority: record.P1, From: "OTHER-7", Known: true}},
	} {
		seq++
		stored := issue(t, pool, child)
		at := now.Add(time.Duration(i+1) * time.Hour)
		apply(t, pool, admission, "resolved-only-"+strconv.Itoa(i), echoOf(t, stored, seq, stored.Title, record.NoPriority, update.resolved, update.changed), engineAt(at))
		if got := issue(t, pool, child).Resolved; got != update.resolved {
			t.Fatalf("%s after the update whose changed is %s holds %s, want %s: the update must reach the record", child, update.changed,
				resolvedName(got), resolvedName(update.resolved))
		}
		assertClocks(t, "the update whose changed is "+update.changed, settled, settled)
	}
	now = now.Add(4 * time.Hour)
	tick(t, pool, admission, "stall-2")
	if got := stalledRoots(t, pool); got != nil {
		t.Fatalf("the pass after the updates of the resolved priority told the controller of %v, want nothing: the stall was already told", got)
	}

	for i, edit := range []struct {
		name, title, changed string
		own                  record.Priority
		resolved             record.Resolved
	}{
		{name: "a title edit", title: "renamed", changed: `["title"]`, resolved: record.Resolved{Priority: record.P1, From: "OTHER-7", Known: true}},
		{name: "an own-priority edit", title: "renamed", changed: `["priority","resolved_priority","priority_from"]`, own: record.P1,
			resolved: record.Resolved{Priority: record.P1, Known: true}},
		{name: "an update with no changed list", title: "renamed", own: record.P1, resolved: record.Resolved{Priority: record.P2, Known: true}},
		{name: "an update whose changed list is empty", title: "renamed", changed: `[]`, own: record.P1, resolved: record.Resolved{Priority: record.P3, Known: true}},
		{name: "an update of the resolved priority and the title", title: "renamed again", changed: `["resolved_priority","title"]`,
			own: record.P1, resolved: record.Resolved{Priority: record.P1, Known: true}},
	} {
		seq++
		stored := issue(t, pool, child)
		at := now.Add(time.Hour)
		apply(t, pool, admission, "edit-"+strconv.Itoa(i), echoOf(t, stored, seq, edit.title, edit.own, edit.resolved, edit.changed), engineAt(at))
		assertClocks(t, edit.name, at, *issue(t, pool, root).TreeStalledToldAt)
		now = at.Add(7 * time.Hour)
		tick(t, pool, admission, "stall-after-"+strconv.Itoa(i))
		if got := stalledRoots(t, pool); !reflect.DeepEqual(got, []string{root}) {
			t.Fatalf("the controller was told of %v after %s and a quiet past the bound, want %s again: the edit moved the tree", got, edit.name, root)
		}
		assertClocks(t, "the notice after "+edit.name, at, at)
		publishStalledNotices(t, pool)
	}
}

// An event older than a read the daemon takes as a fact (decision 2 of the plan) leaves that read's
// resolved priority, whether the event carries another or none: the view of an unrecorded issue
// (intake's settleObserved), release_children's observed child, and the issue a status write
// returns (intake.OwnStatusWrite). Each read is at sequence 5 with a P0 from outside; the event at
// sequence 4 carries a P2 from another issue, or, from an older Dispatch, no resolved priority at
// all.
func TestAnOlderEventLeavesEachReadsResolvedPriority(t *testing.T) {
	t.Parallel()
	read := resolvedFrom(record.P0)
	served := &dispatch.ResolvedPriority{Priority: level(record.P0), From: outside}
	for _, older := range []struct {
		name     string
		resolved record.Resolved
		changed  string
	}{
		{name: "an older event with another resolved priority", resolved: record.Resolved{Priority: record.P2, From: "OTHER-9", Known: true},
			changed: `["resolved_priority","priority_from"]`},
		{name: "an older event with no resolved priority"},
	} {
		t.Run(older.name, func(t *testing.T) {
			keeps := func(t *testing.T, pool *pgxpool.Pool, admission *Admission, key string) {
				t.Helper()
				if got := issue(t, pool, key).Resolved; got != read {
					t.Fatalf("the read stored the resolved priority %s for %s, want %s", resolvedName(got), key, resolvedName(read))
				}
				stored := issue(t, pool, key)
				apply(t, pool, admission, "older", echoOf(t, stored, 4, stored.Title, stored.Priority, older.resolved, older.changed), admission.engine)
				if got := issue(t, pool, key).Resolved; got != read {
					t.Fatalf("%s after the event at sequence 4 holds %s, want the read's %s", key, resolvedName(got), resolvedName(read))
				}
				tick(t, pool, admission, "next")
				if got := issue(t, pool, key).Resolved; got != read {
					t.Fatalf("%s after the next pass holds %s, want the read's %s", key, resolvedName(got), resolvedName(read))
				}
			}
			t.Run("the view of an unrecorded issue", func(t *testing.T) {
				pool := migratedPool(t)
				admission := quiet(t, 1)
				p0Holder(t, pool, "LEGION-1", "A", record.P1)
				applyFact(t, pool, admission, "view", intake.ObservedIssue(dispatch.Issue{Key: "LEGION-9", Title: "LEGION-9", Status: "todo", Rank: "C",
					HandedOver: true, LastSeq: 5, ResolvedRepo: "acme/widgets", Resolved: served}))
				keeps(t, pool, admission, "LEGION-9")
			})
			t.Run("release_children's observed child", func(t *testing.T) {
				pool := migratedPool(t)
				admission := quiet(t, 1)
				p0Holder(t, pool, "LEGION-1", "A", record.P1)
				p0Tree(t, pool, "LEGION-500", "B", record.P1, true)
				parent := "LEGION-500"
				child := intake.ObservedIssue(dispatch.Issue{Key: "LEGION-501", Title: "LEGION-501", Status: "todo", Parent: &parent, Rank: "B1",
					LastSeq: 5, ResolvedRepo: "acme/widgets", Resolved: served})
				if _, err := applyRankedFact(t, context.Background(), pool, "api", "waves/release", child, admission.engine, admission); err != nil {
					t.Fatalf("apply the released child: %v", err)
				}
				keeps(t, pool, admission, "LEGION-501")
			})
			t.Run("the issue a status write returns", func(t *testing.T) {
				pool := migratedPool(t)
				admission := quiet(t, 1)
				p0Holder(t, pool, "LEGION-1", "A", record.P1)
				inheritedHolder(t, pool, "LEGION-9", "C", resolvedFrom(record.P2))
				applyFact(t, pool, admission, "own-status-write", intake.OwnStatusWrite(dispatch.Issue{Key: "LEGION-9", Title: "LEGION-9",
					Status: "in_progress", Rank: "C", HandedOver: true, LastSeq: 5, ResolvedRepo: "acme/widgets", Resolved: served}, "", ""))
				keeps(t, pool, admission, "LEGION-9")
			})
		})
	}
}

// Within the P0 band an explicit and an inherited P0 issue stand by the line's own keys alone: the
// issues whose work came back first, oldest first, and then the issues that have not started, by
// their own rank in Dispatch's decision. This keeps the child with rank ZZ behind the later root.
// The band still stands ahead of a P1 root ranked first on the board.
// One line is read three times, with every P0 issue explicit, and with the two kinds mixed one way
// and the other, and it is one order each time.
func TestTheOrderWithinABandIsKeptForExplicitAndInheritedP0(t *testing.T) {
	t.Parallel()
	const (
		returnedOld, returnedNew    = "LEGION-31", "LEGION-32"
		queuedFirst, queuedLast     = "LEGION-41", "LEGION-42"
		tree, childLate, childEarly = "LEGION-50", "LEGION-51", "LEGION-52"
		p1First                     = "LEGION-60"
	)
	want := []string{returnedOld, returnedNew, queuedFirst, childEarly, queuedLast, childLate, p1First}
	explicit, inherited := p0Kinds[0], p0Kinds[1]
	for _, tc := range []struct {
		name  string
		kinds map[string]p0Kind
	}{
		{name: "every P0 issue explicit", kinds: map[string]p0Kind{returnedOld: explicit, returnedNew: explicit, queuedFirst: explicit,
			childEarly: explicit, childLate: explicit, queuedLast: explicit}},
		{name: "mixed", kinds: map[string]p0Kind{returnedOld: inherited, returnedNew: explicit, queuedFirst: explicit,
			childEarly: inherited, childLate: explicit, queuedLast: inherited}},
		{name: "mixed the other way", kinds: map[string]p0Kind{returnedOld: explicit, returnedNew: inherited, queuedFirst: inherited,
			childEarly: explicit, childLate: inherited, queuedLast: explicit}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			pool := migratedPool(t)
			firstAdmissionProject(t, pool, testProject)
			// Two roots whose work came back, ranked against their age: each owes its worker a start
			// and holds no row, and the older start is written first.
			for _, key := range []string{returnedOld, returnedNew} {
				rank := map[string]string{returnedOld: "Z", returnedNew: "A"}[key]
				came := quietRootRecord(key, rank, phase.Implementing)
				tc.kinds[key].shape(&came)
				putIssue(t, pool, came)
				seedLifecycle(t, pool, key)
				oweStart(t, pool, key, key, phase.Implementing)
			}
			p0Queued(t, pool, queuedFirst, "B", record.NoPriority, tc.kinds[queuedFirst].shape)
			p0Queued(t, pool, queuedLast, "D", record.NoPriority, tc.kinds[queuedLast].shape)
			p0Tree(t, pool, tree, "C", record.P1, true)
			matrixMember(t, pool, tree, childLate, "ZZ", phase.Admitted, "todo", tc.kinds[childLate].shape)
			matrixMember(t, pool, tree, childEarly, "C1", phase.Admitted, "todo", tc.kinds[childEarly].shape)
			p0Queued(t, pool, p1First, "0", record.P1, nil)
			tick(t, pool, quiet(t, 0), "read-the-line")

			if got := waitingLine(t, pool, testProject, nil); !reflect.DeepEqual(got, want) {
				t.Fatalf("the waiting line is %v, want %v", got, want)
			}
		})
	}
}

// The line's reason for a member whose priority Dispatch resolves from an issue above it names
// that issue, `priority_from`, and never the member's Legion tree root, which stands at another
// priority: no clause of either part of the line names the root.
func TestTheReasonNamesPriorityFromForAMemberUnderAnotherRoot(t *testing.T) {
	t.Parallel()
	const root, starting, returning = "LEGION-A", "LEGION-77", "LEGION-78"
	pool := migratedPool(t)
	firstAdmissionProject(t, pool, testProject)
	admission := quiet(t, 1)
	p0Holder(t, pool, "LEGION-1", "A", record.P1)
	p0Tree(t, pool, root, "B", record.P1, true)
	resolveAsOwn(t, pool, root)
	matrixMember(t, pool, root, starting, "B1", phase.Admitted, "todo", resolvedTo(record.P2))
	matrixMember(t, pool, root, returning, "B2", phase.Implementing, "in_progress", resolvedTo(record.P2))
	oweMemberStart(t, pool, root, returning, phase.Implementing)

	tick(t, pool, admission, "tick")

	placed := "It waits at P2, the priority of " + outside + ", the nearest issue above it in Dispatch that has one."
	for _, key := range []string{returning, starting} {
		reason, _ := waitingView(t, pool, key)["reason"].(string)
		if !strings.Contains(reason, placed) {
			t.Errorf("%s's reason is %q, want it to say %q", key, reason, placed)
		}
		if strings.Contains(reason, root) {
			t.Errorf("%s's reason is %q, which names its tree root %s", key, reason, root)
		}
	}
}
