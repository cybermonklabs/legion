package daemon

import (
	"context"
	"errors"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/githubtest"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/wait"
)

// The merged head a next change's start carries comes from one of three places, one per rule of the
// start's caller (the outbox's supervise and startMergedHead), and where none of them gives one the
// start waits (noStartMergedHead, mergedHeadWait). These tests hold LEGION-208 at generation 2, a
// root on acme/widgets, and read the head for a start of its branch.
const startMergedBranch = "legion/LEGION-208"

// startMergedRecordHead is the head the record's StartAt carries, startMergedGitHubHead the head
// GitHub answers for the merged pull request, and startMergedSnapshotHead the head the merge
// snapshot names; each is distinct so a test can tell which place a head came from.
var (
	startMergedRecordHead   = strings.Repeat("a", 40)
	startMergedGitHubHead   = strings.Repeat("b", 40)
	startMergedSnapshotHead = strings.Repeat("c", 40)
)

// startMergedRig is an outbox over a fresh database holding LEGION-208, with GitHub answering the
// pull requests pulls names in acme/widgets, the issue's own repository, and deployPulls names in
// acme/deploy, a repository the issue links a pull request of, and recording whether its pulls
// endpoint was read (readPull) and each path of it that was read (pullPaths).
type startMergedRig struct {
	t           *testing.T
	runner      *outbox
	issue       record.Issue
	pulls       map[int]string
	deployPulls map[int]string
	readPull    bool
	pullPaths   []string
}

func newStartMergedRig(t *testing.T, merge record.Merge) *startMergedRig {
	t.Helper()
	pool := isolatedOutboxPool(t)
	records := record.NewStore()
	rig := &startMergedRig{t: t, pulls: map[int]string{}, deployPulls: map[int]string{}}
	url := githubtest.Server(t, githubtest.Spec{Handle: func(w http.ResponseWriter, r *http.Request) {
		pulls := rig.pulls
		number, isPull := strings.CutPrefix(r.URL.Path, "/repos/acme/widgets/pulls/")
		if deployNumber, isDeployPull := strings.CutPrefix(r.URL.Path, "/repos/acme/deploy/pulls/"); isDeployPull {
			pulls, number, isPull = rig.deployPulls, deployNumber, true
		}
		switch {
		case r.Method == http.MethodGet && r.URL.Path == "/repos/acme/widgets":
			_, _ = w.Write([]byte(`{"full_name":"acme/widgets","default_branch":"main","node_id":"R_kgDOwidgets"}`))
		case r.Method == http.MethodGet && isPull:
			rig.readPull = true
			rig.pullPaths = append(rig.pullPaths, r.URL.Path)
			head, found := pulls[atoiOrZero(number)]
			if !found {
				w.WriteHeader(http.StatusNotFound)
				_, _ = w.Write([]byte(`{"message":"Not Found","status":"404"}`))
				return
			}
			_, _ = w.Write([]byte(`{"number":` + number + `,"head":{"sha":"` + head + `"}}`))
		default:
			githubtest.Unexpected(t, w, r)
		}
	}})
	rig.issue = record.Issue{Key: "LEGION-208", Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets",
		Project: "LEGION", Tree: "LEGION-208", Title: "Workflow", Phase: phase.Admitted, Generation: 2, Status: "in_progress", Rank: "U", Merge: merge,
		NextChangeStart: record.Merge{Number: merge.Number, Base: merge.Base, Head: merge.Head}}
	putOutboxIssue(t, pool, records, rig.issue)
	if merge.Merged() {
		if err := store.Transact(context.Background(), pool, func(ctx context.Context, tx pgx.Tx) error {
			_, err := records.PutMergeSnapshot(ctx, tx, rig.issue.Key, merge)
			return err
		}); err != nil {
			t.Fatalf("seed the merge snapshot of %s: %v", rig.issue.Key, err)
		}
	}
	rig.runner = &outbox{log: quietLogger(), pool: pool, dispatchProject: "LEGION",
		records: records, tokens: roleTokens{}, project: "legion", githubAPI: url, now: time.Now, owedDelivered: tellCoreNothing, corePoint: refuseCorePoint, coreNow: time.Now}
	return rig
}

