package admit

import (
	"bytes"
	"context"
	"log/slog"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/treelifecycle"
	"github.com/sjawhar/legion/daemon/internal/workflow"
)

// The tree each test drives: a root still designing and the children it filed.
const (
	cfRoot   = "LEGION-1"
	cfFirst  = "LEGION-2"
	cfSecond = "LEGION-3"
)

// seedMirrorChild writes what Dispatch says of a child — its status, its parent and, in order,
// the keys it waits on — as a listing of the project writes it (blockers.Observed). Its sequence
// is 1, as seedMirror's is, so a later event of the same key wins the row's fence.
func seedMirrorChild(t *testing.T, pool *pgxpool.Pool, key, status, parent string, waits ...string) {
	t.Helper()
	inTx(t, pool, func(tx pgx.Tx) {
		reading := record.DispatchReading{Key: key, Project: testProject, Seq: 1,
			Status: record.Carry(status), Parent: record.Carry(parent), Blockers: record.Carry(waits)}
		if err := record.NewStore().PutDispatchIssue(context.Background(), tx, reading); err != nil {
			t.Fatalf("seed the mirror of %s: %v", key, err)
		}
	})
}

// cfTree admits cfRoot and leaves the design with its architect.
func cfTree(t *testing.T, pool *pgxpool.Pool, cap int) *Admission {
	t.Helper()
	seedSlotted(t, pool, cfRoot, "A")
	seedMirror(t, pool, cfRoot, "in_progress")
	return quiet(t, cap)
}

func completeRootDesign(t *testing.T, pool *pgxpool.Pool, admission *Admission) {
	t.Helper()
	seedWorkStart(t, pool, cfRoot, 1, fixedNow)
	tick(t, pool, admission, "root-design-complete")
}

// releaseChild seeds the child's receipt after release to isolate the first worker start from the owner call.
func releaseChild(t *testing.T, pool *pgxpool.Pool, admission *Admission, id, key, parent string, seq int64) {
	t.Helper()
	applyMirrored(t, pool, admission, id, intake.DispatchIssue{Key: key, ResolvedRepo: "acme/widgets", Seq: seq,
		Type: "issue.updated", Status: "todo", Title: key, Parent: parent, Rank: key}, admission.engine)
	seedWorkStart(t, pool, key, issue(t, pool, key).Generation, fixedNow)
	tick(t, pool, admission, id+"-design-complete")
}

// moveChild applies a person's or an architect's move of key to status.
func moveChild(t *testing.T, pool *pgxpool.Pool, admission *Admission, id, key, parent, status string, seq int64) {
	t.Helper()
	applyMirrored(t, pool, admission, id, intake.DispatchIssue{Key: key, ResolvedRepo: "acme/widgets", Seq: seq,
		Type: "issue.updated", Status: status, Title: key, Parent: parent, Rank: key}, admission.engine)
}

// childrenFirstNotices is every children-first notice queued for key, in outbox order.
func childrenFirstNotices(t *testing.T, pool *pgxpool.Pool, key string) []record.Notice {
	t.Helper()
	return gateNotices(t, pool, key, workflow.ChildrenFirstNoticeKind)
}

// blockedNow is what the daemon reports under admission.blocked, read exactly as a controller
// tick notice carries it.
func blockedNow(t *testing.T, pool *pgxpool.Pool, admission *Admission) []record.BlockedIssue {
	t.Helper()
	var blocked []record.BlockedIssue
	inTx(t, pool, func(tx pgx.Tx) {
		read, err := admission.tickRead(context.Background(), tx, func() (*passJudgement, error) {
			return (&operation{Admission: admission}).finalJudgement(context.Background(), tx)
		})
		if err != nil {
			t.Fatalf("read what is blocked: %v", err)
		}
		blocked = read.blocked
	})
	return blocked
}

