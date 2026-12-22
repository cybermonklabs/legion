package record

import (
	"context"
	"encoding/json"
	"fmt"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
)

// keyedPullRequest is an open pull request of LEGION-208 in repo, numbered number, on the issue's
// own branch, onto base.
func keyedPullRequest(repo string, number int, base string) PullRequest {
	return PullRequest{Issue: planIssue, Repo: repo, Number: number, Branch: "legion/" + planIssue, Base: base,
		HeadSHA: fmt.Sprintf("head-%d", number), Failing: []string{}, State: PullRequestOpen}
}

// repoNumbers is each of prs as owner/name#number, the repository lowered, in order.
func repoNumbers(prs []PullRequest) []string {
	named := make([]string, len(prs))
	for i, pr := range prs {
		named[i] = fmt.Sprintf("%s#%d", strings.ToLower(pr.Repo), pr.Number)
	}
	return named
}

// The record keeps one row for each pull request of an issue, keyed by its repository and its
// number (dispatch://INFRA-5910 D1), and the issue is a column of the row. LEGION-208's plan has
// one task, a, which holds the issue's own branch, legion/LEGION-208, in the issue's repository,
// acme/widgets, whose default branch is release/v7.1. Four pull requests stand on that one branch
// name: two in acme/widgets, #40 onto a branch of its own and #41 onto the issue's default branch,
// and two in acme/gadgets, #41 and #46. All four read back by their repository and number, each its
// own row. A read that has only a branch answers each open row on it, and a row closed leaves that
// answer. A row written again under another spelling of its repository is the same row: the issue
// keeps one row of it, and the write lands on it.
//
// A pull request of another repository on a branch name a task holds is no task's (D7):
// acme/gadgets' two read the task "", and the plan holds no branch of acme/gadgets. Of the two of
// task a, the task's own is #41, the first whose base is the issue's default branch, though #40 has
// the lower number; #40 is another pull request of the task. The task reads leave out each pull
// request of another repository, and the set of the issue holds the task's rows and the linked
// acme/gadgets#41, not the unlinked acme/gadgets#46.
//
// The fault it catches is the key (issue, branch): the second row of the branch replaces the first,
// and acme/gadgets' rows take acme/widgets' place.
func TestAPullRequestIsKeyedByRepositoryAndNumber(t *testing.T) {
	ctx := context.Background()
	st := migratedStore(t)
	records := NewStore()
	issue := issueFixture(planIssue)
	branch := "legion/" + planIssue
	other := keyedPullRequest("acme/widgets", 40, branch+"-ci-base")
	own := keyedPullRequest("acme/widgets", 41, issue.DefaultBranch)
	gadgets := keyedPullRequest("acme/gadgets", 41, "main")
	gadgetsSecond := keyedPullRequest("acme/gadgets", 46, "main")
	every := []PullRequest{other, own, gadgets, gadgetsSecond}
	inTx(t, st, func(tx pgx.Tx) {
		must(t, writeIssue(ctx, tx, records, issue))
		v := PlanVersion{Issue: planIssue, Generation: issue.Generation, Version: 1, ArtifactID: planAuthor, Source: PlanSourceOwner,
			GivenBy: planOwner, GivenAt: planGivenAt}
		putPlan(t, tx, v, []PlanTask{{Issue: planIssue, Generation: issue.Generation, Task: "a", PlanVersion: 1,
			BlockText: "Build the widget.", State: TaskRunning}}, nil)
		given, err := records.AssignTaskBranch(ctx, tx, taskOf(t, tx, planIssue, issue.Generation, "a").ID)
		must(t, err)
		if given != branch {
			t.Fatalf("task a's branch = %q, want the issue's own, %s", given, branch)
		}
		for _, pr := range every {
			must(t, records.PutPullRequest(ctx, tx, pr))
		}
	})

	inTx(t, st, func(tx pgx.Tx) {
		var rows int
		must(t, tx.QueryRow(ctx, `select count(*) from pull_requests where issue = $1`, planIssue).Scan(&rows))
		if rows != len(every) {
			t.Fatalf("LEGION-208 holds %d pull request rows, want %d: one for each pull request, whatever its branch", rows, len(every))
		}
		for _, want := range every {
			got, err := records.PullRequestByNumber(ctx, tx, want.Repo, want.Number)
			must(t, err)
			if got == nil || got.Issue != planIssue || got.Repo != want.Repo || got.Branch != want.Branch || got.Base != want.Base ||
				got.HeadSHA != want.HeadSHA {
				t.Fatalf("%s#%d by number = %+v, want its own row: %+v", want.Repo, want.Number, got, want)
			}
			row, err := records.PullRequestRowByNumber(ctx, tx, want.Repo, want.Number)
			must(t, err)
			if row == nil || row.HeadSHA != want.HeadSHA {
				t.Fatalf("the row of %s#%d by number = %+v, want its own row at %s", want.Repo, want.Number, row, want.HeadSHA)
			}
		}
		for repo, want := range map[string][]string{
			"acme/widgets": {"acme/widgets#40", "acme/widgets#41"},
			"ACME/Gadgets": {"acme/gadgets#41", "acme/gadgets#46"},
		} {
			whole, err := records.OpenPullRequestsOnBranch(ctx, tx, repo, branch)
			must(t, err)
			rowsOnly, err := records.OpenPullRequestRowsOnBranch(ctx, tx, repo, branch)
			must(t, err)
			if got := repoNumbers(whole); !reflect.DeepEqual(got, want) {
				t.Fatalf("the open pull requests of %s on %s = %v, want %v: each open row on the branch", repo, branch, got, want)
			}
			if got := repoNumbers(rowsOnly); !reflect.DeepEqual(got, want) {
				t.Fatalf("the open pull request rows of %s on %s = %v, want %v", repo, branch, got, want)
			}
		}

		// A pull request of another repository on the task's branch name is no task's (D7).
		for _, want := range []struct {
			pr   PullRequest
			task string
		}{{other, "a"}, {own, "a"}, {gadgets, ""}, {gadgetsSecond, ""}} {
			got, err := records.PullRequestByNumber(ctx, tx, want.pr.Repo, want.pr.Number)
			must(t, err)
			if got.Task != want.task {
				t.Fatalf("the task of %s#%d = %q, want %q: a task holds its branch in its issue's repository alone", want.pr.Repo, want.pr.Number,
					got.Task, want.task)
			}
		}
		stored := readPlan(t, tx, planIssue, issue.Generation)
		if !stored.HoldsBranch(issue, "ACME/widgets", branch) || stored.HoldsBranch(issue, "acme/gadgets", branch) {
			t.Fatalf("the plan holds %s in acme/widgets = %t and in acme/gadgets = %t, want the issue's repository alone, in any spelling",
				branch, stored.HoldsBranch(issue, "ACME/widgets", branch), stored.HoldsBranch(issue, "acme/gadgets", branch))
		}
		if task, ok := stored.TaskOfBranch(issue, "acme/gadgets", branch); ok || task != "" {
			t.Fatalf("the task of %s in acme/gadgets = %q, %t; want none", branch, task, ok)
		}

		// The task's own pull request is the first whose base is the issue's default branch, and so is
		// the own pull request of the branch task a holds, the issue's own.
		a := taskOf(t, tx, planIssue, issue.Generation, "a").ID
		ofTask, err := records.PullRequestOfTask(ctx, tx, a)
		must(t, err)
		rowOfTask, err := records.PullRequestRowOfTask(ctx, tx, a)
		must(t, err)
		merge, err := records.MergePullRequest(ctx, tx, planIssue)
		must(t, err)
		onBranch, err := records.PullRequestOnBranch(ctx, tx, planIssue, branch)
		must(t, err)
		for name, got := range map[string]*PullRequest{
			"PullRequestOfTask": ofTask, "PullRequestRowOfTask": rowOfTask, "MergePullRequest": merge, "PullRequestOnBranch": onBranch,
		} {
			if got == nil || got.Repo != own.Repo || got.Number != own.Number {
				t.Fatalf("%s of task a = %+v, want %s#%d, the first on the default branch", name, got, own.Repo, own.Number)
			}
		}
	})

	// A link of acme/gadgets#41: the task reads leave it out, the issue's set holds it, and
	// LeftPullRequests answers the unlinked acme/gadgets#46 alone.
	inTx(t, st, func(tx pgx.Tx) {
		must(t, records.ReplacePullRequestLinks(ctx, tx, planIssue, []PullRequestLink{{Repo: "Acme/Gadgets", Number: 41}}))
	})
	inTx(t, st, func(tx pgx.Tx) {
		linked, err := records.PullRequestByNumber(ctx, tx, gadgets.Repo, gadgets.Number)
		must(t, err)
		unlinked, err := records.PullRequestByNumber(ctx, tx, gadgetsSecond.Repo, gadgetsSecond.Number)
		must(t, err)
		if !linked.Linked || unlinked.Linked {
			t.Fatalf("acme/gadgets#41 linked = %t and #46 linked = %t, want the link read for #41 alone", linked.Linked, unlinked.Linked)
		}
		tasks, err := records.TaskPullRequests(ctx, tx, planIssue)
		must(t, err)
		if got, want := repoNumbers(tasks), []string{"acme/widgets#41", "acme/widgets#40"}; !reflect.DeepEqual(got, want) {
			t.Fatalf("the task pull requests of %s = %v, want %v: the task's own first among its rows, and no pull request of another repository",
				planIssue, got, want)
		}
		projected, err := records.ProjectionPullRequests(ctx, tx, []string{planIssue, "LEGION-209"})
		must(t, err)
		if got, want := repoNumbers(projected[planIssue].Set), []string{"acme/gadgets#41", "acme/widgets#40", "acme/widgets#41"}; !reflect.DeepEqual(got, want) ||
			len(projected) != 1 {
			t.Fatalf("the projection of %s and LEGION-209 = %v, want %s's alone with the set %v: the task's pull requests and the linked one",
				planIssue, projected, planIssue, want)
		}
		if m := projected[planIssue].Merge; m == nil || m.Repo != own.Repo || m.Number != own.Number {
			t.Fatalf("the merge of %s = %+v, want %s#%d", planIssue, m, own.Repo, own.Number)
		}
		left, err := records.LeftPullRequests(ctx, tx, planIssue)
		must(t, err)
		if got, want := repoNumbers(left), []string{"acme/gadgets#46"}; !reflect.DeepEqual(got, want) {
			t.Fatalf("the left pull requests of %s = %v, want %v", planIssue, got, want)
		}
	})

	// The same pull request written under another spelling of its repository is the same row.
	again := own
	again.Repo, again.HeadSHA = "ACME/WIDGETS", "head-41-again"
	closed := gadgetsSecond
	closed.State = PullRequestClosed
	inTx(t, st, func(tx pgx.Tx) {
		must(t, records.PutPullRequest(ctx, tx, again))
		must(t, records.PutPullRequest(ctx, tx, closed))
	})
	inTx(t, st, func(tx pgx.Tx) {
		var rows int
		must(t, tx.QueryRow(ctx, `select count(*) from pull_requests where lower(repo) = 'acme/widgets' and number = 41`).Scan(&rows))
		if rows != 1 {
			t.Fatalf("acme/widgets#41 holds %d rows after a write under ACME/WIDGETS, want one", rows)
		}
		for _, name := range []string{"acme/widgets", "Acme/Widgets"} {
			got, err := records.PullRequestByNumber(ctx, tx, name, 41)
			must(t, err)
			if got == nil || got.HeadSHA != again.HeadSHA || got.Issue != planIssue {
				t.Fatalf("%s#41 = %+v, want the row the second spelling wrote, at %s", name, got, again.HeadSHA)
			}
		}
		open, err := records.OpenPullRequestsOnBranch(ctx, tx, "acme/gadgets", branch)
		must(t, err)
		if got, want := repoNumbers(open), []string{"acme/gadgets#41"}; !reflect.DeepEqual(got, want) {
			t.Fatalf("the open pull requests of acme/gadgets on %s after #46 closed = %v, want %v", branch, got, want)
		}
		// MovePullRequest and DeletePullRequest key on (lower(repo), number).
		must(t, records.MovePullRequest(ctx, tx, "acme/gadgets", 46, "acme/moved"))
		moved, err := records.PullRequestRowByNumber(ctx, tx, "ACME/MOVED", 46)
		must(t, err)
		if moved == nil || moved.Repo != "acme/moved" {
			t.Fatalf("moved acme/gadgets#46 = %+v, want acme/moved#46", moved)
		}
		must(t, records.DeletePullRequest(ctx, tx, "ACME/MOVED", 46))
		gone, err := records.PullRequestRowByNumber(ctx, tx, "acme/moved", 46)
		must(t, err)
		if gone != nil {
			t.Fatalf("deleted acme/moved#46 = %+v, want nil", gone)
		}
	})
}