func atoiOrZero(s string) int {
	n, _ := strconv.Atoi(s)
	return n
}

// told is the kind and the reason of every notice the runner queued for LEGION-208.
func (r *startMergedRig) told() [][2]string {
	r.t.Helper()
	rows, err := r.runner.pool.Query(context.Background(), `select payload->>'kind', payload->>'reason' from outbox where issue = $1 and kind = $2 order by id`,
		"LEGION-208", string(record.OutboxKindNotice))
	if err != nil {
		r.t.Fatalf("read the notices: %v", err)
	}
	defer rows.Close()
	var notices [][2]string
	for rows.Next() {
		var notice [2]string
		if err := rows.Scan(&notice[0], &notice[1]); err != nil {
			r.t.Fatalf("read a notice: %v", err)
		}
		notices = append(notices, notice)
	}
	return notices
}

// Rule 1: the start takes the merged head the record's StartAt carries, the head the writer wrote
// from the issue's merge where the start was written (workflow's nextChangeStartAt), and reads
// GitHub for nothing. The record's head differs from the snapshot's and from GitHub's, so the
// test can tell it is the record's that was taken.
func TestANextChangeStartTakesTheMergedHeadFromItsRecord(t *testing.T) {
	t.Parallel()
	r := newStartMergedRig(t, record.Merge{Number: 12, Head: startMergedSnapshotHead})
	r.pulls[12] = startMergedGitHubHead
	head, err := r.runner.startMergedHead(context.Background(), r.issue,
		record.StartAt{Bookmark: startMergedBranch, Base: "main", MergedHead: startMergedRecordHead})
	if err != nil || head != startMergedRecordHead {
		t.Fatalf("startMergedHead = %q, %v; want the record's head %s", head, err, startMergedRecordHead)
	}
	if r.readPull {
		t.Fatal("startMergedHead read a pull request from GitHub, want it to take the record's head without a read")
	}
}

// Rule 2: where the start's record carries no merged head, the start takes the head of the merge
// its branch starts from as the issue names it at this attempt (record.Issue.NextChangeStart.Head),
// and reads GitHub for nothing. GitHub answers a head of its own for the pull request, so the test
// can tell it is the record's that was taken.
func TestANextChangeStartWithNoHeadOnItsRowTakesTheStartMergesHead(t *testing.T) {
	t.Parallel()
	r := newStartMergedRig(t, record.Merge{Number: 12, Head: startMergedSnapshotHead})
	r.pulls[12] = startMergedGitHubHead
	head, err := r.runner.startMergedHead(context.Background(), r.issue,
		record.StartAt{Bookmark: startMergedBranch, Base: "main"})
	if err != nil || head != startMergedSnapshotHead {
		t.Fatalf("startMergedHead = %q, %v; want the start merge's head %s", head, err, startMergedSnapshotHead)
	}
	if r.readPull {
		t.Fatal("startMergedHead read a pull request from GitHub, want it to take the start merge's head without a read")
	}
}