// A5. A root whose gate opens with two Dispatch children in backlog does its own work after
// theirs: it starts no phase while either is open, it gives back the row it took at its
// admission for as long as the wait lasts (INFRA-3036), its architect is told once,
// admission.blocked names it with both children, and it takes a row again and starts planning
// once both have left the workflow. The children are
// released in the architect's design-approved turn, after the gate opened, which is exactly
// the window the tree's own members cannot answer for — neither child is a member of the tree
// until it is released.
func TestARootWaitsForTheChildrenItFiledBeforeItsGateOpened(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	admission := cfTree(t, pool, 3)
	seedMirrorChild(t, pool, cfFirst, "backlog", cfRoot)
	seedMirrorChild(t, pool, cfSecond, "backlog", cfRoot)

	completeRootDesign(t, pool, admission)

	root := issue(t, pool, cfRoot)
	if root.Phase != phase.Admitted {
		t.Fatalf("the root at its gate's opening = %s, want it still at admitted while its children are open", root.Phase)
	}
	// An issue the daemon started and that waits on another issue holds none of the cap's
	// slots: the root gave its row back when the wait began, and stands in the line for one
	// again (record.LineWaitingOnIssue).
	assertSlots(t, pool, nil)
	told := childrenFirstNotices(t, pool, cfRoot)
	if len(told) != 1 {
		t.Fatalf("children-first notices = %+v, want exactly one", told)
	}
	for _, want := range []string{cfRoot, cfFirst + " (backlog)", cfSecond + " (backlog)"} {
		if !strings.Contains(told[0].Reason, want) {
			t.Fatalf("the children-first notice %q does not name %q", told[0].Reason, want)
		}
	}
	if want := []record.BlockedIssue{{Issue: cfRoot, BlockedBy: []string{cfFirst, cfSecond}}}; !reflect.DeepEqual(blockedNow(t, pool, admission), want) {
		t.Fatalf("blocked = %#v, want %#v", blockedNow(t, pool, admission), want)
	}

	releaseChild(t, pool, admission, "release-first", cfFirst, cfRoot, 5)
	releaseChild(t, pool, admission, "release-second", cfSecond, cfRoot, 6)
	for _, key := range []string{cfFirst, cfSecond} {
		if got := issue(t, pool, key); got.Phase != phase.Planning || got.Tree != cfRoot {
			t.Fatalf("%s after its release = %#v, want it planning in %s's tree", key, got, cfRoot)
		}
	}
	if got := issue(t, pool, cfRoot).Phase; got != phase.Admitted {
		t.Fatalf("the root while its children work = %s, want it still at admitted", got)
	}
	if told := childrenFirstNotices(t, pool, cfRoot); len(told) != 1 {
		t.Fatalf("children-first notices while the wait goes on = %+v, want still exactly one", told)
	}

	// Each child leaves the workflow. The root starts its own planning only once the last has.
	moveChild(t, pool, admission, "park-first", cfFirst, cfRoot, "backlog", 7)
	if got := issue(t, pool, cfRoot).Phase; got != phase.Admitted {
		t.Fatalf("the root with one child still open = %s, want it still at admitted", got)
	}
	moveChild(t, pool, admission, "park-second", cfSecond, cfRoot, "backlog", 8)
	if got := issue(t, pool, cfRoot); got.Phase != phase.Planning {
		t.Fatalf("the root once both children left = %#v, want it planning", got)
	}
	assertSlots(t, pool, []record.Slot{{Issue: cfRoot, Index: 0, AdmittedAt: fixedNow}})
}

