package record

import (
	"context"
	"encoding/json"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
)

// settledHeadsAt is the clock the settled heads below were read at.
var settledHeadsAt = time.Date(2026, 11, 20, 9, 30, 0, 0, time.UTC)

// settledEntry is head's fence as one settlement of ci, run id, left it: the run and a status of
// deploy stamped with head.
func settledEntry(head string, id int64) Settlement {
	return Settlement{Head: head, CheckRuns: []AttemptRun{{Name: "ci", ID: id, Head: head, Conclusion: RunSucceeded, GitHubConclusion: "success"}},
		Failing: []string{}, Generation: id, Snapshot: head + "-snapshot",
		Statuses: []CommitStatus{{Context: "deploy", State: CommitStatusSuccess, CreatedAt: settledHeadsAt, Head: head}}}
}

// fencedPullRequest is key's pull request open on main at h3, remembering the fences of h1, h2
// and h3, with a head run open from h2 whose anchor remembered those of h1 and h2.
func fencedPullRequest(key string) PullRequest {
	return PullRequest{Issue: key, Repo: "acme/widgets", Number: 7, Branch: "legion/" + key, Base: "main", HeadSHA: "h3",
		HeadUpdatedAt: settledHeadsAt, Failing: []string{}, Cancelled: []string{}, State: PullRequestOpen,
		SettledHeads: []Settlement{settledEntry("h1", 1), settledEntry("h2", 2), settledEntry("h3", 3)},
		Run: &HeadRun{Anchor: Judgement{HeadSHA: "h2", Failing: []string{}, Cancelled: []string{}}, Steps: []RunStep{{Head: "h3", Before: "h2"}},
			Settled: []Settlement{settledEntry("h1", 1), settledEntry("h2", 2)}}}
}

// settledHeadRows is each row pull_request_settled_heads holds for issue's pull requests, as its
// kind, position, head and fence text, by kind and position.
func settledHeadRows(t *testing.T, tx pgx.Tx, issue string) []string {
	t.Helper()
	rows, err := tx.Query(context.Background(), `select h.kind || ' ' || h.position || ' ' || h.head || ' ' || h.fence::text
		from pull_request_settled_heads h join pull_requests pr on pr.repo = h.repo and pr.number = h.number
		where pr.issue = $1 order by h.kind, h.position`, issue)
	must(t, err)
	defer rows.Close()
	var held []string
	for rows.Next() {
		var row string
		must(t, rows.Scan(&row))
		held = append(held, row)
	}
	must(t, rows.Err())
	return held
}

// The heads the mixed entries below are of, as long as GitHub's: rowHead is the head each entry
// is remembered for, otherHead another the fence holds a run and a status of.
const (
	rowHead   = "c8fecac2897fa42ffe5f232242508914ec422b0f"
	otherHead = "4859c45994ab7d1e0c3b2a1f0e9d8c7b6a594837"
)

// mixedEntry is rowHead's fence holding a run and a status of rowHead, a run and a status of
// otherHead (classify.HeadRuns reads a run's own head, so a fence can hold one of another head),
// and a run with no head, as a row written before the runs carried one holds it.
func mixedEntry() Settlement {
	return Settlement{Head: rowHead, CheckRuns: []AttemptRun{
		{Name: "ci", ID: 11, Head: rowHead, Conclusion: RunSucceeded, GitHubConclusion: "success"},
		{Name: "deploy", ID: 12, Head: otherHead, Conclusion: RunFailed},
		{Name: "lint", ID: 9}},
		Failing: []string{"deploy"}, Cancelled: []string{}, Generation: 4, Snapshot: "snapshot-4",
		Statuses: []CommitStatus{{Context: "license", State: CommitStatusError, CreatedAt: settledHeadsAt, Head: rowHead},
			{Context: "preview", State: CommitStatusSuccess, CreatedAt: settledHeadsAt.Add(time.Minute), Head: otherHead}}}
}