// A run names the own pull request of its task's branch by its repository and its number
// (Run.PullRequest), chosen as every read of that branch's pull request chooses it (ownOnBranch),
// and the reads of a run's pull request (PullRequestOfRun, PullRequestRowOfRun) read that one pull
// request, never the branch again. The issue's task a holds the issue's own branch in
// acme/widgets, and a start while only acme/gadgets#41, of another repository, stands on that
// branch names none. A write of acme/widgets#40, onto a base of its own, names it on the open run,
// which began before any pull request of its own, and a write of acme/widgets#41, onto the issue's
// default branch, takes its place; a start with both on the branch is one run, naming #41. A link
// of acme/gadgets#41 and a write of it name nothing on any run. An ended run keeps the pull request
// it named when a later write leaves the branch another own pull request, which the open run then
// names: #41 closes and the open run names #40, then acme/widgets#44 opens onto the default branch
// and the open run names it, while the ended run still reads #41. The rename pass and a move of
// the pull request carry the name a run keeps to its pull request's new repository, and select no
// other pull request for it.
//
// The faults it catches are a start that joins every row of its branch, which inserts two rows of
// one key and fails the start, a write that names whatever pull request it writes on the branch's
// open runs, a write that renames an ended run, a read of a run's pull request that reads its
// branch now (which answers #44 for the ended run of #41), and a rename or a move that leaves a run
// naming the repository its pull request left.
func TestARunNamesItsBranchsOwnPullRequest(t *testing.T) {
	ctx := context.Background()
	st := migratedStore(t)
	records := NewStore()
	issue := issueFixture(planIssue)
	branch := "legion/" + planIssue
	const agent claim.Token = "legion-legion-legion-208-implementer"
	at := time.Date(2026, 12, 7, 12, 0, 0, 0, time.UTC)
	reads := []struct {
		name string
		read func(context.Context, pgx.Tx, StepRef) (*PullRequest, error)
	}{{"PullRequestOfRun", records.PullRequestOfRun}, {"PullRequestRowOfRun", records.PullRequestRowOfRun}}
	// named is the pull request the run ref names, owner/name#number, "" for none, as its stored run
	// names it (Run.PullRequest); the test fails unless each read of a run's pull request reads that
	// same row.
	named := func(tx pgx.Tx, ref StepRef) string {
		t.Helper()
		run, found, err := records.Run(ctx, tx, ref)
		must(t, err)
		if !found {
			t.Fatalf("Run of %+v found no run", ref)
		}
		stored := ""
		if run.PullRequest != nil {
			stored = fmt.Sprintf("%s#%d", run.PullRequest.Repo, run.PullRequest.Number)
		}
		for _, of := range reads {
			pr, err := of.read(ctx, tx, ref)
			must(t, err)
			got := ""
			if pr != nil {
				got = fmt.Sprintf("%s#%d", pr.Repo, pr.Number)
			}
			if got != stored {
				t.Fatalf("%s of %+v = %q, want %q, the pull request its stored run names", of.name, ref, got, stored)
			}
		}
		return stored
	}
	inTx(t, st, func(tx pgx.Tx) {
		must(t, writeIssue(ctx, tx, records, issue))
		v := PlanVersion{Issue: planIssue, Generation: issue.Generation, Version: 1, ArtifactID: planAuthor, Source: PlanSourceOwner,
			GivenBy: planOwner, GivenAt: planGivenAt}
		putPlan(t, tx, v, []PlanTask{{Issue: planIssue, Generation: issue.Generation, Task: "a", PlanVersion: 1,
			BlockText: "Build the widget.", State: TaskRunning}}, nil)
		given, err := records.AssignTaskBranch(ctx, tx, taskOf(t, tx, planIssue, issue.Generation, "a").ID)
		must(t, err)
		if given != branch {
			t.Fatalf("task a's branch = %q, want the issue's own, %s", given, branch)
		}
		a := taskOf(t, tx, planIssue, issue.Generation, "a").ID
		begin := func(position int) StepRef {
			t.Helper()
			run, err := records.StartRun(ctx, tx, a, TaskPlace{Kind: PlaceStep, Position: position},
				runStart(StepPlace{Task: "a", Kind: PlaceStep, Place: position}, agent, at))
			must(t, err)
			return run.Ref
		}
		wantNamed := func(what string, ref StepRef, want string) {
			t.Helper()
			if got := named(tx, ref); got != want {
				t.Fatalf("%s names %q, want %q", what, got, want)
			}
		}

		must(t, records.PutPullRequest(ctx, tx, keyedPullRequest("acme/gadgets", 41, "main")))
		first := begin(1)
		wantNamed("a start with acme/gadgets#41 alone on the branch", first, "")
		must(t, records.PutPullRequest(ctx, tx, keyedPullRequest("acme/widgets", 40, branch+"-ci-base")))
		wantNamed("the open run after a write of acme/widgets#40", first, "acme/widgets#40")
		must(t, records.PutPullRequest(ctx, tx, keyedPullRequest("acme/widgets", 41, issue.DefaultBranch)))
		wantNamed("the open run after a write of acme/widgets#41 onto the default branch", first, "acme/widgets#41")
		second := begin(2)
		wantNamed("a start with two pull requests of its repository on the branch", second, "acme/widgets#41")

		must(t, records.ReplacePullRequestLinks(ctx, tx, planIssue, []PullRequestLink{{Repo: "acme/gadgets", Number: 41}}))
		must(t, records.PutPullRequest(ctx, tx, keyedPullRequest("acme/gadgets", 41, issue.DefaultBranch)))
		wantNamed("the open run after a write of the linked acme/gadgets#41", second, "acme/widgets#41")

		end(t, tx, first)
		closed := keyedPullRequest("acme/widgets", 41, issue.DefaultBranch)
		closed.State = PullRequestClosed
		must(t, records.PutPullRequest(ctx, tx, closed))
		wantNamed("the open run after acme/widgets#41 closed", second, "acme/widgets#40")
		wantNamed("the ended run after acme/widgets#41 closed", first, "acme/widgets#41")
		must(t, records.PutPullRequest(ctx, tx, keyedPullRequest("acme/widgets", 44, issue.DefaultBranch)))
		wantNamed("the open run after a later acme/widgets#44 onto the default branch", second, "acme/widgets#44")
		wantNamed("the ended run after a later acme/widgets#44 onto the default branch", first, "acme/widgets#41")

		if _, err := RenameIssueRepository(ctx, tx, planIssue, "acme/widgets", "acme/renamed"); err != nil {
			t.Fatalf("rename acme/widgets to acme/renamed on %s: %v", planIssue, err)
		}
		wantNamed("the ended run after the rename", first, "acme/renamed#41")
		wantNamed("the open run after the rename", second, "acme/renamed#44")
		must(t, records.MovePullRequest(ctx, tx, "ACME/RENAMED", 41, "acme/moved"))
		wantNamed("the ended run after its pull request moved", first, "acme/moved#41")
		wantNamed("the open run after another pull request moved", second, "acme/renamed#44")
	})
}