func TestARootWithDesignApprovalOffYieldsItsSlotToItsOpenChild(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	var logged bytes.Buffer
	admission := newAdmissionWithGate(t, 1, config.DesignGateOff, slog.New(slog.NewJSONHandler(&logged, nil)))
	applyMirrored(t, pool, admission, "root-todo", intake.DispatchIssue{Key: cfRoot, ResolvedRepo: "acme/widgets", Seq: 1,
		Type: "issue.updated", Status: "todo", Title: cfRoot, Rank: "A", HandedOver: handed}, admission.engine)
	applyMirrored(t, pool, admission, "release-first", intake.DispatchIssue{Key: cfFirst, ResolvedRepo: "acme/widgets", Seq: 2,
		Type: "issue.updated", Status: "todo", Title: cfFirst, Parent: cfRoot, Rank: cfFirst}, admission.engine)
	if child := issue(t, pool, cfFirst); child.Tree != cfRoot || child.Status != "todo" || child.Phase != phase.Admitted || child.WorkStart != nil {
		t.Fatalf("released child = %s in %s, phase %s, design report %+v; want todo in %s at admitted without a report",
			child.Status, child.Tree, child.Phase, child.WorkStart, cfRoot)
	}
	assertSlots(t, pool, []record.Slot{{Issue: cfRoot, Index: 0, AdmittedAt: fixedNow}})
	if starts := startsOf(t, pool, cfFirst); len(starts) != 1 || starts[0].role != claim.RoleArchitect || starts[0].needsSlot {
		t.Fatalf("child starts before either report = %+v, want only its architect without a slot", starts)
	}
	logged.Reset()

	completeDesignBeforePass(t, pool, admission, cfRoot)
	seedFixtureRank(t, pool, admission)
	tick(t, pool, admission, "root-reported")
	if starts := startsOf(t, pool, cfRoot); len(starts) != 1 || starts[0].role != claim.RoleArchitect {
		t.Errorf("root starts after its design report with %s still open = %+v, want only its original architect", cfFirst, starts)
	}
	assertSlots(t, pool, nil)
	if starts := startsOf(t, pool, cfFirst); len(starts) != 1 || starts[0].role != claim.RoleArchitect || starts[0].needsSlot {
		t.Fatalf("child starts before its design report = %+v, want only its architect without a slot", starts)
	}
	state := pnState(t, pool, admission)
	line := state.Issues[cfFirst].WaitingLine
	if line == nil || !strings.Contains(line.Reason, "Its first worker waits for its architect's design report.") {
		t.Errorf("the child's waiting line = %+v, want the first worker's design-report wait", line)
	}
	passes, _ := passRecords(t, &logged)
	if !slices.ContainsFunc(passes, func(pass passRecord) bool {
		return slices.ContainsFunc(pass.Passed, func(entry record.SlotPassed) bool {
			return entry.Issue == cfFirst && entry.Reason == "design_report"
		})
	}) {
		t.Errorf("slot passes = %+v, want %s passed over for design_report", passes, cfFirst)
	}

	completeDesign(t, pool, admission, cfFirst)
	if starts := startsOf(t, pool, cfFirst); len(starts) != 2 || starts[0].role != claim.RoleArchitect ||
		starts[1].role != claim.RolePlanner || !starts[1].needsSlot {
		t.Fatalf("child starts after its design report = %+v, want its architect followed by one slot-bound planner", starts)
	}
	if starts := startsOf(t, pool, cfRoot); len(starts) != 1 || starts[0].role != claim.RoleArchitect {
		t.Fatalf("root starts while the child works = %+v, want only its original architect", starts)
	}
	assertSlots(t, pool, []record.Slot{{Issue: cfFirst, Index: 0, AdmittedAt: fixedNow}})

	moveChild(t, pool, admission, "park-first", cfFirst, cfRoot, "backlog", 3)
	if starts := startsOf(t, pool, cfRoot); len(starts) != 2 || starts[0].role != claim.RoleArchitect ||
		starts[1].role != claim.RolePlanner || !starts[1].needsSlot {
		t.Fatalf("root starts after the child leaves = %+v, want its architect followed by one slot-bound planner", starts)
	}
	assertSlots(t, pool, []record.Slot{{Issue: cfRoot, Index: 0, AdmittedAt: fixedNow}})
}

