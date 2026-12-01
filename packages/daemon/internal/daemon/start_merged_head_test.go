package daemon

import (
	"context"
	"net/http"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/githubtest"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
)

// The merged head a next change's start carries comes from one of three places, one per rule of the
// start's caller (the outbox's supervise, startMergedHead and noStartMergedHead). These tests hold
// LEGION-208 at generation 2, a root on acme/widgets, and read the head for a start of its branch.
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
// pull requests pulls names and recording whether its pulls endpoint was read (readPull).
type startMergedRig struct {
	t        *testing.T
	runner   *outbox
	issue    record.Issue
	pulls    map[int]string
	readPull bool
}

func newStartMergedRig(t *testing.T, merge record.Merge) *startMergedRig {
	t.Helper()
	pool := isolatedOutboxPool(t)
	records := record.NewStore()
	rig := &startMergedRig{t: t, pulls: map[int]string{}}
	url := githubtest.Server(t, githubtest.Spec{Handle: func(w http.ResponseWriter, r *http.Request) {
		number, isPull := strings.CutPrefix(r.URL.Path, "/repos/acme/widgets/pulls/")
		switch {
		case r.Method == http.MethodGet && r.URL.Path == "/repos/acme/widgets":
			_, _ = w.Write([]byte(`{"full_name":"acme/widgets","default_branch":"main","node_id":"R_kgDOwidgets"}`))
		case r.Method == http.MethodGet && isPull:
			rig.readPull = true
			head, found := rig.pulls[atoiOrZero(number)]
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
		Project: "LEGION", Tree: "LEGION-208", Title: "Workflow", Phase: phase.Admitted, Generation: 2, Status: "in_progress", Rank: "U", Merge: merge}
	putOutboxIssue(t, pool, records, rig.issue)
	rig.runner = &outbox{log: quietLogger(), pool: pool, dispatchProject: "LEGION",
		records: records, tokens: roleTokens{}, project: "legion", githubAPI: url, now: time.Now}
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

// Rule 2: where the record carries no merged head, the start reads the head GitHub answers for the
// merged pull request the snapshot names (issue.Merge.Number).
func TestANextChangeStartWithNoRecordedHeadReadsItFromGitHub(t *testing.T) {
	t.Parallel()
	r := newStartMergedRig(t, record.Merge{Number: 12})
	r.pulls[12] = startMergedGitHubHead
	head, err := r.runner.startMergedHead(context.Background(), r.issue,
		record.StartAt{Bookmark: startMergedBranch, Base: "main"})
	if err != nil || head != startMergedGitHubHead {
		t.Fatalf("startMergedHead = %q, %v; want GitHub's merged head %s of pull request #12", head, err, startMergedGitHubHead)
	}
	if !r.readPull {
		t.Fatal("startMergedHead read no pull request from GitHub, want it to read #12")
	}
}

// Rule 3: where neither the record nor GitHub gives a merged head, the start reads none, so its
// caller sends no start, and the owning architect is told once per issue generation which head is
// missing, naming the branch and the issue.
func TestANextChangeStartWithNoHeadAnywhereSendsNoStartAndTellsTheArchitect(t *testing.T) {
	t.Parallel()
	r := newStartMergedRig(t, record.Merge{})
	head, err := r.runner.startMergedHead(context.Background(), r.issue,
		record.StartAt{Bookmark: startMergedBranch, Base: "main"})
	if err != nil || head != "" {
		t.Fatalf("startMergedHead = %q, %v; want no head, so the caller sends no start", head, err)
	}
	if r.readPull {
		t.Fatal("startMergedHead read a pull request from GitHub, want no read where the snapshot names none")
	}
	payload := record.SuperviseRequest{Issue: "LEGION-208", Generation: 2, Phase: phase.Implementing}
	for range 2 {
		if err := r.runner.noStartMergedHead(context.Background(), r.issue, payload, startMergedBranch); err != nil {
			t.Fatalf("noStartMergedHead: %v", err)
		}
	}
	told := r.told()
	if len(told) != 1 || told[0][0] != "next-change-workspace" ||
		!strings.Contains(told[0][1], startMergedBranch) || !strings.Contains(told[0][1], "LEGION-208") {
		t.Fatalf("told %v, want one next-change-workspace notice naming the branch and the issue, once per generation", told)
	}
}

// nextChangeWorkspaceNotices is how many next-change-workspace notices the outbox holds for issue.
func nextChangeWorkspaceNotices(t *testing.T, r *adoptionRig, issue string) int {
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
func callerStartRow(t *testing.T, r *adoptionRig, issue string, at *record.StartAt) {
	t.Helper()
	enqueueOutbox(t, r.pool, r.records, mustOutboxRow(t, issue, record.SuperviseRequest{Op: "start", Tree: issue,
		Role: claim.RoleImplementer, Generation: 1, Phase: phase.Implementing, Entry: 1, Task: "implement the next change", StartAt: at},
		time.Now().UTC()))
}

// callerIssue is a root of its own tree in implementing, with the merge snapshot merge, as a next
// change's start is driven against.
func callerIssue(key string, merge record.Merge) record.Issue {
	return record.Issue{Key: key, Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets",
		Project: adoptionProject, Tree: key, Title: "Workflow", Phase: phase.Implementing, Generation: 1,
		Status: "in_progress", Rank: "U", HandedOver: true, Merge: merge}
}

// Rule 3, through the caller: the outbox's supervise runs a next change's start row carrying a
// StartAt with no merged head, for an issue whose merge names no pull request. It sends no start —
// the fake runtime receives no StartAtBranch — and tells the owning architect which head is missing
// in one next-change-workspace notice, once per issue generation for the two role starts.
func TestTheStartCallerWithNoMergedHeadSendsNoStartAndTellsTheArchitect(t *testing.T) {
	t.Parallel()
	const key = "LEGION-2611"
	r := newAdoptionRig(t)
	r.put(callerIssue(key, record.Merge{}))
	r.openTree(key)
	r.admitClaims(r.suspended(key, key, claim.RoleImplementer))
	r.restoreClaims()

	at := &record.StartAt{Bookmark: claim.IssueBranch(key), Base: "main"}
	callerStartRow(t, r, key, at)
	callerStartRow(t, r, key, at)
	r.run()
	r.boot(key, claim.RoleImplementer)

	if starts := r.rt.CallsOf("StartAtBranch"); len(starts) != 0 {
		t.Fatalf("the fake runtime received %d StartAtBranch requests, want none where no merged head is known", len(starts))
	}
	if told := nextChangeWorkspaceNotices(t, r, key); told != 1 {
		t.Fatalf("the outbox holds %d next-change-workspace notices of %s, want one, once for the generation's two starts", told, key)
	}
}

// Rule 1, through the caller: the outbox's supervise runs a next change's start row whose record
// carries a merged head, and the fake runtime receives a StartAtBranch request carrying that head.
func TestTheStartCallerSendsTheMergedHeadToTheRuntime(t *testing.T) {
	t.Parallel()
	const key = "LEGION-2610"
	head := strings.Repeat("d", 40)
	r := newAdoptionRig(t)
	r.put(callerIssue(key, record.Merge{}))
	r.openTree(key)
	r.admitClaims(r.suspended(key, key, claim.RoleImplementer))
	r.restoreClaims()

	callerStartRow(t, r, key, &record.StartAt{Bookmark: claim.IssueBranch(key), Base: "main", MergedHead: head})
	r.run()
	r.boot(key, claim.RoleImplementer)

	starts := r.rt.CallsOf("StartAtBranch")
	if len(starts) != 1 || starts[0].StartAt.MergedHead != head {
		t.Fatalf("the fake runtime received %+v, want one StartAtBranch carrying the record's merged head %s", starts, head)
	}
	if told := nextChangeWorkspaceNotices(t, r, key); told != 0 {
		t.Fatalf("the outbox holds %d next-change-workspace notices of %s, want none where the head is known", told, key)
	}
}