// Rule 3: where neither the start's record nor the merge snapshot carries a merged head, the start
// reads the head GitHub answers for the merged pull request the snapshot names
// (issue.NextChangeStart.Number) and writes it onto that start merge
// (record.Store.FillNextChangeStartHead), so the record names that head from then on and a later
// start of the same change reads GitHub no more. It reads that pull request in the issue's own
// repository, where the branch stands, whatever repository the merge snapshot names: with the
// snapshot a linked merge of acme/deploy#7 and the start merge the issue's own #7, it reads
// acme/widgets's #7, and not acme/deploy's, another repository's pull request.
func TestANextChangeStartWithNoRecordedHeadReadsItFromGitHub(t *testing.T) {
	t.Parallel()
	r := newStartMergedRig(t, record.Merge{Number: 12})
	r.pulls[12] = startMergedGitHubHead
	at := record.StartAt{Bookmark: startMergedBranch, Base: "main"}
	head, err := r.runner.startMergedHead(context.Background(), r.issue, at)
	if err != nil || head != startMergedGitHubHead {
		t.Fatalf("startMergedHead = %q, %v; want GitHub's merged head %s of pull request #12", head, err, startMergedGitHubHead)
	}
	if !r.readPull {
		t.Fatal("startMergedHead read no pull request from GitHub, want it to read #12")
	}
	recorded := storedIssueOf(t, context.Background(), r.runner.pool, r.runner.records, r.issue.Key)
	if recorded.NextChangeStart.Head != startMergedGitHubHead {
		t.Fatalf("recorded NextChangeStart.Head = %q, want GitHub's merged head %s written onto the start merge", recorded.NextChangeStart.Head, startMergedGitHubHead)
	}
	r.readPull = false
	head, err = r.runner.startMergedHead(context.Background(), *recorded, at)
	if err != nil || head != startMergedGitHubHead {
		t.Fatalf("second startMergedHead = %q, %v; want recorded head %s", head, err, startMergedGitHubHead)
	}
	if r.readPull {
		t.Fatal("second startMergedHead read GitHub again, want it to take the head written onto the start merge")
	}

	t.Run("a snapshot of a linked merge of another repository", func(t *testing.T) {
		t.Parallel()
		r := newStartMergedRig(t, record.Merge{Number: 7, Repo: "acme/deploy"})
		r.pulls[7] = startMergedGitHubHead
		r.deployPulls[7] = startMergedSnapshotHead
		head, err := r.runner.startMergedHead(context.Background(), r.issue, at)
		if err != nil || head != startMergedGitHubHead {
			t.Fatalf("startMergedHead = %q, %v; want GitHub's merged head %s of acme/widgets#7", head, err, startMergedGitHubHead)
		}
		if want := []string{"/repos/acme/widgets/pulls/7"}; !slices.Equal(r.pullPaths, want) {
			t.Fatalf("startMergedHead read the pull requests %v from GitHub, want %v: the branch starts from the issue's own #7", r.pullPaths, want)
		}
	})
}

// Where no place gives a merged head, the start reads none, so its caller's start waits: the owning
// architect is told once per issue generation which head is missing, naming the branch and the
// issue and saying that the start waits, and the wait is a routine one (mergedHeadWait) that names
// the branch and what it waits for.
func TestANextChangeStartWithNoHeadAnywhereWaitsAndTellsTheArchitectOnce(t *testing.T) {
	t.Parallel()
	r := newStartMergedRig(t, record.Merge{})
	head, err := r.runner.startMergedHead(context.Background(), r.issue,
		record.StartAt{Bookmark: startMergedBranch, Base: "main"})
	if err != nil || head != "" {
		t.Fatalf("startMergedHead = %q, %v; want no head, so the caller's start waits", head, err)
	}
	if r.readPull {
		t.Fatal("startMergedHead read a pull request from GitHub, want no read where the snapshot names none")
	}
	payload := record.SuperviseRequest{Issue: "LEGION-208", Generation: 2, Phase: phase.Implementing, Role: claim.RoleImplementer}
	for range 2 {
		if err := r.runner.noStartMergedHead(context.Background(), r.issue, payload, startMergedBranch); err != nil {
			t.Fatalf("noStartMergedHead: %v", err)
		}
	}
	told := r.told()
	if len(told) != 1 || told[0][0] != "next-change-workspace" ||
		!strings.Contains(told[0][1], startMergedBranch) || !strings.Contains(told[0][1], "LEGION-208") ||
		!strings.Contains(told[0][1], "start waits") {
		t.Fatalf("told %v, want one next-change-workspace notice naming the branch and the issue and saying the start waits, once per generation", told)
	}
	held := mergedHeadWait(r.issue, payload, startMergedBranch)
	if !errors.Is(held, wait.ErrWaiting) || !routineWait(held) ||
		!strings.Contains(held.Error(), startMergedBranch) || !strings.Contains(held.Error(), "head") {
		t.Fatalf("mergedHeadWait = %v, want a routine wait naming %s and the head it waits for", held, startMergedBranch)
	}
}

// nextChangeWorkspaceNotices is how many next-change-workspace notices the outbox holds for issue.
func nextChangeWorkspaceNotices(t *testing.T, r *builderRig, issue string) int {
	t.Helper()
	var count int
	if err := r.pool.QueryRow(r.ctx, `select count(*) from outbox where issue = $1 and kind = $2 and payload->>'kind' = $3`,
		issue, string(record.OutboxKindNotice), "next-change-workspace").Scan(&count); err != nil {
		t.Fatalf("count the next-change-workspace notices of %s: %v", issue, err)
	}
	return count
}

