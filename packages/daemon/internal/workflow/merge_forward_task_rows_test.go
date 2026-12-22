package workflow

// A merge forward is asked on one pull request of an issue, and each message of it names that pull
// request's repository and number (record.MergeForwardMessage.Repo, PullRequest). Two tasks of an
// issue can stand at one head, and each can hold an ask of it, so the reads and writes of a message
// find its row by that repository and number, never by the head: the judgement of a queued message
// (MergeForwardAt), the end of a delivered ask (recordAskEnd), and the release of a first
// conflicting read the fact of whose number names it (conflictConfirmDone).

import (
	"context"
	"reflect"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
)

// taskRowsHead is the commit both tasks of taskRowsIssue stand at in the rows that give them one
// head: the head of their need, where neither has an implementation step of its own.
const taskRowsHead = "head-of-c"

// taskRowsAskedAt is when the asks of taskRowsIssue were made, and taskRowsFirstRead when the
// first read found their head conflicting.
var (
	taskRowsAskedAt   = time.Date(2026, 10, 16, 12, 0, 0, 0, time.UTC)
	taskRowsFirstRead = time.Date(2026, 10, 16, 11, 59, 0, 0, time.UTC)
)

// taskRowsIssue seeds a child under openTree's root, whose plan at generation 1 holds task c;
// task b, which needs c; and task a, which needs b, so a is the task that merges and b is not.
// Each took its branch at its start, in that order: c the issue's own, b the b branch, a the a
// branch; c and b are done, and a stands at its merge, so the issue stands in merging
// (standAsRows). a's pull request is #41 and b's #42, each open with the merge forward and the
// first conflicting read given (none for nil).
func taskRowsIssue(t *testing.T, pool *pgxpool.Pool, a, b taskRow) {
	t.Helper()
	ctx := t.Context()
	openTree(t, pool)
	parent := "LEGION-208"
	seedIssue(t, pool, record.Issue{Key: "LEGION-209", Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets", Tree: parent,
		Project: "LEGION", Title: "child", Parent: &parent, Phase: phase.Merging, Generation: 1, Status: "retro", Rank: "V", LastDispatchSeq: 1})
	records := record.NewStore()
	seedRecord(t, pool, func(tx pgx.Tx) error {
		version := record.PlanVersion{Issue: "LEGION-209", Generation: 1, Version: 1, ArtifactID: "artifact-LEGION-209", Source: record.PlanSourceOwner,
			GivenBy: claim.Token("legion-legion-legion-208-architect"), GivenAt: taskRowsAskedAt.Add(-time.Hour)}
		tasks := []record.PlanTask{
			{Issue: "LEGION-209", Generation: 1, Task: "a", PlanVersion: 1, BlockText: "Ship the widget.", Needs: []string{"b"}, State: record.TaskWaiting},
			{Issue: "LEGION-209", Generation: 1, Task: "b", PlanVersion: 1, BlockText: "Test the widget.", Needs: []string{"c"}, State: record.TaskWaiting},
			{Issue: "LEGION-209", Generation: 1, Task: "c", PlanVersion: 1, BlockText: "Build the widget.", State: record.TaskWaiting},
		}
		if err := records.PutPlan(ctx, tx, version, tasks, nil); err != nil {
			return err
		}
		for _, task := range []string{"c", "b", "a"} {
			if _, err := records.AssignTaskBranch(ctx, tx, storedTaskID(t, tx, records, "LEGION-209", 1, task)); err != nil {
				return err
			}
		}
		for task, at := range map[string]struct {
			place record.TaskPlace
			state record.TaskState
		}{"c": {state: record.TaskDone}, "b": {state: record.TaskDone}, "a": {place: record.TaskPlace{Kind: record.PlaceMerge}, state: record.TaskRunning}} {
			if err := records.MoveTask(ctx, tx, storedTaskID(t, tx, records, "LEGION-209", 1, task), at.place, at.state); err != nil {
				return err
			}
		}
		return nil
	})
	standAsRows(t, pool, "LEGION-209")
	for _, row := range []struct {
		number int
		branch string
		taskRow
	}{{41, "legion/LEGION-209.a", a}, {42, "legion/LEGION-209.b", b}} {
		seedPR(t, pool, record.PullRequest{Issue: "LEGION-209", Repo: "acme/widgets", Number: row.number, Branch: row.branch, Base: "main",
			HeadSHA: row.head, Failing: []string{}, State: record.PullRequestOpen, MergeForward: row.forward, ConflictRead: row.conflict})
	}
}