// mixedPullRequest is fencedPullRequest remembering mixedEntry among its own heads and among its
// head run's, beside an entry whose lists are empty and one whose lists are nil but its runs.
func mixedPullRequest(key string) PullRequest {
	pr := fencedPullRequest(key)
	pr.SettledHeads = []Settlement{settledEntry("h1", 1), mixedEntry(), {Head: "h2", CheckRuns: []AttemptRun{}}}
	pr.Run.Settled = []Settlement{mixedEntry(),
		{Head: "h2", CheckRuns: []AttemptRun{}, Failing: []string{}, Cancelled: []string{}, Statuses: []CommitStatus{}}}
	return pr
}

// What a pull request remembers of its settled heads, its own and its open head run's, reads back
// through each whole read of it exactly as it was put: each run and status with the head it was put
// with - the entry's own, another, or none - and each list nil or empty as it was.
func TestBothKindsOfSettledHeadReadBackAsTheyWerePut(t *testing.T) {
	ctx := context.Background()
	st := migratedStore(t)
	records := NewStore()
	issue := issueFixture("LEGION-208")
	pr := mixedPullRequest(issue.Key)
	inTx(t, st, func(tx pgx.Tx) {
		must(t, writeIssue(ctx, tx, records, issue))
		must(t, records.PutPullRequest(ctx, tx, pr, PullRequestWritePut))
		v, tasks, steps := ownersPlan(issue.Key, issue.Generation, 1, planOwner, planGivenAt)
		putPlan(t, tx, v, tasks, steps)
		_, err := records.AssignTaskBranch(ctx, tx, taskOf(t, tx, issue.Key, issue.Generation, "a").ID)
		must(t, err)
		task := taskOf(t, tx, issue.Key, issue.Generation, "a").ID
		place := TaskPlace{Kind: PlaceStep, Position: 1}
		must(t, records.MoveTask(ctx, tx, task, place, TaskRunning))
		run, err := records.StartRun(ctx, tx, task, place, runStart(place.StepPlace("a"), "legion-legion-legion-208-implementer", settledHeadsAt))
		must(t, err)
		end(t, tx, run.Ref)
	})
	inTx(t, st, func(tx pgx.Tx) {
		for _, read := range []struct {
			name string
			read func() (*PullRequest, error)
		}{
			{"MergePullRequest", func() (*PullRequest, error) { return records.MergePullRequest(ctx, tx, issue.Key) }},
			{"PullRequestOfTask", func() (*PullRequest, error) {
				return records.PullRequestOfTask(ctx, tx, taskOf(t, tx, issue.Key, issue.Generation, "a").ID)
			}},
			{"PullRequestOfLatestRun", func() (*PullRequest, error) {
				pr, ran, err := records.PullRequestOfLatestRun(ctx, tx, taskOf(t, tx, issue.Key, issue.Generation, "a").ID,
					TaskPlace{Kind: PlaceStep, Position: 1})
				if err == nil && !ran {
					t.Fatal("PullRequestOfLatestRun found no run, want the ended implementer run")
				}
				return pr, err
			}},
			{"TaskPullRequests", func() (*PullRequest, error) {
				prs, err := records.TaskPullRequests(ctx, tx, issue.Key)
				if err != nil || len(prs) != 1 {
					return nil, err
				}
				return &prs[0], nil
			}},
			{"PullRequestOnBranch", func() (*PullRequest, error) { return records.PullRequestOnBranch(ctx, tx, issue.Key, pr.Branch) }},
			{"PullRequestByNumber", func() (*PullRequest, error) { return records.PullRequestByNumber(ctx, tx, pr.Repo, pr.Number) }},
			{"OpenPullRequestsOnBranch", func() (*PullRequest, error) {
				prs, err := records.OpenPullRequestsOnBranch(ctx, tx, pr.Repo, pr.Branch)
				if len(prs) != 1 {
					return nil, err
				}
				return &prs[0], err
			}},
		} {
			got, err := read.read()
			must(t, err)
			if got == nil || !reflect.DeepEqual(got.SettledHeads, pr.SettledHeads) {
				t.Errorf("%s reads the pull request remembering %+v, want %+v", read.name, got, pr.SettledHeads)
				continue
			}
			if got.Run == nil || !reflect.DeepEqual(got.Run.Settled, pr.Run.Settled) {
				t.Errorf("%s reads the head run %+v, want it remembering %+v", read.name, got.Run, pr.Run.Settled)
			}
		}
	})
}