// A row of each kind that names a pull request by its number, as the release before this one
// wrote it, carries no repository: that release read each in its issue's repository. Such a row
// still decodes, and it names the issue's repository (D8 of dispatch://INFRA-5910): a merge-queue
// read, a merge-queue removal, a conflict's second read and a merge forward's message. A row of
// this release names the repository it carries, in another repository than the issue's too.
func TestAnOutboxRowOfTheReleaseBeforeReadsInTheIssuesRepository(t *testing.T) {
	const issueRepo, otherRepo = "acme/widgets", "acme/gadgets"
	firstRead := time.Date(2026, 11, 27, 1, 0, 0, 0, time.UTC)
	for _, row := range []struct {
		kind    OutboxKind
		payload string
	}{
		{OutboxKindMergeQueueRead, `{"number":42,"head":"c0de"}`},
		{OutboxKindMergeQueueRemoval, `{"number":42,"head":"c0de","unread":true}`},
		{OutboxKindConflictConfirm, `{"number":42,"head":"c0de","firstReadAt":"` + firstRead.Format(time.RFC3339) + `"}`},
		{OutboxKindMergeForward, `{"role":"implementer","step":"ask","head":"c0de","base":"main","phase":"implementing","pullRequest":42,"why":"` +
			string(ConflictCheckNotGreen) + `"}`},
	} {
		t.Run(string(row.kind), func(t *testing.T) {
			for _, tc := range []struct {
				payload, want string
			}{
				{row.payload, issueRepo},
				{row.payload[:len(row.payload)-1] + `,"repo":"` + otherRepo + `"}`, otherRepo},
			} {
				payload, err := DecodeOutboxPayload(OutboxRow{ID: 7, Kind: row.kind, Issue: planIssue, Payload: json.RawMessage(tc.payload)})
				if err != nil {
					t.Fatalf("decode the row %s: %v", tc.payload, err)
				}
				named, ok := payload.(interface{ RepoOf(issueRepo string) string })
				if !ok {
					t.Fatalf("the %s payload %T names no repository of its pull request", row.kind, payload)
				}
				if got := named.RepoOf(issueRepo); got != tc.want {
					t.Fatalf("the row %s names the repository %q, want %q", tc.payload, got, tc.want)
				}
			}
		})
	}
}