// taskRow is what taskRowsIssue seeds on one task's pull request: its head, its merge forward and
// its first conflicting read.
type taskRow struct {
	head     string
	forward  *record.MergeForward
	conflict *record.ConflictRead
}

// askOf is a merge forward of head asked of the implementer while the issue stands in merging,
// where the merger is held for it, landed at landed ("" for not landed).
func askOf(head, landed string) *record.MergeForward {
	return &record.MergeForward{Head: head, Base: "main", Phase: phase.Merging, Why: record.ConflictCheckNotGreen, AskedAt: taskRowsAskedAt,
		Landed: landed}
}

// taskPullRequestOf is the pull request of task of LEGION-209 as the record holds it.
func taskPullRequestOf(t *testing.T, pool *pgxpool.Pool, task string) record.PullRequest {
	t.Helper()
	var pr *record.PullRequest
	seedRecord(t, pool, func(tx pgx.Tx) (err error) {
		records := record.NewStore()
		pr, err = records.PullRequestOfTask(t.Context(), tx, storedTaskID(t, tx, records, "LEGION-209", 1, task))
		return err
	})
	if pr == nil {
		t.Fatalf("task %s of LEGION-209 has no pull request recorded", task)
	}
	return *pr
}

// A merge-forward message is judged against the row of the pull request number it carries
// (MergeForwardAt), never the row of another task that holds an ask of the same head. LEGION-209's
// task a merges and b does not, each with its pull request. In the first row only b's #42 holds an
// ask, and the implementer's ask of b's head names #42: it is judged on #42 and delivered. In the
// second, a and b have no implementation step and stand at their need's head, and both were asked
// to merge that head: a's ask landed, b's did not, and the implementer's ask that names #42 is
// judged on b's #42 and delivered, not on a's landed ask.
//
// The fault it catches is the lookup of the row by head (its control: the second row judges a's
// #41, which landed, and the ask to b is not delivered).
func TestAMergeForwardMessageIsJudgedAgainstTheRowItsNumberNames(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name      string
		a, b      taskRow
		number    int
		head      string
		want      int
		delivered bool
	}{
		{name: "the ask on b's row", a: taskRow{head: "head-a"}, b: taskRow{head: "head-b", forward: askOf("head-b", "")},
			number: 42, head: "head-b", want: 42, delivered: true},
		{name: "a and b asked for one head", a: taskRow{head: taskRowsHead, forward: askOf(taskRowsHead, "landed-a")},
			b: taskRow{head: taskRowsHead, forward: askOf(taskRowsHead, "")}, number: 42, head: taskRowsHead, want: 42, delivered: true},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			pool := migratedPool(t)
			taskRowsIssue(t, pool, row.a, row.b)
			var pr *record.PullRequest
			var left string
			seedRecord(t, pool, func(tx pgx.Tx) (err error) {
				_, pr, left, err = MergeForwardAt(t.Context(), record.NewStore(), tx, "LEGION-209", record.MergeForwardMessage{PullRequest: row.number, Role: claim.RoleImplementer, Step: record.MergeForwardAsk, Head: row.head})
				return err
			})
			if pr == nil || pr.Number != row.want {
				t.Fatalf("the message of #%d is judged on %+v, want #%d", row.number, pr, row.want)
			}
			if delivered := left == ""; delivered != row.delivered {
				t.Fatalf("the message of #%d on #%d is delivered %t (%q), want %t", row.number, pr.Number, delivered, left, row.delivered)
			}
		})
	}
}