// The verdict a skipped run of the fence keeps (AttemptRun.Verdict: the newest run of its name
// that was not skipped, its id and conclusion) reads back wherever the fence is kept: the pull
// request's own check runs, the fences it remembers of its settled heads, and its open head run's
// anchor and remembered fences.
func TestAVerdictReadsBackWhereverTheFenceIsKept(t *testing.T) {
	ctx := context.Background()
	st := migratedStore(t)
	records := NewStore()
	issue := issueFixture("LEGION-208")
	skipped := func(head string) AttemptRun {
		return AttemptRun{Name: "verify", ID: 300, Head: head, Conclusion: RunSkipped, GitHubConclusion: "skipped",
			Verdict: RunVerdict{ID: 200, Conclusion: RunFailed, GitHubConclusion: "failure"}}
	}
	pr := mixedPullRequest(issue.Key)
	pr.CheckedHead, pr.CheckRuns, pr.Failing = "h3", []AttemptRun{skipped("h3")}, []string{"verify"}
	pr.SettledHeads[1].CheckRuns = append(pr.SettledHeads[1].CheckRuns, skipped(rowHead))
	pr.Run.Settled[0].CheckRuns = append(pr.Run.Settled[0].CheckRuns, skipped(otherHead))
	pr.Run.Anchor.CheckedHead, pr.Run.Anchor.CheckRuns = "h2", []AttemptRun{skipped("h2")}
	inTx(t, st, func(tx pgx.Tx) {
		must(t, writeIssue(ctx, tx, records, issue))
		must(t, records.PutPullRequest(ctx, tx, pr, PullRequestWritePut))
	})
	inTx(t, st, func(tx pgx.Tx) {
		got, err := records.PullRequestOnBranch(ctx, tx, issue.Key, pr.Branch)
		must(t, err)
		switch {
		case got == nil:
			t.Fatal("the pull request is not read back")
		case !reflect.DeepEqual(got.CheckRuns, pr.CheckRuns):
			t.Errorf("its check runs read back %+v, want %+v", got.CheckRuns, pr.CheckRuns)
		case !reflect.DeepEqual(got.SettledHeads, pr.SettledHeads):
			t.Errorf("its settled heads read back %+v, want %+v", got.SettledHeads, pr.SettledHeads)
		case got.Run == nil || !reflect.DeepEqual(got.Run.Settled, pr.Run.Settled) || !reflect.DeepEqual(got.Run.Anchor.CheckRuns, pr.Run.Anchor.CheckRuns):
			t.Errorf("its head run reads back %+v, want %+v", got.Run, pr.Run)
		}
	})
}

// The fence a row keeps names no head of its own row's: a run or a status of the row's head is
// kept with no head, which the row's head column names once, while one of another head keeps that
// head and a run with no head keeps its empty one. Read as the database holds it, the row's head
// is nowhere in its fence.
func TestAStoredFenceNamesNotTheHeadOfItsRow(t *testing.T) {
	ctx := context.Background()
	st := migratedStore(t)
	records := NewStore()
	issue := issueFixture("LEGION-208")
	inTx(t, st, func(tx pgx.Tx) {
		must(t, writeIssue(ctx, tx, records, issue))
		must(t, records.PutPullRequest(ctx, tx, mixedPullRequest(issue.Key), PullRequestWritePut))
	})
	rows, err := st.Pool().Query(ctx, `select h.kind, h.fence::text from pull_request_settled_heads h
		join pull_requests pr on pr.repo = h.repo and pr.number = h.number where pr.issue = $1 and h.head = $2 order by h.kind`,
		issue.Key, rowHead)
	must(t, err)
	defer rows.Close()
	var kinds []string
	for rows.Next() {
		var kind, fence string
		must(t, rows.Scan(&kind, &fence))
		kinds = append(kinds, kind)
		if strings.Contains(fence, rowHead) {
			t.Errorf("the %s fence of %s names that head: %s", kind, rowHead, fence)
		}
		var stored struct {
			CheckRuns []map[string]any `json:"checkRuns"`
			Statuses  []map[string]any `json:"statuses"`
		}
		must(t, json.Unmarshal([]byte(fence), &stored))
		heads := map[string]any{}
		for _, run := range stored.CheckRuns {
			heads["run "+run["name"].(string)] = run["head"]
		}
		for _, status := range stored.Statuses {
			heads["status "+status["context"].(string)] = status["head"]
		}
		want := map[string]any{"run ci": nil, "run deploy": otherHead, "run lint": "", "status license": nil, "status preview": otherHead}
		if !reflect.DeepEqual(heads, want) {
			t.Errorf("the %s fence of %s keeps the heads %v, want %v (nil: none kept): %s", kind, rowHead, heads, want, fence)
		}
	}
	must(t, rows.Err())
	if want := []string{"head_run", "pull_request"}; !reflect.DeepEqual(kinds, want) {
		t.Errorf("the store holds the kinds %v of %s, want %v", kinds, rowHead, want)
	}
}

