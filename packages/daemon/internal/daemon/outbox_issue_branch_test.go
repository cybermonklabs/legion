package daemon

import (
	"context"
	"encoding/json"
	"net/http"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/githubtest"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/record/recordtest"
	"github.com/sjawhar/legion/daemon/internal/store"
)

// The commits of a next change's branch: the head of the merge the change starts from, the base's
// head after the squash of that merge, a commit pushed on the branch after the merge, a commit
// that holds the base's head, and the merge commit GitHub made of that merge.
var (
	nextMergedHead = strings.Repeat("1", 40)
	nextBaseHead   = strings.Repeat("2", 40)
	nextLater      = strings.Repeat("3", 40)
	nextHolding    = strings.Repeat("4", 40)
	nextMergeSHA   = strings.Repeat("5", 40)
)

// nextStartMerge is the merge LEGION-208's next change starts from: its pull request #41 of
// acme/widgets, merged at nextMergedHead into main.
var nextStartMerge = record.Merge{Number: 41, Head: nextMergedHead, SHA: nextMergeSHA, Base: "main", Repo: "acme/widgets",
	MergedAt: time.Date(2026, 12, 1, 9, 0, 0, 0, time.UTC)}

// nextBranch is the branch of the next change of LEGION-208.
const nextBranch = "legion/LEGION-208"

// nextBranchGitHub is acme/widgets's REST and GraphQL API as a next change's branch row calls it:
// the repository and its node id, each branch of refs by its exact name, a create that adds a
// branch GitHub does not have and refuses one it has, the GraphQL mutation updateRefs, the one move
// it answers, which writes a ref only where it still points at the update's beforeOid as GitHub's
// reference documents it, and a compare of two commits answered with the status compared names for
// "base...head". pushAfterRead, where set, is a push of another process that lands on the branch
// just after the first read of its ref is answered. Every create and move is recorded; any other
// request, a REST move of a ref among them, fails the test. answer, where set, answers first: a
// request it answers (ok) gets its status and body and nothing else, and is counted in answered.
type nextBranchGitHub struct {
	url           string
	mu            sync.Mutex
	refs          map[string]string
	compared      map[string]string
	pushAfterRead string
	creates       []map[string]string
	moves         []map[string]any
	answer        func(r *http.Request) (status int, body string, ok bool)
	answered      int
}

// nextRepositoryID is acme/widgets's GraphQL node id.
const nextRepositoryID = "R_kgDOwidgets"

func newNextBranchGitHub(t *testing.T, refs, compared map[string]string) *nextBranchGitHub {
	t.Helper()
	g := &nextBranchGitHub{refs: refs, compared: compared}
	g.url = githubtest.Server(t, githubtest.Spec{Handle: func(w http.ResponseWriter, r *http.Request) {
		g.mu.Lock()
		defer g.mu.Unlock()
		if g.answer != nil {
			if status, body, ok := g.answer(r); ok {
				g.answered++
				w.WriteHeader(status)
				_, _ = w.Write([]byte(body))
				return
			}
		}
		read, isRead := strings.CutPrefix(r.URL.Path, "/repos/acme/widgets/git/ref/heads/")
		basehead, isCompare := strings.CutPrefix(r.URL.Path, "/repos/acme/widgets/compare/")
		switch {
		case r.Method == http.MethodGet && r.URL.Path == "/repos/acme/widgets":
			_, _ = w.Write([]byte(`{"full_name":"acme/widgets","default_branch":"main","node_id":"` + nextRepositoryID + `"}`))
		case r.Method == http.MethodGet && isRead:
			commit, found := g.refs[read]
			if !found {
				w.WriteHeader(http.StatusNotFound)
				_, _ = w.Write([]byte(`{"message":"Not Found","status":"404"}`))
				return
			}
			_, _ = w.Write([]byte(`{"ref":"refs/heads/` + read + `","object":{"sha":"` + commit + `","type":"commit"}}`))
			if read == nextBranch && g.pushAfterRead != "" {
				g.refs[read], g.pushAfterRead = g.pushAfterRead, ""
			}
		case r.Method == http.MethodPost && r.URL.Path == "/graphql":
			g.updateRefs(t, w, r)
		case r.Method == http.MethodPost && r.URL.Path == "/repos/acme/widgets/git/refs":
			var body map[string]string
			if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
				t.Errorf("decode the create: %v", err)
			}
			name := strings.TrimPrefix(body["ref"], "refs/heads/")
			if _, exists := g.refs[name]; exists {
				w.WriteHeader(http.StatusUnprocessableEntity)
				_, _ = w.Write([]byte(`{"message":"Reference already exists","status":"422"}`))
				return
			}
			g.creates = append(g.creates, body)
			g.refs[name] = body["sha"]
			w.WriteHeader(http.StatusCreated)
			_, _ = w.Write([]byte(`{}`))
		case r.Method == http.MethodGet && isCompare && g.compared[basehead] != "":
			_, _ = w.Write([]byte(`{"status":"` + g.compared[basehead] + `"}`))
		default:
			githubtest.Unexpected(t, w, r)
		}
	}})
	return g
}