// A merge-forward message that names no pull request, as a row the earlier release queued, is read on
// the issue's one merging task's row, and on none where several tasks merge: no head picks a row for
// it. New rows name their number. Tasks a and b
// of the child each merge by themselves, and a withdrawal of b's head that names no number reaches no
// pull request. The fault it catches: a match of the message's head to a merging task's row, which
// reads b's #45.
func TestALegacyMergeForwardMessageReachesNoRowWhereSeveralTasksMerge(t *testing.T) {
	t.Parallel()
	m := twoMergeReaderTasks(t)
	m.on(t, func(ctx context.Context, tx pgx.Tx, _, child record.Issue) error {
		_, pr, _, err := MergeForwardAt(ctx, m.engine.store, tx, child.Key,
			record.MergeForwardMessage{Role: claim.RoleTester, Step: record.MergeForwardWithdrawn, Head: m.b.HeadSHA})
		if err == nil && pr != nil {
			t.Fatalf("a withdrawal that names no pull request read %+v, want no row where tasks a and b both merge", pr)
		}
		return err
	})
}

// A queued merge-forward message keeps its repository through the delivery fence and ask end.
// Both repositories hold #42 at one head: the selected ask is owed and its peer already landed.
// The queued message names the selected repository, including the issue's own.
// The end credits only the selected row, and the same message under another issue credits none.
func TestAMergeForwardMessageKeepsItsRepositoryThroughItsFenceAndEnd(t *testing.T) {
	t.Parallel()
	for _, repo := range []string{"acme/widgets", "acme/gadgets"} {
		t.Run(repo, func(t *testing.T) {
			t.Parallel()
			pool := migratedPool(t)
			ownLanded, foreignLanded := "", "landed-peer"
			if repo == "acme/gadgets" {
				ownLanded, foreignLanded = foreignLanded, ownLanded
			}
			taskRowsIssue(t, pool, taskRow{head: "head-a"},
				taskRow{head: taskRowsHead, forward: askOf(taskRowsHead, ownLanded)})
			engine := testEngine(config.DesignGateRootIssues, nil)
			issue := storedIssue(t, pool, "LEGION-209")
			foreign := record.PullRequest{Issue: issue.Key, Repo: "acme/gadgets", Number: 42, Branch: "topic/foreign", Base: "main",
				HeadSHA: taskRowsHead, Failing: []string{}, State: record.PullRequestOpen, MergeForward: askOf(taskRowsHead, foreignLanded)}
			seedPR(t, pool, foreign)
			target, peer := taskPullRequestOf(t, pool, "b"), foreign
			if repo == foreign.Repo {
				target, peer = peer, target
			}
			seedRecord(t, pool, func(tx pgx.Tx) error {
				if err := engine.store.ReplacePullRequestLinks(t.Context(), tx, issue.Key,
					[]record.PullRequestLink{{Repo: foreign.Repo, Number: foreign.Number}}); err != nil {
					return err
				}
				message, err := mergeForwardMessageOf(issue, phase.Merging, target, claim.RoleImplementer,
					claim.Token(treeRoleToken(t, issue.Key, claim.RoleImplementer)), record.MergeForwardAsk)
				if err != nil {
					return err
				}
				return engine.enqueue(t.Context(), tx, issue.Key, message)
			})
			messages := mergeForwardMessages(t, pool)
			if len(messages) != 1 {
				t.Fatalf("the queued merge-forward messages = %+v, want the selected ask alone", messages)
			}
			seedRecord(t, pool, func(tx pgx.Tx) error {
				_, pr, left, err := MergeForwardAt(t.Context(), engine.store, tx, issue.Key, messages[0])
				if err != nil {
					return err
				}
				if pr == nil || pr.Repo != target.Repo || pr.Number != target.Number || left != "" {
					t.Fatalf("the queued ask is judged on %+v (%q), want %s#42 still owed", pr, left, repo)
				}
				return recordAskEnd(t.Context(), engine.store, tx, issue, messages[0], true, 3)
			})
			other := storedIssue(t, pool, issue.Tree)
			seedRecord(t, pool, func(tx pgx.Tx) error {
				message := messages[0]
				message.Repo = target.Repo
				return recordAskEnd(t.Context(), engine.store, tx, other, message, true, 4)
			})
			for _, want := range []struct {
				pr     record.PullRequest
				launch uint64
			}{{target, 3}, {peer, 0}} {
				got := storedPullRequest(t, pool, want.pr.Repo, want.pr.Number)
				if got == nil || got.MergeForward == nil || got.MergeForward.SentLaunch != want.launch ||
					got.MergeForward.Landed != want.pr.MergeForward.Landed {
					t.Fatalf("the ask of %s#42 after both ends = %+v, want launch %d and landing %q",
						want.pr.Repo, got, want.launch, want.pr.MergeForward.Landed)
				}
			}
		})
	}
}

