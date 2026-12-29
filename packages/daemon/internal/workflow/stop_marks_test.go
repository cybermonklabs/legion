package workflow

import (
	"context"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
)

func TestTheParksStopReachesBeneathWithoutLeavingTheIssuesOwnRun(t *testing.T) {
	t.Parallel()
	const root, child, ownTree = waitRoot, waitChild, "LEGION-300"
	const nested, ownMember, lingering, lingeringMember = "LEGION-301", "LEGION-302", "LEGION-400", "LEGION-401"
	rig := newWaitRig(t, "")
	rig.seedRoot(phase.Merging, "in_progress")
	pool := rig.pool
	for _, seeded := range []struct{ key, tree, parent, rank string }{
		{child, root, root, "V"},
		{ownTree, ownTree, child, "W"},
		{nested, nested, ownTree, "X"},
		{ownMember, ownTree, ownTree, "Y"},
		{lingering, lingering, nested, "Z"},
		{lingeringMember, lingering, lingering, "a"},
	} {
		parent := seeded.parent
		seedAt(t, pool, record.Issue{Key: seeded.key, Repo: "sjawhar/legion", DefaultBranch: "main", GitHubRepo: "sjawhar/legion",
			Tree: seeded.tree, Parent: &parent, Project: "LEGION", Title: seeded.key, Phase: phase.Implementing, Generation: 1,
			Status: "in_progress", Rank: seeded.rank, LastDispatchSeq: 1}, phase.Implementing)
		seedWorkingClaim(t, pool, seeded.key, seeded.tree)
	}

	rig.fact(intake.DispatchIssue{Key: lingering, Seq: 2, Type: "issue.closed", Status: "done",
		Title: lingering, Parent: nested, Rank: "Z", PersonActor: "smoke", StatusChanged: true})
	if got := issueRecord(t, pool, lingering); !got.Lingers() {
		t.Fatalf("%s does not linger after its done close", lingering)
	}
	if got := issueRecord(t, pool, lingeringMember); got.Phase != phase.Implementing {
		t.Fatalf("done close left %s at %s, want it still implementing", lingeringMember, got.Phase)
	}

	takeMergeIssue(t, pool, rig.engine, root, waitRepo, waitRootNumber, waitRootMerge, headOne)
	if before := issueRecord(t, pool, root); before.Phase != phase.Verifying {
		t.Fatalf("merge left %s in %s, want verifying", root, before.Phase)
	}
	rig.fact(intake.DispatchIssue{Key: root, Seq: 2, Type: "issue.updated", Status: "backlog",
		Title: root, Rank: "U", DaemonActor: true, Requester: claim.RoleController, StatusMoveSeq: 2})

	if got := issueRecord(t, pool, root); got.Phase != phase.Verifying || got.Status != "backlog" {
		t.Errorf("controller's park left %s at %s/%s, want verifying/backlog", root, got.Phase, got.Status)
	}
	for _, key := range []string{root, child, ownTree, nested, ownMember, lingeringMember} {
		got := issueRecord(t, pool, key)
		if got.StoppedBy != root || key != root && got.Phase != phase.Done {
			t.Errorf("after parking %s, %s is at %s, stopped by %q; want stop by %s and only its own verifying phase kept",
				root, key, got.Phase, got.StoppedBy, root)
		}
	}
}

func TestAVerifyingRootResumesOnlyOnItsOwnPersonTodo(t *testing.T) {
	t.Parallel()
	rig := newWaitRig(t, "")
	rig.seedRoot(phase.Verifying, "testing")
	move := func(status string, seq int64, person string, changed bool) {
		fact := intake.DispatchIssue{Key: waitRoot, Status: status, Seq: seq, Type: "issue.updated",
			Title: waitRoot, Rank: "U", PersonActor: person, StatusChanged: changed}
		if person == "" {
			fact.DaemonActor, fact.Requester, fact.StatusMoveSeq = true, claim.RoleController, seq
		}
		rig.fact(fact)
	}
	move("backlog", 2, "", true)
	for _, tc := range []struct {
		status, person string
		changed        bool
	}{
		{status: "todo", changed: true},
		{status: "todo", person: "smoke"},
		{status: "in_progress", person: "smoke", changed: true},
	} {
		move(tc.status, rig.issue(waitRoot).LastDispatchSeq+1, tc.person, tc.changed)
		if got := rig.issue(waitRoot); got.StoppedBy != waitRoot || got.Status != "backlog" {
			t.Errorf("%s from %q (status changed: %t) left %s at %s, stopped by %q; want backlog, stopped by itself",
				tc.status, tc.person, tc.changed, got.Key, got.Status, got.StoppedBy)
		}
	}
	move("todo", rig.issue(waitRoot).LastDispatchSeq+1, "smoke", true)
	if got := rig.issue(waitRoot); got.StoppedBy != "" || got.Phase != phase.Verifying || got.Status != "in_progress" {
		t.Fatalf("person todo left %s at %s/%s, stopped by %q; want verifying/in_progress with no stop", got.Key, got.Phase, got.Status, got.StoppedBy)
	}
}