// updateRefs answers GitHub's GraphQL mutation updateRefs over the one ref update the move sends:
// the ref moves only where it still points at beforeOid. Otherwise it changes nothing and answers
// as GitHub answered a stale beforeOid when it was tried on a scratch branch: a 200 with no data
// and one error, with no type and a generic message.
func (g *nextBranchGitHub) updateRefs(t *testing.T, w http.ResponseWriter, r *http.Request) {
	var body struct {
		Query     string         `json:"query"`
		Variables map[string]any `json:"variables"`
	}
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil || !strings.Contains(body.Query, "updateRefs") {
		t.Errorf("a GraphQL request other than updateRefs: %q (%v)", body.Query, err)
		w.WriteHeader(http.StatusBadRequest)
		return
	}
	repository, _ := body.Variables["repositoryId"].(string)
	name, _ := body.Variables["name"].(string)
	before, _ := body.Variables["beforeOid"].(string)
	after, _ := body.Variables["afterOid"].(string)
	branch, isBranch := strings.CutPrefix(name, "refs/heads/")
	if repository != nextRepositoryID || !isBranch || before == "" || after == "" {
		t.Errorf("updateRefs with variables %v, want acme/widgets's node id, a branch ref, beforeOid and afterOid", body.Variables)
	}
	if g.refs[branch] != before {
		_, _ = w.Write([]byte(`{"errors":[{"message":"Something went wrong while executing your query on 2026-11-25T09:17:24Z."}]}`))
		return
	}
	g.refs[branch] = after
	g.moves = append(g.moves, map[string]any{"sha": after, "force": body.Variables["force"], "before": before})
	_, _ = w.Write([]byte(`{"data":{"updateRefs":{"clientMutationId":null}}}`))
}

// writes is every create and every move GitHub answered, and where the branch stands now.
func (g *nextBranchGitHub) writes() (creates []map[string]string, moves []map[string]any, tip string) {
	g.mu.Lock()
	defer g.mu.Unlock()
	return append([]map[string]string(nil), g.creates...), append([]map[string]any(nil), g.moves...), g.refs[nextBranch]
}

// nextBranchRig is an outbox over a fresh database that holds LEGION-208 at generation 2, a root
// on acme/widgets whose recorded default branch is main, with GitHub answered by github.
type nextBranchRig struct {
	t      *testing.T
	pool   *store.Pool
	runner *outbox
	github *nextBranchGitHub
}

