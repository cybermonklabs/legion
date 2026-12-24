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

var (
	nextMergedHead = strings.Repeat("1", 40)
	nextBaseHead   = strings.Repeat("2", 40)
	nextLater      = strings.Repeat("3", 40)
	nextHolding    = strings.Repeat("4", 40)
	nextMergeSHA   = strings.Repeat("5", 40)
)

var nextStartMerge = record.Merge{Number: 41, Head: nextMergedHead, SHA: nextMergeSHA, Base: "main", Repo: "acme/widgets",
	MergedAt: time.Date(2026, 12, 1, 9, 0, 0, 0, time.UTC)}

const nextBranch = "legion/LEGION-208"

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

func (g *nextBranchGitHub) writes() (creates []map[string]string, moves []map[string]any, tip string) {
	g.mu.Lock()
	defer g.mu.Unlock()
	return append([]map[string]string(nil), g.creates...), append([]map[string]any(nil), g.moves...), g.refs[nextBranch]
}

type nextBranchRig struct {
	t      *testing.T
	pool   *store.Pool
	runner *outbox
	github *nextBranchGitHub
}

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

func branchRigIssue() record.Issue {
	return record.Issue{Key: "LEGION-208", Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets",
		Project: "LEGION", Tree: "LEGION-208", Title: "Workflow", Phase: phase.Admitted, Generation: 2, Status: "in_progress", Rank: "U"}
}

func newNextBranchRig(t *testing.T, refs, compared map[string]string) *nextBranchRig {
	t.Helper()
	issue := branchRigIssue()
	issue.NextChange, issue.NextChangeStart, issue.Merge = 2, nextStartMerge, nextStartMerge
	issue.NextChangeFollows, issue.NextChangeFollowsRepo = nextStartMerge.Number, nextStartMerge.Repo
	return newBranchRig(t, issue, refs, compared)
}

func newRunBranchRig(t *testing.T, refs, compared map[string]string) *nextBranchRig {
	t.Helper()
	return newBranchRig(t, branchRigIssue(), refs, compared)
}

func (r *nextBranchRig) run(from *record.BranchFrom) {
	r.t.Helper()
	if err := r.runner.execute(context.Background(), mustOutboxRow(r.t, "LEGION-208", record.IssueBranch{Generation: 2, From: from}, time.Now())); err != nil {
		r.t.Fatalf("execute the branch row: %v", err)
	}
}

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

func noticeSentences(reason string) []string {
	return strings.Split(strings.TrimSuffix(strings.TrimSpace(reason), "."), ". ")
}

func mergedFrom(base string) *record.BranchFrom {
	return &record.BranchFrom{Base: base, MergedHead: nextMergedHead}
}

func TestLeasedLegacyBranchResetFollowsIssueMode(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		mode  string
		tip   string
		moves int
	}{{"a1", nextBaseHead, 1}, {"a2", nextMergedHead, 0}} {
		t.Run(tc.mode, func(t *testing.T) {
			t.Parallel()
			r := newNextBranchRig(t, map[string]string{"main": nextBaseHead, nextBranch: nextMergedHead}, nil)
			ctx := t.Context()
			row := leasedOutboxRow(t, r.pool, r.runner.records, mustOutboxRow(t, "LEGION-208",
				record.IssueBranch{Generation: 2, From: mergedFrom("main")}, time.Now()))
			if err := store.Transact(ctx, r.pool, func(ctx context.Context, tx pgx.Tx) error {
				_, err := record.PutEngineIssue(ctx, tx, record.EngineIssue{IssueKey: "LEGION-208", Project: "LEGION",
					Status: "in_progress", Revision: 1, RunEpoch: 1, Mode: tc.mode, ModeEpoch: 1, Legion: true, AppliedEventSeq: 1})
				return err
			}); err != nil {
				t.Fatal(err)
			}
			err := r.runner.execute(ctx, row)
			r.runner.settle(ctx, row, err)
			if err != nil {
				t.Fatal(err)
			}
			if creates, moves, tip := r.github.writes(); len(creates) != 0 || len(moves) != tc.moves || tip != tc.tip {
				t.Fatalf("%s legacy reset created %d branches, moved %d, tip %s; want no create, %d moves, tip %s",
					tc.mode, len(creates), len(moves), tip, tc.moves, tc.tip)
			}
			if count := outboxRowsOfKind(t, r.pool, "LEGION-208", record.OutboxKindIssueBranch); count != 0 {
				t.Fatalf("the leased branch row left %d rows behind", count)
			}
		})
	}
}