// GitHub's draft clock, not a handler's copy or the run's generation, owns the flag.
func TestPullRequestDraftObservationsAreFencedAndSurviveOtherWrites(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	st, records := migratedStore(t), NewStore()
	issue := issueFixture(planIssue)
	pr := keyedPullRequest("acme/widgets", 41, issue.DefaultBranch)
	at := time.Date(2026, 12, 12, 22, 0, 0, 0, time.UTC)
	inTx(t, st, func(tx pgx.Tx) {
		must(t, writeIssue(ctx, tx, records, issue))
		pr.Draft, pr.DraftAt = true, at
		must(t, records.PutPullRequest(ctx, tx, pr))
		read := func(draft bool, clock time.Time) {
			t.Helper()
			got, err := records.PullRequestByNumber(ctx, tx, "ACME/Widgets", 41)
			must(t, err)
			if got == nil || got.Draft != draft || !got.DraftAt.Equal(clock) {
				t.Fatalf("draft observation = %+v, want draft %t at %s", got, draft, clock)
			}
		}
		read(false, time.Time{})
		for i, row := range []struct {
			name    string
			draft   bool
			at      time.Time
			changed bool
			want    bool
			clock   time.Time
		}{
			{"unclocked first", true, time.Time{}, true, true, time.Time{}},
			{"first clock", false, at, true, false, at},
			{"newer", true, at.Add(time.Minute), true, true, at.Add(time.Minute)},
			{"older", false, at, false, true, at.Add(time.Minute)},
			{"equal", false, at.Add(time.Minute), true, false, at.Add(time.Minute)},
			{"same flag newer clock", false, at.Add(2 * time.Minute), false, false, at.Add(2 * time.Minute)},
			{"zero keeps clock", true, time.Time{}, true, true, at.Add(2 * time.Minute)},
		} {
			// The daemon's own clock, a different instant per row: only a row that changes the flag
			// stamps it.
			recordedAt := at.Add(time.Hour + time.Duration(i)*time.Second)
			before, err := records.PullRequestByNumber(ctx, tx, "ACME/Widgets", 41)
			must(t, err)
			changed, err := records.SetPullRequestDraft(ctx, tx, "ACME/WIDGETS", 41, row.draft, row.at, recordedAt)
			must(t, err)
			if changed != row.changed {
				t.Fatalf("%s: changed = %t, want %t", row.name, changed, row.changed)
			}
			read(row.want, row.clock)
			after, err := records.PullRequestByNumber(ctx, tx, "ACME/Widgets", 41)
			must(t, err)
			wantChangedAt := before.DraftChangedAt
			if row.changed {
				wantChangedAt = recordedAt
			}
			if !after.DraftChangedAt.Equal(wantChangedAt) {
				t.Fatalf("%s: DraftChangedAt = %s, want %s", row.name, after.DraftChangedAt, wantChangedAt)
			}
		}
		stale := pr
		stale.Draft, stale.DraftAt, stale.HeadSHA = false, time.Time{}, "new-head"
		must(t, records.PutPullRequest(ctx, tx, stale))
		read(true, at.Add(2*time.Minute))
		_, err := records.ClearGeneration(ctx, tx, issue, forgetNothing)
		must(t, err)
		read(true, at.Add(2*time.Minute))
		changed, err := records.SetPullRequestDraft(ctx, tx, "acme/widgets", 9999, true, at, at)
		must(t, err)
		missing, err := records.PullRequestRowByNumber(ctx, tx, "acme/widgets", 9999)
		must(t, err)
		if changed || missing != nil {
			t.Fatalf("absent pull request: changed %t, row %+v; want no write", changed, missing)
		}
	})
}