// A5. A parent below the root waits for its own child exactly as the root does: the released
// child of the root starts, and its own unreleased child holds its first phase while the root's
// wait on it goes on.
func TestAParentBelowTheRootWaitsForItsOwnChild(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	admission := cfTree(t, pool, 3)
	const grandchild = "LEGION-4"
	seedMirrorChild(t, pool, cfFirst, "backlog", cfRoot)
	seedMirrorChild(t, pool, grandchild, "backlog", cfFirst)

	completeRootDesign(t, pool, admission)
	releaseChild(t, pool, admission, "release-first", cfFirst, cfRoot, 5)

	if got := issue(t, pool, cfFirst); got.Phase != phase.Admitted {
		t.Fatalf("the released child with an open child of its own = %#v, want it held at admitted", got)
	}
	// The root gave its own row back when its wait on the child began (INFRA-3036), and the
	// child it released holds none either, its first phase having still to start.
	assertSlots(t, pool, nil)
	told := childrenFirstNotices(t, pool, cfFirst)
	if len(told) != 1 || !strings.Contains(told[0].Reason, grandchild+" (backlog)") {
		t.Fatalf("the child's children-first notices = %+v, want one naming %s", told, grandchild)
	}

	moveChild(t, pool, admission, "icebox-grandchild", grandchild, cfFirst, "icebox", 6)
	if got := issue(t, pool, cfFirst); got.Phase != phase.Planning {
		t.Fatalf("the child once its own child went to icebox = %#v, want it planning", got)
	}
	if got := issue(t, pool, cfRoot); got.Phase != phase.Admitted {
		t.Fatalf("the root while its child works = %#v, want it still at admitted", got)
	}
}

// A5. A mirror row written before the release — the boot listing's view of a child the daemon
// has never recorded — holds the parent just as a live event's row does: the parent comes from
// that listing, and the wait is complete from it. A parked child, one the tree ran and took out
// of the workflow, holds nothing.
func TestAListedChildHoldsItsParentAndAParkedOneDoesNot(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	admission := cfTree(t, pool, 3)
	const parked = "LEGION-5"
	seedMirrorChild(t, pool, cfFirst, "backlog", cfRoot)
	seedMirrorChild(t, pool, parked, "backlog", cfRoot)
	// The parked child is a member of the root's tree that already left the workflow: the record
	// says so, and the identical backlog row of the mirror must not be read as unreleased work.
	parent := cfRoot
	putIssue(t, pool, record.Issue{Key: parked, Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets",
		Project: testProject, Title: parked, Tree: cfRoot, Parent: &parent, Phase: phase.Admitted, Generation: 1,
		Status: "backlog", DispatchStatus: "backlog", Rank: "E", LastDispatchSeq: 1})

	completeRootDesign(t, pool, admission)

	told := childrenFirstNotices(t, pool, cfRoot)
	if len(told) != 1 {
		t.Fatalf("children-first notices = %+v, want exactly one", told)
	}
	if strings.Contains(told[0].Reason, parked) {
		t.Fatalf("the children-first notice %q names the parked child %s, which holds nothing", told[0].Reason, parked)
	}
	if want := []record.BlockedIssue{{Issue: cfRoot, BlockedBy: []string{cfFirst}}}; !reflect.DeepEqual(blockedNow(t, pool, admission), want) {
		t.Fatalf("blocked = %#v, want %#v", blockedNow(t, pool, admission), want)
	}

	// Moving the one unreleased child to icebox ends the wait with no release at all.
	moveChild(t, pool, admission, "icebox-first", cfFirst, cfRoot, "icebox", 6)
	if got := issue(t, pool, cfRoot); got.Phase != phase.Planning {
		t.Fatalf("the root once its unreleased child went to icebox = %#v, want it planning", got)
	}
}