func TestADoneCloseKeepsAnEarlierStopsMarkAndReleasesNoProcess(t *testing.T) {
	t.Parallel()
	const root, child = "LEGION-208", "LEGION-209"
	pool := migratedPool(t)
	engine := readsAfter(3 * time.Minute)
	liveRootOf(t, pool, root, 0)
	parent := root
	seedAt(t, pool, record.Issue{Key: child, Repo: "sjawhar/legion", DefaultBranch: "main", GitHubRepo: "sjawhar/legion",
		Tree: root, Parent: &parent, Project: "LEGION", Title: child, Phase: phase.Implementing, Generation: 1,
		Status: "in_progress", Rank: "V", LastDispatchSeq: 1}, phase.Implementing)
	seedWorkingClaim(t, pool, child, root)
	seedRecord(t, pool, func(tx pgx.Tx) error {
		_, err := record.NewStore().MarkStopped(t.Context(), tx, []string{child}, "an earlier stop")
		return err
	})

	onStored(t, pool, engine, root, func(ctx context.Context, tx pgx.Tx, issue record.Issue) error {
		return engine.leave(ctx, tx, issue, record.DoneStatus, "a person")
	})

	if got := issueRecord(t, pool, child); got.StoppedBy != "an earlier stop" {
		t.Errorf("%s after its root's close is stopped by %q, want \"an earlier stop\" kept: a close is no stop and clears none",
			child, got.StoppedBy)
	}
	rows := superviseRowsOf(t, pool, child, "end_session")
	if !slices.ContainsFunc(rows, func(row record.SuperviseRequest) bool { return row.Role == claim.RoleImplementer }) {
		t.Fatalf("the close of %s queued no end_session of %s's working implementer among %+v, want one with release false", root, child, rows)
	}
	for _, row := range rows {
		if row.Release {
			t.Errorf("the close of %s queued an %s of %s's %s with release true, want no release: only a stop releases the process",
				root, row.Op, child, row.Role)
		}
	}
}

func TestLabelRemovalAndCrossProjectStopsEndTheIssuesTask(t *testing.T) {
	t.Parallel()
	const root, child, ancestor = "LEGION-208", "LEGION-209", "OTHER-7"
	for _, tc := range []struct {
		name      string
		fact      intake.Fact
		stoppedBy string
		reason    string
	}{
		{
			name: "a person removes the Legion label",
			fact: intake.DispatchIssue{Key: child, Type: "issue.updated", Seq: 2, Status: "in_progress",
				Title: child, Parent: root, Rank: "V", ResolvedRepo: "sjawhar/legion",
				HandedOver: false, PersonActor: "a person"},
			stoppedBy: child,
			reason:    "legion label",
		},
		{
			name:      "an ancestor in another project stops",
			fact:      intake.StopReached{Issue: child, By: ancestor, Cause: record.StopBacklog, BySeq: 1},
			stoppedBy: ancestor,
			reason:    "backlog",
		},
		{
			name:      "an ancestor that Dispatch does not show stops",
			fact:      intake.StopReached{Issue: child, By: child, Cause: record.StopBacklog, BySeq: 2, Seq: 2},
			stoppedBy: child,
			reason:    "backlog",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			pool := migratedPool(t)
			engine := readsAfter(3 * time.Minute)
			rootIssue := liveRootOf(t, pool, root, 0)
			rootIssue.Parent = record.ParentOf(ancestor)
			seedAt(t, pool, rootIssue, phase.Implementing)
			seedAt(t, pool, record.Issue{
				Key: child, Repo: rootIssue.Repo, DefaultBranch: rootIssue.DefaultBranch, GitHubRepo: rootIssue.GitHubRepo,
				Tree: root, Parent: record.ParentOf(root), Project: rootIssue.Project, Title: child, Phase: phase.Implementing,
				Generation: 1, Status: "in_progress", DispatchStatus: "in_progress", Rank: "V", LastDispatchSeq: 1, HandedOver: true,
			}, phase.Implementing)
			seedWorkingClaim(t, pool, child, root)

			if task := taskOf(t, pool, engine, child); task.State != record.TaskRunning {
				t.Fatalf("%s starts with task %s in %s, want a running task for the stop to end", child, task.Task, task.State)
			}
			applyFacts(t, pool, engine)("stop-child", tc.fact)

			got := issueOf(t, pool, engine, child)
			if got.Phase != phase.Done || got.Status != "in_progress" || got.StoppedBy != tc.stoppedBy {
				t.Errorf("%s stands at %s with status %q and stop %q, want done/in_progress with stop %q", child, got.Phase, got.Status, got.StoppedBy, tc.stoppedBy)
			}
			if task := taskOf(t, pool, engine, child); task.State != record.TaskLeft {
				t.Errorf("%s has task %s in %s after the stop, want left", child, task.Task, task.State)
			}
			rows := superviseRowsOf(t, pool, child, "end_session")
			if !slices.ContainsFunc(rows, func(row record.SuperviseRequest) bool {
				return row.Role == claim.RoleImplementer && row.CutsTurn && row.Release && strings.Contains(row.Reason, tc.reason)
			}) {
				t.Errorf("%s queued %+v, want an implementer end_session that cuts the turn, releases the process and names %q", child, rows, tc.reason)
			}
			if task := taskOf(t, pool, engine, root); task.State != record.TaskRunning {
				t.Errorf("%s has task %s in %s after the stop of %s, want running", root, task.Task, task.State, child)
			}
		})
	}
}