func TestANextChangeReadsItsOpenPullRequestWhenTheMergeItFollowsReturns(t *testing.T) {
	t.Parallel()
	ctx, tx, records := t.Context(), runFixtureTx(t), NewStore()
	issue := issueFixture(planIssue)
	predecessor := keyedPullRequest(issue.Repo, 41, issue.DefaultBranch)
	predecessor.State, predecessor.MergedAsOwn = PullRequestMerged, true
	predecessor.MergeSHA, predecessor.MergedAt = "merge-41", planGivenAt
	issue.NextChange, issue.NextChanges = issue.Generation, 1
	issue.NextChangeFollows, issue.NextChangeFollowsRepo = predecessor.Number, "ACME/WIDGETS"
	must(t, writeIssue(ctx, tx, records, issue))
	place := TaskPlace{Kind: PlaceMerge}
	putPlan(t, tx, PlanVersion{Issue: issue.Key, Generation: issue.Generation, Version: 1,
		ArtifactID: planAuthor, Source: PlanSourceOwner, GivenBy: planOwner, GivenAt: planGivenAt},
		[]PlanTask{{Issue: issue.Key, Generation: issue.Generation, Task: "a", PlanVersion: 1,
			BlockText: "Build the widget.", Merges: true, State: TaskRunning, Place: place}}, nil)
	task := taskOf(t, tx, issue.Key, issue.Generation, "a").ID
	branch, err := records.AssignTaskBranch(ctx, tx, task)
	must(t, err)
	if branch != predecessor.Branch {
		t.Fatalf("the merging task holds %q, want %q, the predecessor's branch", branch, predecessor.Branch)
	}
	readOwn := func(stage, repo string, number int) {
		t.Helper()
		for _, reader := range []struct {
			name string
			read func() (*PullRequest, error)
		}{
			{"MergePullRequestRow", func() (*PullRequest, error) { return records.MergePullRequestRow(ctx, tx, issue.Key) }},
			{"MergeRunPullRequestRow", func() (*PullRequest, error) { return records.MergeRunPullRequestRow(ctx, tx, issue.Key) }},
			{"PullRequestRowOfTask", func() (*PullRequest, error) { return records.PullRequestRowOfTask(ctx, tx, task) }},
			{"PullRequestRowOnBranch", func() (*PullRequest, error) { return records.PullRequestRowOnBranch(ctx, tx, issue.Key, branch) }},
		} {
			got, err := reader.read()
			must(t, err)
			if got == nil || got.Repo != repo || got.Number != number {
				t.Errorf("%s: %s = %+v, want %s#%d", stage, reader.name, got, repo, number)
			}
		}
	}

	must(t, records.PutPullRequest(ctx, tx, predecessor))
	const token claim.Token = "legion-legion-legion-208-merger"
	run, err := records.StartRun(ctx, tx, task, place, runStart(place.StepPlace("a"), token, planGivenAt))
	must(t, err)
	end(t, tx, run.Ref)
	readOwn("the predecessor is the only row", issue.Repo, 41)

	// The ended run still names #41 when that row returns after #42 has opened on the same base.
	must(t, records.DeletePullRequest(ctx, tx, predecessor.Repo, predecessor.Number))
	current := keyedPullRequest(issue.Repo, 42, issue.DefaultBranch)
	unrelated := keyedPullRequest("acme/gadgets", 41, issue.DefaultBranch)
	for _, pr := range []PullRequest{current, unrelated, predecessor} {
		must(t, records.PutPullRequest(ctx, tx, pr))
	}
	readOwn("both rows after the predecessor returns", issue.Repo, 42)

	const renamed = "acme/renamed"
	_, err = RenameIssueRepository(ctx, tx, issue.Key, issue.Repo, renamed)
	must(t, err)
	readOwn("both rows after a repository rename", renamed, 42)
	history, err := records.PullRequestRowOfRun(ctx, tx, run.Ref)
	must(t, err)
	if history == nil || history.Repo != renamed || history.Number != 41 || !history.MergedAsOwn {
		t.Errorf("the ended run's historical row = %+v, want %s#41 with its original merge flag", history, renamed)
	}
	for _, want := range []PullRequest{predecessor, current, unrelated} {
		if want.Repo == issue.Repo {
			want.Repo = renamed
		}
		got, err := records.PullRequestByNumber(ctx, tx, strings.ToUpper(want.Repo), want.Number)
		must(t, err)
		if got == nil || got.Repo != want.Repo || got.Number != want.Number || got.State != want.State ||
			got.MergedAsOwn != want.MergedAsOwn {
			t.Errorf("lookup of %s#%d = %+v, want its own %s row (merged as own: %t)",
				want.Repo, want.Number, got, want.State, want.MergedAsOwn)
		}
	}
}