// Only the whole reads load what a pull request remembers of its settled heads (PullRequestOfTask,
// PullRequestOfRun, PullRequestOfLatestRun, MergePullRequest, TaskPullRequests, PullRequestOnBranch,
// PullRequestByNumber, PullRequestByBranch); a list read, and a read of the rows alone by their
// issue, or of the row alone by its issue's merge, a run, its issue and branch, its number or its
// branch, loads none of it. So a record such a read made is refused by PutPullRequest, with an
// error that names the read, and the memory the store holds is left as it was: written, it would
// have deleted every remembered head.
func TestAListedPullRequestIsRefusedByPutPullRequest(t *testing.T) {
	ctx := context.Background()
	st := migratedStore(t)
	records := NewStore()
	issue := issueFixture("LEGION-208")
	pr := fencedPullRequest(issue.Key)
	pr.Repo = issue.Repo
	inTx(t, st, func(tx pgx.Tx) {
		must(t, writeIssue(ctx, tx, records, issue))
		must(t, records.PutPullRequest(ctx, tx, pr, PullRequestWritePut))
		v, tasks, steps := ownersPlan(issue.Key, issue.Generation, 1, planOwner, planGivenAt)
		putPlan(t, tx, v, tasks, steps)
		task := taskOf(t, tx, issue.Key, issue.Generation, "a").ID
		_, err := records.AssignTaskBranch(ctx, tx, task)
		must(t, err)
		place := TaskPlace{Kind: PlaceStep, Position: 1}
		must(t, records.MoveTask(ctx, tx, task, place, TaskRunning))
		run, err := records.StartRun(ctx, tx, task, place, runStart(place.StepPlace("a"), "legion-legion-legion-208-implementer", settledHeadsAt))
		must(t, err)
		end(t, tx, run.Ref)
	})
	for _, list := range []struct {
		read string
		list func(tx pgx.Tx) ([]PullRequest, error)
	}{
		{"OpenPullRequests", func(tx pgx.Tx) ([]PullRequest, error) { return records.OpenPullRequests(ctx, tx, issue.Project) }},
		{"OpenPullRequestsOnBase", func(tx pgx.Tx) ([]PullRequest, error) {
			return records.OpenPullRequestsOnBase(ctx, tx, pr.Repo, pr.Base)
		}},
		{"PullRequestsOf", func(tx pgx.Tx) ([]PullRequest, error) {
			of, err := records.PullRequestsOf(ctx, tx, []string{issue.Key})
			return []PullRequest{of[issue.Key]}, err
		}},
		{"MergePullRequestRow", func(tx pgx.Tx) ([]PullRequest, error) {
			row, err := records.MergePullRequestRow(ctx, tx, issue.Key)
			return rowOf(row), err
		}},
		{"MergeRunPullRequestRow", func(tx pgx.Tx) ([]PullRequest, error) {
			row, err := records.MergeRunPullRequestRow(ctx, tx, issue.Key)
			return rowOf(row), err
		}},
		{"PullRequestRowOfLatestRun", func(tx pgx.Tx) ([]PullRequest, error) {
			row, ran, err := records.PullRequestRowOfLatestRun(ctx, tx, taskOf(t, tx, issue.Key, issue.Generation, "a").ID,
				TaskPlace{Kind: PlaceStep, Position: 1})
			if err == nil && !ran {
				t.Fatal("PullRequestRowOfLatestRun found no run, want the ended implementer run")
			}
			return rowOf(row), err
		}},
		{"TaskPullRequestRows", func(tx pgx.Tx) ([]PullRequest, error) { return records.TaskPullRequestRows(ctx, tx, issue.Key) }},
		{"PullRequestRowOnBranch", func(tx pgx.Tx) ([]PullRequest, error) {
			row, err := records.PullRequestRowOnBranch(ctx, tx, issue.Key, pr.Branch)
			return rowOf(row), err
		}},
		{"PullRequestRowByNumber", func(tx pgx.Tx) ([]PullRequest, error) {
			row, err := records.PullRequestRowByNumber(ctx, tx, strings.ToUpper(pr.Repo), pr.Number)
			return rowOf(row), err
		}},
		{"OpenPullRequestRowsOnBranch", func(tx pgx.Tx) ([]PullRequest, error) {
			return records.OpenPullRequestRowsOnBranch(ctx, tx, strings.ToUpper(pr.Repo), pr.Branch)
		}},
		{"PullRequestRowsOnBranch", func(tx pgx.Tx) ([]PullRequest, error) {
			return records.PullRequestRowsOnBranch(ctx, tx, strings.ToUpper(pr.Repo), pr.Branch)
		}},
	} {
		inTx(t, st, func(tx pgx.Tx) {
			before, err := records.PullRequestOnBranch(ctx, tx, issue.Key, pr.Branch)
			must(t, err)
			listed, err := list.list(tx)
			must(t, err)
			if len(listed) != 1 || listed[0].Issue != issue.Key {
				t.Fatalf("%s lists %+v, want %s's pull request alone", list.read, listed, issue.Key)
			}
			if err := records.PutPullRequest(ctx, tx, listed[0], PullRequestWritePut); err == nil || !strings.Contains(err.Error(), list.read) {
				t.Errorf("PutPullRequest of the record %s made = %v, want it refused naming %s", list.read, err, list.read)
			}
			after, err := records.PullRequestOnBranch(ctx, tx, issue.Key, pr.Branch)
			must(t, err)
			if !reflect.DeepEqual(after.SettledHeads, before.SettledHeads) || !reflect.DeepEqual(after.Run, before.Run) {
				t.Errorf("after the write of the record %s made the memory reads %+v and the run %+v, want %+v and %+v as before",
					list.read, after.SettledHeads, after.Run, before.SettledHeads, before.Run)
			}
		})
	}
	inTx(t, st, func(tx pgx.Tx) {
		if held := settledHeadRows(t, tx, issue.Key); len(held) != 5 {
			t.Errorf("after the refused writes the store holds the remembered heads %v, want the five written", held)
		}
	})
}