func TestAStopThatReachesAnIssueAtDoneNamesItsSourceInTheSessionsEnd(t *testing.T) {
	t.Parallel()
	const root, child, ancestor = "LEGION-208", "LEGION-209", "OTHER-7"
	for _, tc := range []struct {
		name   string
		by     string
		hidden bool
		own    bool
	}{
		{name: "a source that Dispatch shows", by: ancestor},
		{name: "a source that Dispatch does not show", by: child, hidden: true},
		{name: "control an own stop with recipient-only scope", by: child, own: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			pool := migratedPool(t)
			liveRootOf(t, pool, root, 0)
			seedAt(t, pool, record.Issue{Key: child, Repo: "sjawhar/legion", DefaultBranch: "main", GitHubRepo: "sjawhar/legion",
				Tree: root, Parent: record.ParentOf(root), Project: "LEGION", Title: child, Phase: phase.Done, Generation: 1,
				Status: "todo", DispatchStatus: "todo", Rank: "V", LastDispatchSeq: 1}, phase.Done)
			seedWorkingClaim(t, pool, child, root)

			engine := readsAfter(3 * time.Minute)
			if tc.own {
				onStored(t, pool, engine, child, func(ctx context.Context, tx pgx.Tx, issue record.Issue) error {
					_, err := engine.ApplyStop(ctx, tx, issue, record.StopInput{
						Issue: child, By: child, Source: child, Cause: record.StopBacklog, BySeq: 6, Alone: true})
					return err
				})
			} else {
				applyFacts(t, pool, engine)("stop-child",
					intake.StopReached{Issue: child, By: tc.by, Cause: record.StopBacklog, BySeq: 6, Seq: 6})
			}

			wantBy, wantSeq := tc.by, int64(0)
			if tc.hidden || tc.own {
				wantSeq = 6
			}
			if got := issueRecord(t, pool, child); got.StoppedBy != wantBy || got.StopSeq != wantSeq {
				t.Fatalf("%s after the stop is held by %q at %d, want %q at %d", child, got.StoppedBy, got.StopSeq, wantBy, wantSeq)
			}
			rows := superviseRowsOf(t, pool, child, "end_session")
			if len(rows) == 0 {
				t.Fatalf("the stop of %s queued no end of its working session", child)
			}
			for _, row := range rows {
				if row.Reason == "" || !tc.hidden && !strings.Contains(row.Reason, tc.by) {
					t.Errorf("the %s's end lost the named stop source: %q", row.Role, row.Reason)
				}
				if tc.hidden && (strings.Contains(row.Reason, child) || strings.Contains(row.Reason, root)) {
					t.Errorf("the %s's end attributes the unseen source to a recorded issue: %q", row.Role, row.Reason)
				}
			}
		})
	}
}