func TestTheMergeItFollowsRanksLastOnlyForTheCurrentNextChange(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name        string
		generation  uint64
		followsRepo string
		follows     int
		otherBranch bool
		want        int
	}{
		{name: "an unflagged predecessor cannot suppress an open row on the same base", generation: 3, followsRepo: "ACME/WIDGETS", follows: 41, want: 42},
		{name: "a root prefers an eligible row off its own branch to its predecessor", generation: 3, followsRepo: "acme/widgets", follows: 41, otherBranch: true, want: 42},
		{name: "same number in an unrelated repository", generation: 3, followsRepo: "acme/gadgets", follows: 41, want: 41},
		{name: "different number in the same repository", generation: 3, followsRepo: "acme/widgets", follows: 40, want: 41},
		{name: "ordinary run after a next change", generation: 2, followsRepo: "acme/widgets", follows: 41, want: 41},
	} {
		t.Run(tc.name, func(t *testing.T) {
			issue := issueFixture(planIssue)
			issue.Parent = nil
			issue.NextChange, issue.NextChangeFollowsRepo, issue.NextChangeFollows = tc.generation, tc.followsRepo, tc.follows
			first := keyedPullRequest(issue.Repo, 41, issue.DefaultBranch)
			first.State = PullRequestMerged
			second := keyedPullRequest(issue.Repo, 42, issue.DefaultBranch)
			if tc.otherBranch {
				second.Branch = "work/current"
			}
			rows := []pullRequestRow{{PullRequest: first}, {PullRequest: second}}
			for i := range rows {
				rows[i].classify(issue, nil)
			}
			at := ownPullRequest(rows, "")
			if at < 0 || rows[at].Number != tc.want {
				t.Fatalf("ownPullRequest chose index %d from #41 and #42, want #%d", at, tc.want)
			}
		})
	}
}