// callerStartRow enqueues a next change's supervise start row for issue's implementer, carrying
// StartAt at, as the outbox's supervise reads one (record.SuperviseRequest.StartAt).
func callerStartRow(t *testing.T, r *builderRig, issue string, at *record.StartAt) {
	t.Helper()
	enqueueOutbox(t, r.pool, r.records, mustOutboxRow(t, issue, record.SuperviseRequest{Op: "start", Tree: issue,
		Role: claim.RoleImplementer, Generation: 1, Phase: phase.Implementing, Entry: 1, Task: "implement the next change", StartAt: at},
		time.Now().UTC()))
}

// callerIssue is a root of its own tree in implementing, with the merge snapshot merge, as a next
// change's start is driven against.
func callerIssue(key string, merge record.Merge) record.Issue {
	return record.Issue{Key: key, Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets",
		Project: builderProject, Tree: key, Title: "Workflow", Phase: phase.Implementing, Generation: 1,
		Status: "in_progress", Rank: "U", HandedOver: true, Merge: merge, NextChangeStart: record.Merge{Number: merge.Number, Base: merge.Base, Head: merge.Head}}
}

// callerAttempt is one attempt of issue's one start row as the supervise lane makes it: the row is
// leased, run and settled (the outbox's settle), so a wait is kept and retried on its backoff and
// anything else finishes the row, and every send a machine started is waited for. It returns the
// run's own answer and the row as the attempt read it.
func callerAttempt(t *testing.T, r *builderRig, issue string) (record.OutboxRow, error) {
	t.Helper()
	var row record.OutboxRow
	if err := r.pool.QueryRow(r.ctx, `select id, kind, issue, payload, attempts, created_at from outbox
		where issue = $1 and kind = 'supervise' and payload->>'op' = 'start'`, issue).
		Scan(&row.ID, &row.Kind, &row.Issue, &row.Payload, &row.Attempts, &row.CreatedAt); err != nil {
		t.Fatalf("read the start row of %s: %v", issue, err)
	}
	row.LeaseToken = leaseOutboxRow(t, r.pool, row.ID)
	err := r.runner.execute(r.ctx, row)
	r.runner.settle(r.ctx, row, err)
	r.settle()
	return row, err
}