// newBranchRig is a nextBranchRig whose record holds issue and, where issue.Merge names one, its
// merge snapshot (record.Issue.Merge), which PutStanding does not write.
func newBranchRig(t *testing.T, issue record.Issue, refs, compared map[string]string) *nextBranchRig {
	t.Helper()
	pool := isolatedOutboxPool(t)
	records := record.NewStore()
	github := newNextBranchGitHub(t, refs, compared)
	if err := store.Transact(context.Background(), pool, func(ctx context.Context, tx pgx.Tx) error {
		if err := recordtest.WriteIssue(ctx, tx, records, issue); err != nil || !issue.Merge.Merged() {
			return err
		}
		_, err := records.PutMergeSnapshot(ctx, tx, issue.Key, issue.Merge)
		return err
	}); err != nil {
		t.Fatalf("record %s: %v", issue.Key, err)
	}
	return &nextBranchRig{t: t, pool: pool, github: github, runner: &outbox{log: quietLogger(), pool: pool, dispatchProject: "LEGION",
		records: records, tokens: roleTokens{}, project: "legion", githubAPI: github.url, now: time.Now, owedDelivered: tellCoreNothing, corePoint: refuseCorePoint, coreNow: time.Now}}
}

// branchRigIssue is LEGION-208 at generation 2, a root on acme/widgets whose recorded default
// branch is main, in a generation that is no next change.
func branchRigIssue() record.Issue {
	return record.Issue{Key: "LEGION-208", Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets",
		Project: "LEGION", Tree: "LEGION-208", Title: "Workflow", Phase: phase.Admitted, Generation: 2, Status: "in_progress", Rank: "U"}
}

// newNextBranchRig is a branch rig whose record holds LEGION-208 as the start of its next change,
// generation 2, leaves it (workflow's StartNextChange): the merge its branch starts from
// (record.Issue.NextChangeStart) and the merge snapshot (record.Issue.Merge) are nextStartMerge,
// the change follows that merge, and no pull request row stands, since the start's clear deleted
// the one that merged.
func newNextBranchRig(t *testing.T, refs, compared map[string]string) *nextBranchRig {
	t.Helper()
	issue := branchRigIssue()
	issue.NextChange, issue.NextChangeStart, issue.Merge = 2, nextStartMerge, nextStartMerge
	issue.NextChangeFollows, issue.NextChangeFollowsRepo = nextStartMerge.Number, nextStartMerge.Repo
	return newBranchRig(t, issue, refs, compared)
}

// newRunBranchRig is a branch rig whose record holds LEGION-208 at generation 2, a generation that
// is no next change, with no merge and no pull request.
func newRunBranchRig(t *testing.T, refs, compared map[string]string) *nextBranchRig {
	t.Helper()
	return newBranchRig(t, branchRigIssue(), refs, compared)
}

// run executes one branch row of generation 2.
func (r *nextBranchRig) run(from *record.BranchFrom) {
	r.t.Helper()
	if err := r.runner.execute(context.Background(), mustOutboxRow(r.t, "LEGION-208", record.IssueBranch{Generation: 2, From: from}, time.Now())); err != nil {
		r.t.Fatalf("execute the branch row: %v", err)
	}
}