// rowOf is the record a read of one row answered as a list of it, none for no row.
func rowOf(pr *PullRequest) []PullRequest {
	if pr == nil {
		return nil
	}
	return []PullRequest{*pr}
}

// A write keeps exactly what the record remembers: an entry it no longer holds is deleted, the
// entries it keeps take their new place, and a record with no head run open leaves no entry of a
// run. A write of the same record again writes no new version of any row.
func TestAWriteDeletesTheSettledHeadsTheRecordNoLongerHolds(t *testing.T) {
	ctx := context.Background()
	st := migratedStore(t)
	records := NewStore()
	issue := issueFixture("LEGION-208")
	pr := fencedPullRequest(issue.Key)
	inTx(t, st, func(tx pgx.Tx) {
		must(t, writeIssue(ctx, tx, records, issue))
		must(t, records.PutPullRequest(ctx, tx, pr, PullRequestWritePut))
	})
	kept := pr
	kept.SettledHeads, kept.Run = pr.SettledHeads[1:], nil
	inTx(t, st, func(tx pgx.Tx) { must(t, records.PutPullRequest(ctx, tx, kept, PullRequestWritePut)) })
	inTx(t, st, func(tx pgx.Tx) {
		held := settledHeadRows(t, tx, issue.Key)
		var heads []string
		for _, row := range held {
			fields := strings.Fields(row)
			heads = append(heads, strings.Join(fields[:3], " "))
		}
		if want := []string{"pull_request 0 h2", "pull_request 1 h3"}; !reflect.DeepEqual(heads, want) {
			t.Errorf("after a write of h2 and h3 with no head run the store holds %v, want %v", held, want)
		}
		got, err := records.PullRequestOnBranch(ctx, tx, issue.Key, pr.Branch)
		must(t, err)
		if !reflect.DeepEqual(got.SettledHeads, kept.SettledHeads) || got.Run != nil {
			t.Errorf("the pull request remembers %+v with the run %+v, want %+v and none", got.SettledHeads, got.Run, kept.SettledHeads)
		}
	})
	versions := func() string {
		var xmins string
		must(t, st.Pool().QueryRow(ctx, `select string_agg(h.head || ':' || h.xmin::text, ' ' order by h.kind, h.position)
			from pull_request_settled_heads h join pull_requests pr on pr.repo = h.repo and pr.number = h.number
			where pr.issue = $1`, issue.Key).Scan(&xmins))
		return xmins
	}
	written := versions()
	inTx(t, st, func(tx pgx.Tx) { must(t, records.PutPullRequest(ctx, tx, kept, PullRequestWritePut)) })
	if again := versions(); again != written {
		t.Errorf("a write of the same record again leaves the row versions %s, want %s as they were", again, written)
	}
}