// The end of a delivered ask and the release of a first conflicting read each write the row of the
// pull request their message or fact names, and leave the other task's row as it was. LEGION-209's
// tasks a and b stand at one head, each with an ask of it told no launch and a first conflicting
// read of it. The implementer's ask that names b's #42 is delivered to launch 3: b's ask names
// launch 3, and a's still names none (recordAskEnd). The second read of #42 ends unconfirmed: b's
// first read is released, and a's stands (conflictConfirmDone).
//
// The fault it catches is a write of the row found by head, or of the issue's own row (its control:
// recordAskEnd on the first row whose ask is of the message's head, so a's ask names launch 3 and
// b's none).
func TestAnAskEndAndAConflictConfirmWriteOnlyTheirOwnTasksRow(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	read := &record.ConflictRead{Head: taskRowsHead, Base: "main", At: taskRowsFirstRead}
	same := taskRow{head: taskRowsHead, forward: askOf(taskRowsHead, ""), conflict: read}
	taskRowsIssue(t, pool, same, same)
	engine := testEngine(config.DesignGateRootIssues, nil)
	issue := storedIssue(t, pool, "LEGION-209")

	ask := record.MergeForwardMessage{Role: claim.RoleImplementer, Step: record.MergeForwardAsk, Head: taskRowsHead, Base: "main",
		Phase: phase.Merging, Repo: "acme/widgets", PullRequest: 42, Why: record.ConflictCheckNotGreen}
	seedRecord(t, pool, func(tx pgx.Tx) error {
		return recordAskEnd(t.Context(), engine.store, tx, issue, ask, true, 3)
	})
	if got := taskPullRequestOf(t, pool, "b").MergeForward; got == nil || got.SentLaunch != 3 {
		t.Fatalf("b's ask after the end of the ask that names #42 = %+v, want it told launch 3", got)
	}
	if got := taskPullRequestOf(t, pool, "a").MergeForward; got == nil || got.SentLaunch != 0 {
		t.Fatalf("a's ask after the end of the ask that names #42 = %+v, want it as it was, told no launch", got)
	}

	factTx(t, pool, engine, func(ctx context.Context, tx pgx.Tx) error {
		_, err := engine.conflictConfirmDone(ctx, tx, intake.ConflictConfirmDone{Issue: "LEGION-209", Repo: "acme/widgets", Number: 42, Head: taskRowsHead, FirstReadAt: taskRowsFirstRead})
		return err
	})
	if got := taskPullRequestOf(t, pool, "b").ConflictRead; got != nil {
		t.Fatalf("b's first conflicting read after the second read of #42 ended = %+v, want it released", got)
	}
	if got := taskPullRequestOf(t, pool, "a").ConflictRead; got == nil || got.Head != taskRowsHead || !got.At.Equal(taskRowsFirstRead) {
		t.Fatalf("a's first conflicting read after the second read of #42 ended = %+v, want it as it was", got)
	}
}