// told is the kind and the reason of every notice the rows queued for LEGION-208.
func (r *nextBranchRig) told() [][2]string {
	r.t.Helper()
	rows, err := r.pool.Query(context.Background(), `select payload->>'kind', payload->>'reason' from outbox where issue = $1 and kind = $2 order by id`,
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

// noticeSentences splits a notice or task-note reason into its sentences, each the text between the
// ". " boundaries, with the trailing "." removed.
func noticeSentences(reason string) []string {
	return strings.Split(strings.TrimSuffix(strings.TrimSpace(reason), "."), ". ")
}

// sentencesNaming counts the sentences of reason that name both a and b.
func sentencesNaming(reason, a, b string) int {
	n := 0
	for _, s := range noticeSentences(reason) {
		if strings.Contains(s, a) && strings.Contains(s, b) {
			n++
		}
	}
	return n
}

// mergedFrom is the branch row's start of a next change that starts from a merge of nextMergedHead
// into base.
func mergedFrom(base string) *record.BranchFrom {
	return &record.BranchFrom{Base: base, MergedHead: nextMergedHead}
}

// The branch of a next change that stands at the merged head of the merge the change starts from
// moves to the head of that merge's base, with one forced move made only while the branch still
// points at the merged head, and nobody is told.
func TestABranchAtTheMergedHeadMovesToTheBase(t *testing.T) {
	t.Parallel()
	r := newNextBranchRig(t, map[string]string{"main": nextBaseHead, nextBranch: nextMergedHead}, nil)
	r.run(mergedFrom("main"))
	creates, moves, tip := r.github.writes()
	if len(creates) != 0 || len(moves) != 1 || moves[0]["sha"] != nextBaseHead || moves[0]["before"] != nextMergedHead ||
		moves[0]["force"] != true || tip != nextBaseHead {
		t.Fatalf("creates %v and moves %v, the branch at %s; want one forced move from %s to %s", creates, moves, tip, nextMergedHead, nextBaseHead)
	}
	if told := r.told(); len(told) != 0 {
		t.Fatalf("told %v, want nobody", told)
	}
}

// A next change whose branch GitHub no longer has gets it made at the head of the base its last
// pull request merged into, which need not be the default branch.
func TestAMissingBranchIsMadeAtTheBase(t *testing.T) {
	t.Parallel()
	r := newNextBranchRig(t, map[string]string{"main": nextHolding, "release/v7": nextBaseHead}, nil)
	r.run(mergedFrom("release/v7"))
	creates, moves, tip := r.github.writes()
	if len(creates) != 1 || creates[0]["ref"] != "refs/heads/"+nextBranch || creates[0]["sha"] != nextBaseHead || len(moves) != 0 || tip != nextBaseHead {
		t.Fatalf("creates %v and moves %v, the branch at %s; want one create at %s", creates, moves, tip, nextBaseHead)
	}
}

// A branch that holds commits after the merge, which the merged head does not hold, is someone's
// work: the row leaves it where it stands, writes nothing, and tells the owning architect, naming
// the branch's tip, that the next change's task that starts the working copy at the branch is told
// to merge the base forward.
func TestABranchWithCommitsAfterTheMergeIsLeftAndTold(t *testing.T) {
	t.Parallel()
	r := newNextBranchRig(t, map[string]string{"main": nextBaseHead, nextBranch: nextLater},
		map[string]string{nextBaseHead + "..." + nextLater: "diverged", nextLater + "..." + nextMergedHead: "diverged"})
	r.run(mergedFrom("main"))
	creates, moves, tip := r.github.writes()
	if len(creates) != 0 || len(moves) != 0 || tip != nextLater {
		t.Fatalf("creates %v and moves %v, the branch at %s; want it left at %s", creates, moves, tip, nextLater)
	}
	told := r.told()
	if len(told) != 1 || told[0][0] != "next-change-workspace" || !strings.Contains(told[0][1], nextLater) || !strings.Contains(told[0][1], nextBranch) {
		t.Fatalf("told %v, want one next-change-workspace notice naming %s at %s", told, nextBranch, nextLater)
	}
	sentences := noticeSentences(told[0][1])
	last := sentences[len(sentences)-1]
	if !strings.Contains(last, "main") || !strings.Contains(last, nextBranch) {
		t.Fatalf("the last sentence of the owner's notice = %q, want it to name both main and %s", last, nextBranch)
	}
}

// The issue's own branch goes to the first task to start, which need not be the task that merges:
// after the merge of a plan of several tasks it stands at that task's head, which the task that
// merges joined, so the merged head holds it. It holds nothing the merge left out, so the row moves
// it to the base's head, only while it still points at that head, and nobody is told.
//
// The fault it catches is that branch left at its old head and the owning architect told after
// every such merge (its control: TestABranchWithCommitsAfterTheMergeIsLeftAndTold, a tip the merged
// head does not hold).
func TestABranchAtAHeadTheMergeJoinedMovesToTheBase(t *testing.T) {
	t.Parallel()
	joined := strings.Repeat("5", 40)
	r := newNextBranchRig(t, map[string]string{"main": nextBaseHead, nextBranch: joined},
		map[string]string{nextBaseHead + "..." + joined: "diverged", joined + "..." + nextMergedHead: "ahead"})
	r.run(mergedFrom("main"))
	creates, moves, tip := r.github.writes()
	if len(creates) != 0 || len(moves) != 1 || moves[0]["sha"] != nextBaseHead || moves[0]["before"] != joined ||
		moves[0]["force"] != true || tip != nextBaseHead {
		t.Fatalf("creates %v and moves %v, the branch at %s; want one forced move from %s to %s", creates, moves, tip, joined, nextBaseHead)
	}
	if told := r.told(); len(told) != 0 {
		t.Fatalf("told %v, want nobody", told)
	}
}

// A refusal of the branch's write is cleared by every create that ends with no error — the branch
// made or found already standing ("Reference already exists", since GitHub then holds the branch
// under the issue's name) — and, for a next change's move, by a write GitHub took (Moved, Made)
// alone: a move row that wrote nothing leaves it, whether the branch was left as someone's work
// (Left) or already stood at the base (Stands).
func TestOnlyAWriteGitHubTakesClearsTheBranchRefusal(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name     string
		refs     map[string]string
		compared map[string]string
		// create is a row of a generation that is no next change, which creates the branch
		// rather than move it.
		create bool
		clears bool
	}{
		{name: "left as someone's work", refs: map[string]string{"main": nextBaseHead, nextBranch: nextLater},
			compared: map[string]string{nextBaseHead + "..." + nextLater: "diverged", nextLater + "..." + nextMergedHead: "diverged"}},
		{name: "already at the base", refs: map[string]string{"main": nextBaseHead, nextBranch: nextBaseHead}},
		{name: "a create of a branch GitHub has", refs: map[string]string{"main": nextBaseHead, nextBranch: nextLater}, create: true, clears: true},
		{name: "control: moved", refs: map[string]string{"main": nextBaseHead, nextBranch: nextMergedHead}, clears: true},
		{name: "control: made", refs: map[string]string{"main": nextBaseHead}, clears: true},
		{name: "control: created", refs: map[string]string{"main": nextBaseHead}, create: true, clears: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			newRig := newNextBranchRig
			if tc.create {
				newRig = newRunBranchRig
			}
			r := newRig(t, tc.refs, tc.compared)
			refusal := record.BranchRefusal{Issue: "LEGION-208", Generation: 2, Row: 9, Write: record.BranchWriteMove,
				Kind: "graphql-forbidden", Reason: "the App cannot use GitHub's GraphQL API", RefusedAt: time.Now().UTC()}
			from := mergedFrom("main")
			if tc.create {
				from, refusal.Write, refusal.Kind, refusal.Reason = nil, record.BranchWriteCreate, "forbidden", "the App cannot create a branch"
			}
			if err := store.Transact(context.Background(), r.pool, func(ctx context.Context, tx pgx.Tx) error {
				_, err := r.runner.records.RefuseBranch(ctx, tx, refusal)
				return err
			}); err != nil {
				t.Fatalf("record the earlier refusal: %v", err)
			}
			r.run(from)
			var left int
			if err := r.pool.QueryRow(context.Background(), `select count(*) from branch_refusals where issue = $1`, "LEGION-208").Scan(&left); err != nil {
				t.Fatalf("count the refusals: %v", err)
			}
			if want := map[bool]int{true: 0, false: 1}[tc.clears]; left != want {
				t.Fatalf("refusals of LEGION-208 after the row = %d, want %d", left, want)
			}
		})
	}
}