func TestA2WorkspaceBranchCreatesOnlyTheMissingRef(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name string
		tip  string
		want string
		made int
	}{{"missing", "", nextBaseHead, 1}, {"existing", nextLater, nextLater, 0}} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			refs := map[string]string{"main": nextBaseHead}
			if tc.tip != "" {
				refs[nextBranch] = tc.tip
			}
			r := newRunBranchRig(t, refs, nil)
			ctx := t.Context()
			r.runner.requireIssueAuthority = true
			if err := store.Transact(ctx, r.pool, func(ctx context.Context, tx pgx.Tx) error {
				_, err := record.PutEngineIssue(ctx, tx, record.EngineIssue{IssueKey: "LEGION-208", Project: "LEGION",
					Status: "in_progress", Revision: 1, RunEpoch: 1, Mode: "a2", ModeEpoch: 1, Legion: true, AppliedEventSeq: 1})
				return err
			}); err != nil {
				t.Fatal(err)
			}
			row := leasedOutboxRow(t, r.pool, r.runner.records, mustOutboxRow(t, "LEGION-208",
				record.IssueBranch{Generation: 2, WorkspaceOnly: true}, time.Now()))
			err := r.runner.execute(ctx, row)
			r.runner.settle(ctx, row, err)
			if err != nil {
				t.Fatal(err)
			}
			if creates, moves, tip := r.github.writes(); len(creates) != tc.made || len(moves) != 0 || tip != tc.want {
				t.Fatalf("workspace branch made %d refs, moved %d, tip %s; want %d creates, no move, tip %s", len(creates), len(moves), tip, tc.made, tc.want)
			}
			if got := r.told(); len(got) != 0 {
				t.Fatalf("workspace preparation queued legacy notices: %v", got)
			}
			if got := outboxRowsOfKind(t, r.pool, "LEGION-208", record.OutboxKindIssueBranch); got != 0 {
				t.Fatalf("workspace preparation left %d branch rows", got)
			}
		})
	}
}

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

func TestAMissingBranchIsMadeAtTheBase(t *testing.T) {
	t.Parallel()
	r := newNextBranchRig(t, map[string]string{"main": nextHolding, "release/v7": nextBaseHead}, nil)
	r.run(mergedFrom("release/v7"))
	creates, moves, tip := r.github.writes()
	if len(creates) != 1 || creates[0]["ref"] != "refs/heads/"+nextBranch || creates[0]["sha"] != nextBaseHead || len(moves) != 0 || tip != nextBaseHead {
		t.Fatalf("creates %v and moves %v, the branch at %s; want one create at %s", creates, moves, tip, nextBaseHead)
	}
}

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
	if !strings.Contains(last, "main") {
		t.Fatalf("the last sentence of the owner's notice = %q, want it to name main", last)
	}
}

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

func TestOnlyAWriteGitHubTakesClearsTheBranchRefusal(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name     string
		refs     map[string]string
		compared map[string]string
		create   bool
		clears   bool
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

func TestAGoneBaseFallsBackToTheDefaultBranch(t *testing.T) {
	t.Parallel()
	r := newNextBranchRig(t, map[string]string{"main": nextBaseHead, nextBranch: nextMergedHead}, nil)
	r.run(mergedFrom("release/v7"))
	if _, moves, tip := r.github.writes(); len(moves) != 1 || tip != nextBaseHead {
		t.Fatalf("moves %v, the branch at %s; want one move to main's head %s", moves, tip, nextBaseHead)
	}
}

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
		name       string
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
				return r.runner.records.PutPullRequest(ctx, tx, tc.pr)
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