// A5. A child a Dispatch blocked_by link holds against an issue above it on its own parent chain
// is a cycle: the child waits for its parent and the parent waits for the child. The daemon
// names the child, the ancestor and the link, in one fixed sentence, and does nothing else about
// it.
func TestAChildBlockedByItsOwnParentIsNamedAsACycle(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	admission := cfTree(t, pool, 3)
	seedMirrorChild(t, pool, cfFirst, "backlog", cfRoot, cfRoot)

	completeRootDesign(t, pool, admission)

	told := childrenFirstNotices(t, pool, cfRoot)
	if len(told) != 1 {
		t.Fatalf("children-first notices = %+v, want exactly one", told)
	}
	if want := workflow.ChildCycleReason(cfFirst, cfRoot); !strings.Contains(told[0].Reason, want) {
		t.Fatalf("the children-first notice %q does not say %q", told[0].Reason, want)
	}
	want := []record.BlockedIssue{{Issue: cfRoot, BlockedBy: []string{cfFirst}}, {Issue: cfFirst, BlockedBy: []string{cfRoot}}}
	if got := blockedNow(t, pool, admission); !reflect.DeepEqual(got, want) {
		t.Fatalf("blocked = %#v, want the parent named with its open child and the child with the ancestor its link names, %#v", got, want)
	}
	if got := issue(t, pool, cfRoot).Phase; got != phase.Admitted {
		t.Fatalf("the root of a cycle = %s, want it left waiting: breaking the link is a person's decision", got)
	}
}

func TestARootWithNoChildrenStartsPlanningAtWorkStart(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	admission := cfTree(t, pool, 3)

	completeRootDesign(t, pool, admission)

	if got := issue(t, pool, cfRoot); got.Phase != phase.Planning {
		t.Fatalf("a childless root after design completion = %#v, want it planning", got)
	}
	assertSlots(t, pool, []record.Slot{{Issue: cfRoot, Index: 0, AdmittedAt: fixedNow}})
	if told := childrenFirstNotices(t, pool, cfRoot); len(told) != 0 {
		t.Fatalf("children-first notices = %+v, want none: nothing hangs under it", told)
	}
}

func setWorkStartUpgradeTime(t *testing.T, pool *pgxpool.Pool, at time.Time) {
	t.Helper()
	tag, err := pool.Exec(t.Context(), `update schema_version set applied_at = $1 where version = $2`, at, workStartMigrationVersion)
	if err != nil || tag.RowsAffected() != 1 {
		t.Fatalf("date the work-start migration: %v, %d rows; want one", err, tag.RowsAffected())
	}
}

func TestAFreshRootArchitectGetsNoDesignReportReminder(t *testing.T) {
	t.Parallel()
	for _, gate := range []config.DesignGate{config.DesignGateRootIssues, config.DesignGateOff} {
		t.Run(string(gate), func(t *testing.T) {
			pool := migratedPool(t)
			admission := newAdmissionWithGate(t, 1, gate, nil)
			setWorkStartUpgradeTime(t, pool, fixedNow.Add(-time.Hour))
			seedWaiting(t, pool, cfRoot, "A")
			tick(t, pool, admission, "admit")
			starts := startsOf(t, pool, cfRoot)
			if len(starts) != 1 || starts[0].role != claim.RoleArchitect || starts[0].task == "" {
				t.Fatalf("initial starts = %+v, want one architect with a task", starts)
			}
			owner := putWorkerClaim(t, pool, cfRoot, cfRoot, claim.RoleArchitect, 1, supervise.StateReady, "")
			markGivenEntry(t, pool, owner, 1)

			tick(t, pool, admission, "ready-architect")

			if notices := gateNotices(t, pool, cfRoot, record.DesignReportNeededNotice); len(notices) != 0 {
				t.Fatalf("fresh root's architect received another design request: %+v", notices)
			}
		})
	}
}