// A push that lands on the branch between the row's read of its tip and its move is someone's work,
// as a commit after the merge is: the move is made only while the branch still points at the merged
// head, so the push stays on the branch, and the owning architect is told, naming the pushed tip,
// that the next change's task that starts the working copy at the branch is told to merge the base
// forward.
func TestAPushBetweenTheReadAndTheMoveStaysOnTheBranch(t *testing.T) {
	t.Parallel()
	r := newNextBranchRig(t, map[string]string{"main": nextBaseHead, nextBranch: nextMergedHead},
		map[string]string{nextBaseHead + "..." + nextLater: "diverged"})
	r.github.pushAfterRead = nextLater
	r.run(mergedFrom("main"))
	if _, moves, tip := r.github.writes(); tip != nextLater {
		t.Fatalf("moves %v, the branch at %s; want the push %s kept on the branch", moves, tip, nextLater)
	}
	told := r.told()
	if len(told) != 1 || told[0][0] != "next-change-workspace" || !strings.Contains(told[0][1], nextLater) {
		t.Fatalf("told %v, want one next-change-workspace notice naming the pushed tip %s", told, nextLater)
	}
}

// A base GitHub no longer has is replaced by the issue's recorded default branch, and the branch
// moves to that branch's head.
func TestAGoneBaseFallsBackToTheDefaultBranch(t *testing.T) {
	t.Parallel()
	r := newNextBranchRig(t, map[string]string{"main": nextBaseHead, nextBranch: nextMergedHead}, nil)
	r.run(mergedFrom("release/v7"))
	if _, moves, tip := r.github.writes(); len(moves) != 1 || tip != nextBaseHead {
		t.Fatalf("moves %v, the branch at %s; want one move to main's head %s", moves, tip, nextBaseHead)
	}
}