func TestAStopNoticeKeepsAnAlreadyHeldIssueWithoutEndingItsSessionAgain(t *testing.T) {
	t.Parallel()
	const root, child, ancestor = "LEGION-208", "LEGION-209", "OTHER-7"
	for _, by := range []string{ancestor, child} {
		t.Run(by, func(t *testing.T) {
			t.Parallel()
			pool := migratedPool(t)
			liveRootOf(t, pool, root, 0)
			seedAt(t, pool, record.Issue{Key: child, Repo: "sjawhar/legion", DefaultBranch: "main", GitHubRepo: "sjawhar/legion",
				Tree: root, Parent: record.ParentOf(root), Project: "LEGION", Title: child, Phase: phase.Done, Generation: 1,
				Status: "todo", DispatchStatus: "todo", Rank: "V", LastDispatchSeq: 4}, phase.Done)
			seedWorkingClaim(t, pool, child, root)
			seedRecord(t, pool, func(tx pgx.Tx) error {
				records := record.NewStore()
				if _, err := records.MarkStoppedBy(t.Context(), tx, []string{child}, child, "session:ses-parent"); err != nil {
					return err
				}
				_, err := records.HoldStopSeq(t.Context(), tx, child, child, 4)
				return err
			})
			engine := readsAfter(3 * time.Minute)
			apply := applyFacts(t, pool, engine)
			for _, id := range []string{"notice", "notice-replayed"} {
				apply(id, intake.StopReached{Issue: child, By: by, Cause: record.StopBacklog, BySeq: 6, Seq: 6})
				if got := issueRecord(t, pool, child); got.StoppedBy != child || got.StopSeq != 4 || got.Generation != 1 || got.Phase != phase.Done {
					t.Fatalf("the workflow changed the existing hold to %+v, want its original source, sequence and generation kept", got)
				}
				if rows := superviseRowsOf(t, pool, child, "end_session"); len(rows) != 0 {
					t.Fatalf("the notice on the held child queued %+v, want no second session end", rows)
				}
				seedRecord(t, pool, func(tx pgx.Tx) error {
					seen, err := record.NewStore().StopsSeen(t.Context(), tx, child)
					if err == nil {
						if _, marked := seen[by]; by == child && marked {
							t.Errorf("the hidden notice claimed the recipient's own-stop fence: %+v", seen)
						} else if by != child && seen[by].BySeq != 6 {
							t.Errorf("the workflow left fences %+v, want %s at 6 claimed on the held child", seen, by)
						}
					}
					return err
				})
			}
		})
	}
}

func TestAStopThatSparesItsRecipientKeepsItsEarlierHoldSequence(t *testing.T) {
	t.Parallel()
	const root, child, ancestor = "LEGION-208", "LEGION-209", "OTHER-7"
	for _, by := range []string{child, ancestor} {
		t.Run(by, func(t *testing.T) {
			t.Parallel()
			pool := migratedPool(t)
			liveRootOf(t, pool, root, 0)
			seedAt(t, pool, record.Issue{Key: child, Tree: root, Parent: record.ParentOf(root), Project: "LEGION", Title: child,
				Repo: "sjawhar/legion", DefaultBranch: "main", GitHubRepo: "sjawhar/legion", Phase: phase.Done, Generation: 1,
				Status: "todo", DispatchStatus: "todo", Rank: "V", LastDispatchSeq: 2}, phase.Done)
			seedRecord(t, pool, func(tx pgx.Tx) error {
				records := record.NewStore()
				if _, err := records.MarkStopped(t.Context(), tx, []string{child}, by); err != nil {
					return err
				}
				_, err := records.HoldStopSeq(t.Context(), tx, child, by, 2)
				return err
			})
			engine := readsAfter(3 * time.Minute)
			onStored(t, pool, engine, child, func(ctx context.Context, tx pgx.Tx, issue record.Issue) error {
				_, err := engine.ApplyStop(ctx, tx, issue, record.StopInput{Issue: child, By: child, Source: child,
					Cause: record.StopBacklog, BySeq: 5, LeaveStatus: "backlog", SparesIssue: true})
				return err
			})
			if got := issueRecord(t, pool, child); got.StoppedBy != by || got.StopSeq != 2 || got.Generation != 1 {
				t.Fatalf("a stop that spares its recipient changed its prior hold to %+v, want %s at 2 retained", got, by)
			}
		})
	}
}