func TestTheDesignReminderReadsCandidateArchitectsTogether(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	admission := quiet(t, 2)
	setWorkStartUpgradeTime(t, pool, fixedNow.Add(-time.Hour))
	keys := []string{cfRoot, cfSecond}
	for _, key := range keys {
		seedSlotted(t, pool, key, key)
		seedArchitectSession(t, pool, key, "ses-"+key)
	}
	counter := &statementCounter{}
	inTx(t, countedPool(t, pool, counter), func(tx pgx.Tx) {
		var issues []record.Issue
		for _, key := range keys {
			root, err := record.NewStore().Issue(t.Context(), tx, key)
			if root == nil || err != nil {
				t.Fatalf("read candidate %s: %v (%v)", key, root, err)
			}
			issues = append(issues, *root)
		}
		lifecycles, err := record.NewStore().TreeLifecycles(t.Context(), tx, "legion", keys)
		if err != nil {
			t.Fatal(err)
		}
		for _, key := range keys {
			if life := lifecycles[key]; life.Authority != treelifecycle.AuthorityWorkflow {
				t.Fatalf("%s lacks a workflow tree: %+v", key, life)
			}
		}
		counter.sent.Store(0)
		if err := admission.tellDesignReportNeeded(t.Context(), tx, issues, record.LineFacts{Lifecycles: lifecycles}); err != nil {
			t.Fatal(err)
		}
		if got := counter.sent.Load(); got != 1 {
			t.Fatalf("checking %d ready architects sent %d statements, want one read", len(keys), got)
		}
	})
}

func TestTheRootArchitectIsAskedForItsDesignReportOnce(t *testing.T) {
	t.Parallel()
	const noticeKind = record.DesignReportNeededNotice
	for _, gate := range []config.DesignGate{config.DesignGateRootIssues, config.DesignGateOff} {
		t.Run(string(gate), func(t *testing.T) {
			pool := migratedPool(t)
			admission := newAdmissionWithGate(t, 2, gate, nil)
			setWorkStartUpgradeTime(t, pool, fixedNow.Add(-time.Hour))
			const reported, queued = "LEGION-4", "LEGION-5"
			seedSlotted(t, pool, cfRoot, cfRoot)
			seedSlotted(t, pool, reported, reported)
			seedWaiting(t, pool, queued, queued)
			for _, key := range []string{cfRoot, reported, queued} {
				seedArchitectSession(t, pool, key, "ses-"+key)
			}
			if _, err := pool.Exec(t.Context(), `update phases set entry_raised_at = $1 where role = 'architect'`, fixedNow.Add(-2*time.Hour)); err != nil {
				t.Fatalf("date the architect entries before the upgrade: %v", err)
			}
			completeDesignBeforePass(t, pool, admission, reported)

			tick(t, pool, admission, "first-pass")
			tick(t, pool, admission, "second-pass")
			told := gateNotices(t, pool, cfRoot, noticeKind)
			if len(told) != 1 {
				t.Errorf("the outbox holds %d design-report notices after two passes, want one", len(told))
			} else {
				if told[0].Role != claim.RoleArchitect || told[0].DesignReportGeneration != 1 ||
					told[0].DesignReportLaunch != 1 || told[0].DesignReportSession != "ses-"+cfRoot {
					t.Errorf("the report notice = %+v, want the root architect's first launch and session", told[0])
				}
				for _, want := range []string{cfRoot, "first phase", "design report", "handoff_complete", "design_complete: true", "summary", "JSON report"} {
					if !strings.Contains(told[0].Reason, want) {
						t.Errorf("the report notice %q does not name %q", told[0].Reason, want)
					}
				}
			}
			if notices := gateNotices(t, pool, reported, noticeKind); len(notices) != 0 {
				t.Errorf("the root with a receipt was asked to report: %+v", notices)
			}
			if notices := gateNotices(t, pool, queued, noticeKind); len(notices) != 0 {
				t.Errorf("the root waiting for admission was asked to report: %+v", notices)
			}
			if starts := startsOf(t, pool, cfRoot); len(starts) != 0 {
				t.Fatalf("the root started work before reporting its design: %+v", starts)
			}

			if _, err := pool.Exec(t.Context(), `delete from outbox where issue = $1 and kind = 'notice' and payload->>'kind' = $2`, cfRoot, noticeKind); err != nil {
				t.Fatalf("remove the notice as delivery does: %v", err)
			}
			tick(t, pool, admission, "pass-after-delivery")
			if notices := gateNotices(t, pool, cfRoot, noticeKind); len(notices) != 0 {
				t.Errorf("another notice arrived after delivery: %+v", notices)
			}
			if _, err := pool.Exec(t.Context(), `update claims set generation = 2 where token = $1`, string(architectToken(t, cfRoot))); err != nil {
				t.Fatalf("record the architect's next launch: %v", err)
			}
			tick(t, pool, admission, "next-launch")
			tick(t, pool, admission, "same-launch")
			if notices := gateNotices(t, pool, cfRoot, noticeKind); len(notices) != 1 ||
				notices[0].DesignReportLaunch != 2 || notices[0].DesignReportSession != "ses-"+cfRoot {
				t.Fatalf("notices after the next launch = %+v, want one for launch 2 in the same session", notices)
			}

			completion := designCompletion(t, testProject, cfRoot, 1)
			applyOwnersCall(t, pool, admission, "design-reported", completion)
			starts := startsOf(t, pool, cfRoot)
			if len(starts) != 1 || starts[0].role != claim.RolePlanner || !strings.Contains(starts[0].task, completion.Start.Report) {
				t.Fatalf("after its design report the root queued %+v, want one planner with the report", starts)
			}
		})
	}
}