// A row of a generation that is no next change carries no start, and creates the branch at the
// default branch, as every branch row did before, or leaves the one GitHub has.
func TestARowWithNoFromCreatesAsToday(t *testing.T) {
	t.Parallel()
	r := newRunBranchRig(t, map[string]string{"main": nextBaseHead}, nil)
	r.run(nil)
	creates, moves, _ := r.github.writes()
	if len(creates) != 1 || creates[0]["sha"] != nextBaseHead || len(moves) != 0 {
		t.Fatalf("creates %v and moves %v; want one create at the default branch and no move", creates, moves)
	}
	r.run(nil)
	if creates, moves, _ := r.github.writes(); len(creates) != 1 || len(moves) != 0 {
		t.Fatalf("creates %v and moves %v after a second row; want the branch GitHub has left as it is", creates, moves)
	}
}

// A branch row of a generation that is no next change, run while the record holds the issue's own
// merge (record.IssueMerged), calls GitHub for nothing and makes no branch: the merged pull
// request's branch is no branch any role pushes to. A pull request merged into another issue's
// branch is no merge of the issue, an open one is work still on its way, a next change is new work
// on the branch after the merge, and a pull request merged on another repository than the issue's,
// as a correction of the issue's repository leaves one, is no merge on the repository the row
// writes the branch in, so each of their rows creates the branch at the default branch as before.
func TestARowOfARunWhoseOwnMergeIsRecordedMakesNoBranch(t *testing.T) {
	t.Parallel()
	at := time.Date(2026, 12, 10, 9, 0, 0, 0, time.UTC)
	pullRequest := func(state record.PullRequestState, base string) record.PullRequest {
		pr := record.PullRequest{Issue: "LEGION-208", Repo: "acme/widgets", Number: 42, Branch: nextBranch, Base: base, HeadSHA: nextLater,
			HeadUpdatedAt: at, State: state, Failing: []string{}}
		if state == record.PullRequestMerged {
			pr.MergeSHA, pr.MergedAt = strings.Repeat("6", 40), at
		}
		return pr
	}
	intoIssueBranch := pullRequest(record.PullRequestMerged, "legion/LEGION-300")
	intoIssueBranch.MergedIntoIssueBase = true
	inAnotherRepository := pullRequest(record.PullRequestMerged, "main")
	inAnotherRepository.Repo = "acme/gadgets"
	for _, tc := range []struct {
		name string
		// nextChange is a row of the next change of newNextBranchRig, else of a generation that
		// is no next change (newRunBranchRig).
		nextChange bool
		pr         record.PullRequest
		creates    bool
	}{
		{name: "own merge recorded", pr: pullRequest(record.PullRequestMerged, "main")},
		{name: "control: merged into another issue's branch", pr: intoIssueBranch, creates: true},
		{name: "control: open", pr: pullRequest(record.PullRequestOpen, "main"), creates: true},
		{name: "control: a next change", nextChange: true, pr: pullRequest(record.PullRequestMerged, "main"), creates: true},
		{name: "control: merged on another repository than the issue's", pr: inAnotherRepository, creates: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			newRig := newRunBranchRig
			if tc.nextChange {
				newRig = newNextBranchRig
			}
			r := newRig(t, map[string]string{"main": nextBaseHead}, nil)
			if err := store.Transact(context.Background(), r.pool, func(ctx context.Context, tx pgx.Tx) error {
				return r.runner.records.PutPullRequest(ctx, tx, tc.pr, record.PullRequestWritePut)
			}); err != nil {
				t.Fatalf("record pull request #%d of LEGION-208: %v", tc.pr.Number, err)
			}
			requests := 0
			r.github.answer = func(*http.Request) (int, string, bool) {
				requests++
				return 0, "", false
			}
			r.run(nil)
			creates, moves, tip := r.github.writes()
			r.github.mu.Lock()
			asked := requests
			r.github.mu.Unlock()
			if !tc.creates {
				if asked != 0 || len(creates) != 0 || len(moves) != 0 || tip != "" {
					t.Fatalf("%d requests to GitHub, creates %v and moves %v, the branch at %q; want no request and no branch", asked, creates, moves, tip)
				}
				return
			}
			if len(creates) != 1 || creates[0]["ref"] != "refs/heads/"+nextBranch || creates[0]["sha"] != nextBaseHead || len(moves) != 0 || tip != nextBaseHead {
				t.Fatalf("creates %v and moves %v, the branch at %s; want one create at the default branch's head %s", creates, moves, tip, nextBaseHead)
			}
		})
	}
}