// The caller holds a next change's start where it knows no merged head: the outbox's supervise
// runs the implementer's start row carrying a StartAt with no merged head, for an issue whose
// record names no merge its branch starts from, so neither the record nor GitHub gives one. Such a
// row is one an earlier release queued: this release writes no StartAt for a change whose run
// merged nothing in the issue's own repository (workflow's nextChangeStartAt). The start waits: its
// run answers a routine wait that names what it waits for, the fake runtime is asked for no
// resume and no spawn, the claim stays suspended holding no task and its agent
// is sent nothing, the row stays in the outbox one attempt on with the wait as its last error,
// and the owning architect is told in one next-change-workspace notice, which a second attempt
// does not repeat. Then the merge the change starts from is recorded on the issue with its final
// head (issues.next_change_start_number and _head, as record.Store.FillNextChangeStartHead writes
// a head), and the next attempt of the same row starts the role: its run finishes the row, the
// claim is resumed, and the task its agent is sent once ready names that head (sentTask).
func TestTheStartCallerWithNoMergedHeadHoldsTheStartUntilTheRecordNamesOne(t *testing.T) {
	t.Parallel()
	const key = "LEGION-2611"
	head := strings.Repeat("e", 40)
	r := newBuilderRig(t)
	r.put(callerIssue(key, record.Merge{}))
	r.openTree(key)
	r.admitClaims(r.suspended(key, key, claim.RoleImplementer))
	r.restoreClaims()
	branch := claim.IssueBranch(key)
	callerStartRow(t, r, key, &record.StartAt{Bookmark: branch, Base: "main"})

	for attempt := 1; attempt <= 2; attempt++ {
		row, err := callerAttempt(t, r, key)
		if !errors.Is(err, wait.ErrWaiting) || !routineWait(err) || !strings.Contains(err.Error(), branch) ||
			!strings.Contains(err.Error(), "waits for the head") {
			t.Fatalf("attempt %d of the start = %v, want a routine wait for the head of the merge the branch of %s's next change starts from", attempt, err, key)
		}
		for _, method := range []string{"Resume", "Spawn"} {
			if calls := r.rt.CallsOf(method); len(calls) != 0 {
				t.Fatalf("after attempt %d the fake runtime received %d %s calls, want none while the start waits for a merged head",
					attempt, len(calls), method)
			}
		}
		if held := r.claimOf(key, claim.RoleImplementer); held.State != supervise.StateSuspended {
			t.Fatalf("after attempt %d the implementer's claim is %s, want it still suspended: no role starts while the start waits", attempt, held.State)
		}
		r.wantNothingSent(key, claim.RoleImplementer)
		var attempts int
		var lastError string
		if err := r.pool.QueryRow(r.ctx, `select attempts, last_error from outbox where id = $1`, row.ID).Scan(&attempts, &lastError); err != nil {
			t.Fatalf("after attempt %d the start row %d is not in the outbox (%v), want it kept for its next attempt", attempt, row.ID, err)
		}
		if attempts != attempt || !strings.Contains(lastError, "waits for the head") {
			t.Fatalf("after attempt %d the start row holds %d attempts and the last error %q, want %d and the wait for the merged head",
				attempt, attempts, lastError, attempt)
		}
		if told := nextChangeWorkspaceNotices(t, r, key); told != 1 {
			t.Fatalf("after attempt %d the outbox holds %d next-change-workspace notices of %s, want one, once for the generation", attempt, told, key)
		}
	}

	if err := store.Transact(r.ctx, r.pool, func(ctx context.Context, tx pgx.Tx) error {
		if _, err := r.records.PutMergeSnapshot(ctx, tx, key, record.Merge{Number: 41, Head: head, Base: "main", Repo: "acme/widgets"}); err != nil {
			return err
		}
		_, err := tx.Exec(ctx, `update issues set next_change_start_number = 41, next_change_start_base = 'main', next_change_start_head = $2 where key = $1`, key, head)
		return err
	}); err != nil {
		t.Fatalf("record the merge of %s: %v", key, err)
	}
	row, err := callerAttempt(t, r, key)
	if err != nil {
		t.Fatalf("the attempt after the merge was recorded = %v, want the start to run", err)
	}
	var left int
	if err := r.pool.QueryRow(r.ctx, `select count(*) from outbox where id = $1`, row.ID).Scan(&left); err != nil || left != 0 {
		t.Fatalf("the start row %d after its run is in the outbox %d times (%v), want it finished", row.ID, left, err)
	}
	r.boot(key, claim.RoleImplementer)

	if sent := sentTask(t, r, key); !strings.Contains(sent, branch) || !strings.Contains(sent, head) {
		t.Fatalf("the implementer was sent %q, want its task to start the working copy at %s with the recorded merged head %s", sent, branch, head)
	}
	if told := nextChangeWorkspaceNotices(t, r, key); told != 1 {
		t.Fatalf("the outbox holds %d next-change-workspace notices of %s after the start ran, want the one of its wait", told, key)
	}
}

// Rule 1, through the caller: the outbox's supervise runs a next change's start row whose record
// carries a merged head, and the task its agent is sent names that head.
func TestTheStartCallerHandsTheMergedHeadToTheTask(t *testing.T) {
	t.Parallel()
	const key = "LEGION-2610"
	head := strings.Repeat("d", 40)
	r := newBuilderRig(t)
	r.put(callerIssue(key, record.Merge{}))
	r.openTree(key)
	r.admitClaims(r.suspended(key, key, claim.RoleImplementer))
	r.restoreClaims()

	callerStartRow(t, r, key, &record.StartAt{Bookmark: claim.IssueBranch(key), Base: "main", MergedHead: head})
	r.run()
	r.boot(key, claim.RoleImplementer)

	if sent := sentTask(t, r, key); !strings.Contains(sent, head) {
		t.Fatalf("the implementer was sent %q, want its task to name the record's merged head %s", sent, head)
	}
	if told := nextChangeWorkspaceNotices(t, r, key); told != 0 {
		t.Fatalf("the outbox holds %d next-change-workspace notices of %s, want none where the head is known", told, key)
	}
}