func TestALegacyResumeClearsOnlyTheIssuesOwnAuthorizedStop(t *testing.T) {
	t.Parallel()
	const root, child = "LEGION-208", "LEGION-209"
	pool := migratedPool(t)
	engine := readsAfter(3 * time.Minute)
	liveRootOf(t, pool, root, 0)
	parent := root
	seedAt(t, pool, record.Issue{Key: child, Repo: "sjawhar/legion", DefaultBranch: "main", GitHubRepo: "sjawhar/legion",
		Tree: root, Parent: &parent, Project: "LEGION", Title: child, Phase: phase.Admitted, Generation: 1,
		Status: "todo", DispatchStatus: "todo", Rank: "V", LastDispatchSeq: 1, HandedOver: true}, phase.Admitted)
	seedRecord(t, pool, func(tx pgx.Tx) error {
		_, err := record.NewStore().MarkStopped(t.Context(), tx, []string{root, child}, root)
		return err
	})
	apply := func(key string, patch func(*intake.DispatchIssue)) {
		t.Helper()
		onStored(t, pool, engine, key, func(ctx context.Context, tx pgx.Tx, issue record.Issue) error {
			seq := issue.LastDispatchSeq + 1
			fact := intake.DispatchIssue{Key: key, Type: "issue.updated", Seq: seq,
				Status: "todo", StatusMoveSeq: seq, StatusChanged: true,
				Title: issue.Title, Parent: intake.ParentKey(issue.Parent), Rank: issue.Rank, HandedOver: true, ResolvedRepo: issue.Repo}
			patch(&fact)
			_, err := engine.dispatchIssue(ctx, tx, fact)
			return err
		})
	}
	assert := func(key, by string) {
		t.Helper()
		if got := issueRecord(t, pool, key).StoppedBy; got != by {
			t.Fatalf("%s was held by %q, want %q", key, got, by)
		}
	}
	apply(child, func(f *intake.DispatchIssue) { f.Observed = true })
	assert(child, root)
	apply(root, func(f *intake.DispatchIssue) { f.DaemonActor, f.Requester = true, claim.RoleController })
	assert(root, root)
	apply(root, func(f *intake.DispatchIssue) { f.PersonActor = "a person" })
	assert(root, "")
	assert(child, root)
	apply(child, func(f *intake.DispatchIssue) { f.DaemonActor, f.Requester = true, claim.RoleController })
	assert(child, "")
}

func TestAPersonsParkOfAVerifyingChildRetainsItsCheckAndReleasesItsProcess(t *testing.T) {
	t.Parallel()
	for _, status := range []string{"backlog", "icebox"} {
		t.Run(status, func(t *testing.T) {
			t.Parallel()
			rig := parkedCheckRig(t)
			before := rig.check(waitChild)
			before.RelookSeq, before.LastWakeKind, before.LastWakeDetail = 20, wakeResult, "a retained result from c-after"
			seedRecord(t, rig.pool, func(tx pgx.Tx) error {
				return record.NewStore().PutProductionCheck(t.Context(), tx, before)
			})
			starts, suspensions := rig.rows(waitChild, "supervise"), rig.rows(waitChild, "issue_suspend")
			rig.observe(intake.DispatchIssue{Key: waitChild, Seq: 2, Type: "issue.updated", Status: status, Title: waitChild,
				Parent: waitRoot, Rank: "V", PersonActor: "a-person", StatusChanged: true})

			if got := rig.issue(waitChild); got.Phase != phase.Done || got.Status != status || got.StoppedBy != waitChild {
				t.Errorf("person's %s left %s at %s/%s stopped by %q, want done/%s stopped by itself", status, waitChild, got.Phase, got.Status, got.StoppedBy, status)
			}
			var releases, addedStarts, otherEnds int
			for _, row := range issueOutboxOf(t, rig.pool, waitChild, "supervise")[starts:] {
				request := decodeSupervise(t, row)
				if request.Op == "end_session" && request.Role == claim.RoleTester && request.CutsTurn && request.Release {
					releases++
				}
				if request.Op == "end_session" && request.Role != claim.RoleTester {
					otherEnds++
				}
				if request.Op == "start" {
					addedStarts++
				}
			}
			if releases != 1 || addedStarts != 0 || rig.rows(waitChild, "issue_suspend") != suspensions+1 {
				t.Errorf("person's %s queued %d checker releases and %d starts, with %d suspensions total; want one release, no starts and %d suspensions",
					status, releases, addedStarts, rig.rows(waitChild, "issue_suspend"), suspensions+1)
			}
			if otherEnds == 0 {
				t.Errorf("person's %s queued no session end for %s's roles other than its checker, want them ended by the stop", status, waitChild)
			}
			got := rig.check(waitChild)
			if !got.Open() || !got.OpenedAt.Equal(before.OpenedAt) || got.MergeSHA != before.MergeSHA || got.RelookSeq != before.RelookSeq ||
				got.LastWakeKind != before.LastWakeKind || got.LastWakeDetail != before.LastWakeDetail {
				t.Errorf("person's %s left check %+v, want the check and result retained as in %+v", status, got, before)
			}
		})
	}
}