// linkedAskHead is the head that b's own pull request of taskRowsIssue and the pull request
// LEGION-209 links in acme/gadgets both stand at, each asked to merge it forward.
const linkedAskHead = "head-of-the-link"

// The end of a delivered ask of a pull request the issue links in another repository records the
// launch the ask reached on that pull request's row, which no task holds, and writes no other row.
// LEGION-209's tasks a and b have their own pull requests in the issue's repository, acme/widgets
// #41 and #42, and the issue links acme/gadgets#42, a pull request of the same number in another
// repository. b's #42 and the linked acme/gadgets#42 stand at one head, each with an ask to the
// implementer to merge it forward, told no launch, so only the repository tells the two rows apart.
// The implementer's ask of the linked pull request, as the workflow queues it
// (mergeForwardMessageOf), is delivered to launch 3: the linked row's ask names launch 3, and a's
// and b's rows are as they were.
//
// The fault it catches is the lookup of the row by number among each task's rows alone, which no
// linked pull request and no pull request of another repository is among (its control:
// recordAskEnd reading the row numbered 42 among each task's rows (record.Store.TaskPullRequests)
// for every message, so b's #42 names launch 3 and the linked row none).
func TestADeliveredAskOfALinkedPullRequestOfAnotherRepositoryRecordsItsLaunchOnThatRow(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	taskRowsIssue(t, pool, taskRow{head: "head-a"}, taskRow{head: linkedAskHead, forward: askOf(linkedAskHead, "")})
	seedRecord(t, pool, func(tx pgx.Tx) error {
		return record.NewStore().ReplacePullRequestLinks(t.Context(), tx, "LEGION-209",
			[]record.PullRequestLink{{Issue: "LEGION-209", Repo: "acme/gadgets", Number: 42}})
	})
	seedPR(t, pool, record.PullRequest{Issue: "LEGION-209", Repo: "acme/gadgets", Number: 42, Branch: "fix/gadgets", Base: "main",
		HeadSHA: linkedAskHead, Failing: []string{}, State: record.PullRequestOpen, MergeForward: askOf(linkedAskHead, "")})
	linked := storedPullRequest(t, pool, "acme/gadgets", 42)
	if linked == nil || !linked.Linked || linked.Task != "" {
		t.Fatalf("acme/gadgets#42 = %+v, want a pull request LEGION-209 links and no task holds", linked)
	}
	before := map[string]record.PullRequest{"a": taskPullRequestOf(t, pool, "a"), "b": taskPullRequestOf(t, pool, "b")}
	engine := testEngine(config.DesignGateRootIssues, nil)

	issue := storedIssue(t, pool, "LEGION-209")
	seedRecord(t, pool, func(tx pgx.Tx) error {
		ctx := t.Context()
		token, err := roleWorkerIn(ctx, engine.store, tx, issue, claim.RoleImplementer)
		if err != nil {
			return err
		}
		ask, err := mergeForwardMessageOf(issue, phase.Merging, *linked, claim.RoleImplementer, token, record.MergeForwardAsk)
		if err != nil {
			return err
		}
		_, err = MergeForwardAskEnded(ctx, engine.store, engine.log, tx, "LEGION-209", ask, token, true, 3, 3, engine.now())
		return err
	})
	if got := storedPullRequest(t, pool, "acme/gadgets", 42); got == nil || got.MergeForward == nil || got.MergeForward.SentLaunch != 3 {
		t.Errorf("the linked acme/gadgets#42 after the end of its ask = %+v, want its ask told launch 3", got)
	}
	for task, was := range before {
		if got := taskPullRequestOf(t, pool, task); !reflect.DeepEqual(got, was) {
			t.Errorf("task %s's acme/widgets#%d after the end of the linked pull request's ask = %+v, want it as it was: %+v", task, was.Number, got, was)
		}
	}
}