// A5. One children-first notice per parent per run: every pass (the pass rule, Admission.Apply)
// and boot runs the admission pass again, and a child filed later during one wait is no second
// telling, while a run the tree has not had yet — the one a re-admission opens, and the one a
// hand-over gives a sub-parent in a tree of its own — is.
func TestTheChildrenFirstNoticeIsToldOncePerIssueAndGeneration(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	admission := cfTree(t, pool, 3)
	seedMirrorChild(t, pool, cfFirst, "backlog", cfRoot)

	completeRootDesign(t, pool, admission)
	for i, id := range []string{"tick-1", "tick-2", "tick-3"} {
		tick(t, pool, admission, id)
		if told := childrenFirstNotices(t, pool, cfRoot); len(told) != 1 {
			t.Fatalf("children-first notices after tick %d = %+v, want still exactly one", i+1, told)
		}
	}
	// A child filed during the wait is named by no second notice: the architect already knows
	// the root waits, and admission.blocked names what for.
	seedMirrorChild(t, pool, cfSecond, "backlog", cfRoot)
	tick(t, pool, admission, "tick-4")
	if told := childrenFirstNotices(t, pool, cfRoot); len(told) != 1 {
		t.Fatalf("children-first notices after a second child was filed = %+v, want still exactly one", told)
	}
	if want := []record.BlockedIssue{{Issue: cfRoot, BlockedBy: []string{cfFirst, cfSecond}}}; !reflect.DeepEqual(blockedNow(t, pool, admission), want) {
		t.Fatalf("blocked = %#v, want both children named, %#v", blockedNow(t, pool, admission), want)
	}

	// The telling is per run, so the mark of this one says nothing about the next.
	var told bool
	inTx(t, pool, func(tx pgx.Tx) {
		var err error
		if told, err = record.NewStore().TellChildrenFirst(context.Background(), tx, cfRoot, cfRoot, issue(t, pool, cfRoot).Generation+1, fixedNow); err != nil {
			t.Fatalf("mark the next generation told: %v", err)
		}
	})
	if !told {
		t.Fatalf("the next generation's mark was already taken, want each run told on its own")
	}

	// A sub-parent waits the same way, and the run its mark names is its tree's. The root
	// releases its first child, which has a child of its own still open.
	const grandchild = "LEGION-4"
	seedMirrorChild(t, pool, grandchild, "backlog", cfFirst)
	releaseChild(t, pool, admission, "release-first", cfFirst, cfRoot, 9)
	if told := childrenFirstNotices(t, pool, cfFirst); len(told) != 1 {
		t.Fatalf("the sub-parent's children-first notices = %+v, want exactly one", told)
	}

	// Its tree is re-admitted, which raises the root's generation and the tree's run with it, and
	// leaves every member's where it stands: the new run's architect has heard nothing, so the
	// wait is told again though nothing of the sub-parent's own record changed.
	readmitted := issue(t, pool, cfRoot).Generation + 1
	if _, err := pool.Exec(context.Background(), "update issues set generation = $2, tree_generation = $2 where key = $1", cfRoot, int64(readmitted)); err != nil {
		t.Fatalf("open the tree's next run: %v", err)
	}
	tick(t, pool, admission, "tick-5")
	if told := childrenFirstNotices(t, pool, cfFirst); len(told) != 2 {
		t.Fatalf("the sub-parent's children-first notices after its tree's re-admission = %+v, want a second: this run's architect has not heard what holds it", told)
	}

	// The tree finishes and hands the sub-parent over as a root of its own, whose run is
	// numbered from its own record (readmit), its tree's run with it, which here is the number the
	// tree it left is on. Keyed on the generation alone the old tree's mark would answer for this tree's first run
	// and its architect would never be told. Its own architect has written that tree's spec and a
	// person has approved it, which is what puts a root's own children-first wait in the line at
	// all (record.ChildrenFirstCandidates).
	handedOver := issue(t, pool, cfFirst).Generation + 1
	if handedOver != readmitted {
		t.Fatalf("the handed-over sub-parent's run = %d and the tree it left is on %d, want the fixture's own premise: the two numbers collide", handedOver, readmitted)
	}
	if _, err := pool.Exec(context.Background(), "update issues set tree = key, generation = $2, tree_generation = $2, handed_over_from = $3 where key = $1",
		cfFirst, int64(handedOver), cfRoot); err != nil {
		t.Fatalf("hand the sub-parent over as a root of its own: %v", err)
	}
	seedGate(t, pool, record.DesignGate{Issue: cfFirst, ArtifactID: "artifact-2", LatestVersion: 1, ApprovedVersion: new(1), EverOpened: true})
	tick(t, pool, admission, "tick-6")
	if told := childrenFirstNotices(t, pool, cfFirst); len(told) != 3 {
		t.Fatalf("the children-first notices of the handed-over sub-parent = %+v, want a third: the run of its own tree is one no architect has been told of", told)
	}
}