// sentTask reads the implementer's one delivered task, including the working-copy command.
func sentTask(t *testing.T, r *builderRig, key string) string {
	t.Helper()
	conn, ok := r.workers[r.token(key, claim.RoleImplementer)]
	if !ok {
		t.Fatalf("the implementer of %s has no connection", key)
	}
	prompts := conn.Prompts()
	if len(prompts) != 1 {
		t.Fatalf("the implementer of %s was sent %+v, want its task once", key, prompts)
	}
	return prompts[0].Message
}

func TestTheStartCallerWaitsWhenGitHubCannotReadTheRecordedBase(t *testing.T) {
	t.Parallel()
	const key, base = "LEGION-2612", "release/v7"
	r := newBuilderRig(t)
	r.runner.githubAPI = githubtest.Server(t, githubtest.Spec{Handle: func(w http.ResponseWriter, req *http.Request) {
		if req.Method != http.MethodGet || req.URL.Path != "/repos/acme/widgets/git/ref/heads/"+base {
			githubtest.Unexpected(t, w, req)
			return
		}
		http.Error(w, "base lookup unavailable", http.StatusBadGateway)
	}})
	r.put(callerIssue(key, record.Merge{Number: 12, Base: base, Head: startMergedRecordHead}))
	r.openTree(key)
	r.admitClaims(r.suspended(key, key, claim.RoleImplementer))
	r.restoreClaims()
	callerStartRow(t, r, key, &record.StartAt{Bookmark: claim.IssueBranch(key), Base: base, MergedHead: startMergedRecordHead})

	if _, err := callerAttempt(t, r, key); err == nil || !strings.Contains(err.Error(), "base lookup unavailable") {
		t.Fatalf("start with an unreadable base = %v, want the GitHub read error", err)
	}
	for _, method := range []string{"Resume", "Spawn"} {
		if calls := r.rt.CallsOf(method); len(calls) != 0 {
			t.Fatalf("%s calls = %v, want none before reading the base", method, calls)
		}
	}
	r.wantNothingSent(key, claim.RoleImplementer)
}

func TestTheStartCallerSendsTheDefaultBaseOnlyWhenTheRecordedBaseIsGone(t *testing.T) {
	t.Parallel()
	const key, base = "LEGION-2613", "release/v7"
	for _, tc := range []struct {
		name string
		want string
	}{
		{name: "deleted base", want: "main"},
		{name: "live base", want: base},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := newBuilderRig(t)
			r.runner.githubAPI = githubtest.Server(t, githubtest.Spec{Handle: func(w http.ResponseWriter, req *http.Request) {
				ref, ok := strings.CutPrefix(req.URL.Path, "/repos/acme/widgets/git/ref/heads/")
				if req.Method != http.MethodGet || !ok || (ref != base && ref != "main") {
					githubtest.Unexpected(t, w, req)
					return
				}
				if ref == base && tc.want == "main" {
					w.WriteHeader(http.StatusNotFound)
					_, _ = w.Write([]byte(`{"message":"Not Found","status":"404"}`))
					return
				}
				_, _ = w.Write([]byte(`{"ref":"refs/heads/` + ref + `","object":{"sha":"` + startMergedGitHubHead + `","type":"commit"}}`))
			}})
			r.put(callerIssue(key, record.Merge{Number: 12, Base: base, Head: startMergedRecordHead}))
			r.openTree(key)
			r.admitClaims(r.suspended(key, key, claim.RoleImplementer))
			r.restoreClaims()
			branch := claim.IssueBranch(key)
			callerStartRow(t, r, key, &record.StartAt{Bookmark: branch, Base: base, MergedHead: startMergedRecordHead})

			r.run()
			r.boot(key, claim.RoleImplementer)
			want := "`legion working-copy --branch " + branch + " --base " + tc.want + " --merged-head " + startMergedRecordHead + "`"
			if sent := sentTask(t, r, key); !strings.Contains(sent, want) {
				t.Fatalf("the implementer was sent %q, want its task to name %s", sent, want)
			}
		})
	}
}