// A second branch row of the same next change finds the branch already at the base's head, or at
// a commit that holds it, and leaves it as it stands: nothing is written and nobody is told. A
// second row after the first left the branch as someone's work writes nothing either, and the
// owning architect, whom the first row told, is not told again.
func TestASecondRowOfTheGenerationChangesNothing(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name     string
		tip      string
		compared map[string]string
	}{
		{name: "at the base's head", tip: nextBaseHead},
		{name: "holding the base's head", tip: nextHolding, compared: map[string]string{nextBaseHead + "..." + nextHolding: "ahead"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			r := newNextBranchRig(t, map[string]string{"main": nextBaseHead, nextBranch: tc.tip}, tc.compared)
			r.run(mergedFrom("main"))
			if creates, moves, tip := r.github.writes(); len(creates) != 0 || len(moves) != 0 || tip != tc.tip {
				t.Fatalf("creates %v and moves %v, the branch at %s; want it left at %s", creates, moves, tip, tc.tip)
			}
			if told := r.told(); len(told) != 0 {
				t.Fatalf("told %v, want nobody", told)
			}
		})
	}

	t.Run("a row after the first moved it", func(t *testing.T) {
		t.Parallel()
		r := newNextBranchRig(t, map[string]string{"main": nextBaseHead, nextBranch: nextMergedHead}, nil)
		r.run(mergedFrom("main"))
		r.run(mergedFrom("main"))
		if _, moves, tip := r.github.writes(); len(moves) != 1 || tip != nextBaseHead {
			t.Fatalf("moves %v, the branch at %s; want the first row's one move to %s", moves, tip, nextBaseHead)
		}
		if told := r.told(); len(told) != 0 {
			t.Fatalf("told %v, want nobody", told)
		}
	})

	t.Run("a row after the first left it", func(t *testing.T) {
		t.Parallel()
		r := newNextBranchRig(t, map[string]string{"main": nextBaseHead, nextBranch: nextLater},
			map[string]string{nextBaseHead + "..." + nextLater: "diverged", nextLater + "..." + nextMergedHead: "diverged"})
		r.run(mergedFrom("main"))
		r.run(mergedFrom("main"))
		if creates, moves, tip := r.github.writes(); len(creates) != 0 || len(moves) != 0 || tip != nextLater {
			t.Fatalf("creates %v and moves %v, the branch at %s; want it left at %s", creates, moves, tip, nextLater)
		}
		if told := r.told(); len(told) != 1 || told[0][0] != "next-change-workspace" || !strings.Contains(told[0][1], nextLater) {
			t.Fatalf("told %v, want the first row's one next-change-workspace notice naming %s", told, nextLater)
		}
	})
}