// A5. The waiting line itself never offers a slot to a parent whose children are open, whatever
// else is in the line: the rule is read where the line is read, from the pass's own judgement,
// and never from a stored flag. The parent stands in that line meanwhile, waiting for the row
// it gave back when its wait began (INFRA-3036, record.LineWaitingOnIssue), which is the same
// answer in slots: neither candidate holds one.
func TestTheWaitingLineLeavesOutAParentWhoseChildrenAreOpen(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	admission := cfTree(t, pool, 3)
	seedMirrorChild(t, pool, cfFirst, "backlog", cfRoot)
	// A root of its own that an unfinished Dispatch issue holds stays in the line and is passed
	// over at promotion, so the line here is never empty for want of candidates: what it must
	// not be offered a slot is the parent.
	seedWaiting(t, pool, "LEGION-900", "Z")
	seedMirror(t, pool, "LEGION-900", "todo", "LEGION-BLOCKER")
	seedMirror(t, pool, "LEGION-BLOCKER", "in_progress")

	completeRootDesign(t, pool, admission)

	assertWaiting(t, pool, []string{cfRoot, "LEGION-900"})
	assertSlots(t, pool, nil)
	inTx(t, pool, func(tx pgx.Tx) {
		issues, err := record.NewStore().LiveIssues(context.Background(), tx, testProject)
		if err != nil {
			t.Fatalf("list the issues: %v", err)
		}
		facts, err := record.ReadLineFacts(context.Background(), tx, record.NewStore(), testProject, issues)
		if err != nil {
			t.Fatalf("read the line facts: %v", err)
		}
		waits := record.ChildWaitsOf(facts)
		if wait, waiting := waits[cfRoot]; !waiting || len(wait.Open) != 1 || wait.Open[0].Key != cfFirst || wait.Open[0].Status != "backlog" {
			t.Fatalf("the judgement of %s = %+v, want it waiting on %s in backlog", cfRoot, waits[cfRoot], cfFirst)
		}
	})
}