// Each pull request of an issue, one on each task's branch, remembers its own settled heads: they
// are kept by the issue and the branch, so a whole read by either branch loads that pull request's
// heads alone, and a write of one pull request that drops some of its heads leaves the other's as
// they were.
func TestEachPullRequestOfAnIssueKeepsItsOwnSettledHeads(t *testing.T) {
	ctx := context.Background()
	st := migratedStore(t)
	records := NewStore()
	issue := issueFixture("LEGION-208")
	own := fencedPullRequest(issue.Key)
	task := fencedPullRequest(issue.Key)
	task.Number, task.Branch, task.HeadSHA = 8, "legion/"+issue.Key+".b", "h5"
	task.SettledHeads = []Settlement{settledEntry("h4", 4), settledEntry("h5", 5)}
	task.Run = nil
	inTx(t, st, func(tx pgx.Tx) {
		must(t, writeIssue(ctx, tx, records, issue))
		must(t, records.PutPullRequest(ctx, tx, own, PullRequestWritePut))
		must(t, records.PutPullRequest(ctx, tx, task, PullRequestWritePut))
	})
	remembers := func(what string, want PullRequest) {
		t.Helper()
		inTx(t, st, func(tx pgx.Tx) {
			got, err := records.PullRequestByNumber(ctx, tx, want.Repo, want.Number)
			must(t, err)
			if got == nil || !reflect.DeepEqual(got.SettledHeads, want.SettledHeads) {
				t.Errorf("%s: the pull request on %s reads %+v, want it remembering %+v", what, want.Branch, got, want.SettledHeads)
				return
			}
			if (got.Run == nil) != (want.Run == nil) || (want.Run != nil && !reflect.DeepEqual(got.Run.Settled, want.Run.Settled)) {
				t.Errorf("%s: the pull request on %s reads the head run %+v, want %+v", what, want.Branch, got.Run, want.Run)
			}
		})
	}
	remembers("both written", own)
	remembers("both written", task)
	kept := task
	kept.SettledHeads = task.SettledHeads[1:]
	inTx(t, st, func(tx pgx.Tx) { must(t, records.PutPullRequest(ctx, tx, kept, PullRequestWritePut)) })
	remembers("after the task's pull request dropped h4", kept)
	remembers("after the task's pull request dropped h4", own)
	inTx(t, st, func(tx pgx.Tx) {
		if held := settledHeadRows(t, tx, issue.Key); len(held) != 6 {
			t.Errorf("the store holds the remembered heads %v of %s, want the five of its own branch and h5 of the task's", held, issue.Key)
		}
	})
}
