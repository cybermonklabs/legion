package api

import (
	"encoding/json"
	"fmt"
	"net/http"
	"slices"
	"strconv"
	"sync"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

// gate_results_claims_test.go holds the gate to the merge bot's issue claims: which open pull
// requests of the judged repository its branch placement takes for an issue (gateOpenHeads,
// delivery.MergeBotClaimedHeads), on the gate's rig (newGateRig).

// gatePulls is GitHub's answer to the REST read of each pull request of acme/widgets it holds, by
// number, for a test that stores a pull request as the merge bot's read of GitHub stores it
// (gateRig.readClaim), and to the read of the pull requests of each commit it carries. asked counts
// the reads of each pull request and of its commits, held or not (asks).
type gatePulls struct {
	mu      sync.Mutex
	pulls   map[int]map[string]any
	carried map[string][]int
	asked   map[int]int
}

// set makes GitHub answer pull request number open on branch at commit, from a branch of
// headRepo, titled title, with body, updated at updated.
func (p *gatePulls) set(number int, title, branch, commit, headRepo, body string, updated time.Time) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.pulls == nil {
		p.pulls = map[int]map[string]any{}
	}
	p.pulls[number] = map[string]any{
		"number": number, "title": title, "body": body,
		"html_url": fmt.Sprintf("https://github.com/acme/widgets/pull/%d", number),
		"state":    "open", "merged": false, "updated_at": updated.UTC().Format(time.RFC3339),
		"head": map[string]any{"ref": branch, "sha": commit, "repo": map[string]any{"full_name": headRepo}},
		"base": map[string]any{"ref": "main"},
	}
}

// closed makes GitHub answer pull request number, as set holds it, closed without a merge from now
// on.
func (p *gatePulls) closed(number int) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.pulls[number]["state"] = "closed"
}

// carry makes GitHub name pull request number, as set holds it, for commit from now on.
func (p *gatePulls) carry(commit string, number int) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.carried == nil {
		p.carried = map[string][]int{}
	}
	p.carried[commit] = append(p.carried[commit], number)
}

// asks is how many reads of pull request number, or of its commits, GitHub has been asked.
func (p *gatePulls) asks(number int) int {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.asked[number]
}

// pull is pull request number as p holds it, counting the read, and false where p holds none.
func (p *gatePulls) pull(number int) (map[string]any, bool) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.asked == nil {
		p.asked = map[int]int{}
	}
	p.asked[number]++
	pull, held := p.pulls[number]
	return pull, held
}

// routes are the stand-in's answers to the pull request read, its commit list, one commit at its
// head whose message names no issue, and the pull requests of a commit (carry), none for a commit
// it does not carry; a pull request p does not hold is not found.
func (p *gatePulls) routes() []gitHubRoute {
	notFound := func(w http.ResponseWriter) {
		w.WriteHeader(http.StatusNotFound)
		fmt.Fprint(w, `{"message":"Not Found"}`)
	}
	return []gitHubRoute{
		{pattern: "GET /repos/acme/widgets/pulls/{number}", handler: func(w http.ResponseWriter, r *http.Request) {
			number, _ := strconv.Atoi(r.PathValue("number"))
			pull, held := p.pull(number)
			if !held {
				notFound(w)
				return
			}
			_ = json.NewEncoder(w).Encode(pull)
		}},
		{pattern: "GET /repos/acme/widgets/pulls/{number}/commits", handler: func(w http.ResponseWriter, r *http.Request) {
			number, _ := strconv.Atoi(r.PathValue("number"))
			pull, held := p.pull(number)
			if !held {
				notFound(w)
				return
			}
			fmt.Fprint(w, commitListAt(pull["head"].(map[string]any)["sha"].(string)))
		}},
		{pattern: "GET /repos/{owner}/{repo}/commits/{sha}/pulls", handler: func(w http.ResponseWriter, r *http.Request) {
			named := []map[string]any{}
			p.mu.Lock()
			if r.PathValue("owner")+"/"+r.PathValue("repo") == "acme/widgets" {
				for _, number := range p.carried[r.PathValue("sha")] {
					named = append(named, p.pulls[number])
				}
			}
			p.mu.Unlock()
			_ = json.NewEncoder(w).Encode(named)
		}},
	}
}

// readClaim stores pull request number of the rig's repository as the merge bot's read of GitHub
// stores it, the claim of its body with it (delivery.Attributor.WithMergeBotClaims), from GitHub's
// answer in the rig's gatePulls.
func (r gateRig) readClaim(t *testing.T, number int) {
	t.Helper()
	a := delivery.NewAttributor().WithMergeBotClaims([]string{r.repo})
	if err := a.RefreshPullRequestHead(t.Context(), r.served.deps.Store.Pool, r.served.deps.GitHub, nil, nil, r.repo, number, time.Now()); err != nil {
		t.Fatalf("read the claim of %s#%d: %v", r.repo, number, err)
	}
}

func TestTheGateAtAHeadPlacesBranchesOnlyOnClaimedPullRequests(t *testing.T) {
	t.Parallel()
	const partBranch, wholeBranch = "legion/GATE-1-p1", "legion/GATE-1"
	r := newGateRig(t, ":::check{#p1 surface=\"cli\" run=\"go test ./...\" branches=\""+partBranch+"\"}\nThe part passes at its own head.\n:::\n\n"+
		":::check{#w1 surface=\"cli\" run=\"go test ./...\"}\nThe whole issue passes at its head.\n:::\n")
	other := issueInRepository(t, r.handler, "OTHER", r.repo, "The issue the part actually implements")
	r.head(t, 70, partBranch, headCommit, nil)
	r.head(t, 71, wholeBranch, newHeadCommit, nil)
	r.head(t, 72, partBranch, ciEachHeadH3, nil)
	r.pass(t, "p1", ciEachHeadH3)
	merged := time.Now()
	r.head(t, 72, partBranch, ciEachHeadH3, &merged)
	pool, ctx := r.served.deps.Store.Pool, t.Context()
	if _, err := pool.Exec(ctx, `update issue_external_links set issue_key = $1 where url = 'https://github.com/acme/widgets/pull/70'`, other.Key); err != nil {
		t.Fatal(err)
	}
	r.pass(t, "w1", newHeadCommit)
	if results, readiness := r.readinessAt(t, newHeadCommit, 71); !readiness.Ready || len(results.Failing) != 0 {
		t.Fatalf("the gate let #70's mention hold #71's whole-issue check: results=%+v readiness=%+v", results, readiness)
	}
}

func TestTheGateKeepsUnreadOpenPartsInBranchPlacement(t *testing.T) {
	t.Parallel()
	const partBranch, wholeBranch = "legion/GATE-1-p1", "legion/GATE-1"
	for _, tc := range []struct{ name, sql string }{
		{"link read owed", `insert into pull_request_link_reads (repo, number, generation, due_at)
			values ('acme/widgets', 70, nextval('pull_request_link_read_generations'), clock_timestamp())`},
		{"head not stamped", `update pull_request_heads set checked_at = null where repo = 'acme/widgets' and number = 70`},
		{"body not read", `delete from issue_external_links where url = 'https://github.com/acme/widgets/pull/70'`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			r := newGateRig(t, ":::check{#p1 surface=\"cli\" run=\"go test ./...\" branches=\""+partBranch+"\"}\nThe part passes.\n:::\n\n"+
				":::check{#w1 surface=\"cli\" run=\"go test ./...\"}\nThe whole issue passes.\n:::\n")
			r.head(t, 70, partBranch, headCommit, nil)
			r.head(t, 71, wholeBranch, newHeadCommit, nil)
			r.head(t, 72, partBranch, ciEachHeadH3, nil)
			r.pass(t, "p1", ciEachHeadH3)
			merged := time.Now()
			r.head(t, 72, partBranch, ciEachHeadH3, &merged)
			r.pass(t, "w1", newHeadCommit)
			if results, ready := r.readinessAt(t, newHeadCommit, 71); ready.Ready || !slices.Contains(results.Failing, "w1") {
				t.Fatalf("the read part must keep w1 out: results=%+v readiness=%+v", results, ready)
			}
			if _, err := r.served.deps.Store.Pool.Exec(t.Context(), tc.sql); err != nil {
				t.Fatal(err)
			}
			if results, ready := r.readinessAt(t, newHeadCommit, 71); ready.Ready || !slices.Contains(results.Failing, "w1") {
				t.Fatalf("the unread part must keep w1 out: results=%+v readiness=%+v", results, ready)
			}
		})
	}
}

// TestTheGateKeepsAPartWhoseEarlierClaimNamedTheIssue holds a part in branch placement while its
// explicit claim is unread, even where the broader attribution names another issue: #70's body
// claimed the rig's issue at its last read, the broader attribution names OTHER, and an update
// since leaves the claim unread. The whole issue's w1 stays out at #71 until a read of #70 finds
// a claim of another issue.
func TestTheGateKeepsAPartWhoseEarlierClaimNamedTheIssue(t *testing.T) {
	t.Parallel()
	const partBranch, wholeBranch = "legion/GATE-1-p1", "legion/GATE-1"
	var pulls gatePulls
	r := newGateRigServing(t, ":::check{#p1 surface=\"cli\" run=\"go test ./...\" branches=\""+partBranch+"\"}\nThe part passes.\n:::\n\n"+
		":::check{#w1 surface=\"cli\" run=\"go test ./...\"}\nThe whole issue passes.\n:::\n", pulls.routes())
	other := issueInRepository(t, r.handler, "OTHER", r.repo, "The issue the part's title mentions")
	ctx, pool := t.Context(), r.served.deps.Store.Pool
	if _, err := pool.Exec(ctx, `delete from issue_external_links where url = 'https://github.com/acme/widgets/pull/70'`); err != nil {
		t.Fatal(err)
	}
	pulls.set(70, "feat: change the widget", partBranch, headCommit, r.repo, "Make the part.\n\nDispatch: "+r.issue, time.Now().Add(-time.Hour))
	r.readClaim(t, 70)
	if _, err := pool.Exec(ctx, `update pull_request_heads set issue_key = $1 where repo = $2 and number = 70`, other.Key, r.repo); err != nil {
		t.Fatal(err)
	}
	r.head(t, 71, wholeBranch, newHeadCommit, nil)
	r.head(t, 72, partBranch, ciEachHeadH3, nil)
	r.pass(t, "p1", ciEachHeadH3)
	merged := time.Now()
	r.head(t, 72, partBranch, ciEachHeadH3, &merged)
	r.pass(t, "w1", newHeadCommit)
	if results, ready := r.readinessAt(t, newHeadCommit, 71); ready.Ready || !slices.Contains(results.Failing, "w1") {
		t.Fatalf("the part whose current claim names the issue must keep w1 out: results=%+v readiness=%+v", results, ready)
	}
	if _, err := pool.Exec(ctx, `update pull_request_heads set event_at = clock_timestamp() where repo = $1 and number = 70`, r.repo); err != nil {
		t.Fatal(err)
	}
	if results, ready := r.readinessAt(t, newHeadCommit, 71); ready.Ready || !slices.Contains(results.Failing, "w1") {
		t.Fatalf("the part whose earlier claim named the issue must keep w1 out while its claim is unread: results=%+v readiness=%+v", results, ready)
	}
	pulls.set(70, "feat: change the widget", partBranch, headCommit, r.repo, "Make the part.\n\nDispatch: "+other.Key, time.Now().Add(time.Hour))
	r.readClaim(t, 70)
	if results, ready := r.readinessAt(t, newHeadCommit, 71); !ready.Ready || len(results.Failing) != 0 {
		t.Fatalf("a read of #70 that claims another issue must let w1 stand: results=%+v readiness=%+v", results, ready)
	}
}

// TestTheGateKeepsAPartItsReadLearns holds the gate to the open pull requests its own read learns
// from GitHub. #70, the issue's part on p1's branch, merged, so w1 stands at #71. A pass of p1 is
// then recorded at a commit no pull request carries yet, and GitHub then names #73 for it: open on
// p1's branch, titled after the issue, its claim never read. The gate's read at #71's head takes
// the issue's claimed heads before its ordinary read learns #73, and #73 must keep w1 out at #71.
func TestTheGateKeepsAPartItsReadLearns(t *testing.T) {
	t.Parallel()
	const partBranch, wholeBranch = "legion/GATE-1-p1", "legion/GATE-1"
	const learned = "d4d4d4d4d4d4d4d4d4d4d4d4d4d4d4d4d4d4d4d4"
	var pulls gatePulls
	r := newGateRigServing(t, ":::check{#p1 surface=\"cli\" run=\"go test ./...\" branches=\""+partBranch+"\"}\nThe part passes.\n:::\n\n"+
		":::check{#w1 surface=\"cli\" run=\"go test ./...\"}\nThe whole issue passes.\n:::\n", pulls.routes())
	r.head(t, 70, partBranch, headCommit, nil)
	r.head(t, 71, wholeBranch, newHeadCommit, nil)
	r.pass(t, "p1", headCommit)
	merged := time.Now()
	r.head(t, 70, partBranch, headCommit, &merged)
	r.pass(t, "w1", newHeadCommit)
	if results, ready := r.readinessAt(t, newHeadCommit, 71); !ready.Ready || len(results.Failing) != 0 {
		t.Fatalf("with no part open w1 must stand at #71: results=%+v readiness=%+v", results, ready)
	}
	r.pass(t, "p1", learned)
	if learnedBefore := gateHeadIssue(t, r, 73); learnedBefore != "" {
		t.Fatalf("setup: #73 is stored before GitHub names it, for %q", learnedBefore)
	}
	pulls.set(73, r.issue+": the second part", partBranch, learned, r.repo, "", time.Now())
	pulls.carry(learned, 73)
	results, ready := r.readinessAt(t, newHeadCommit, 71)
	if issue := gateHeadIssue(t, r, 73); issue != r.issue {
		t.Fatalf("the gate's read stored #73 for %q, want it learned for %s", issue, r.issue)
	}
	if ready.Ready || !slices.Contains(results.Failing, "w1") {
		t.Fatalf("the open part the gate's read learned must keep w1 out: results=%+v readiness=%+v", results, ready)
	}
}

// gateHeadIssue is the issue the open head row of pull request number of the rig's repository
// names, "" where no open row names one.
func gateHeadIssue(t *testing.T, r gateRig, number int) string {
	t.Helper()
	var issue string
	if err := r.served.deps.Store.Pool.QueryRow(t.Context(), `
		select coalesce(max(issue_key), '') from pull_request_heads
		where repo = $1 and number = $2 and state = 'open'`, r.repo, number).Scan(&issue); err != nil {
		t.Fatal(err)
	}
	return issue
}

// TestTheGateKeepsAForkOffTheTargetsBranches holds a fork's pull request off the branches of the
// repository it targets. #70's body claims the rig's issue from a branch named as the issue's part
// branch p1. From a branch of acme/widgets, it is a part and keeps the whole issue's w1 out at #71.
// From a fork, linked or not, its branch is not acme/widgets' branch, so w1 stands at #71; an
// unlinked fork is not a pull request of #71's checks at all, even with its claim unread. The
// fork's own gate still takes its claim: w1 passing at the fork's head lets it in.
func TestTheGateKeepsAForkOffTheTargetsBranches(t *testing.T) {
	t.Parallel()
	const partBranch, wholeBranch = "legion/GATE-1-p1", "legion/GATE-1"
	for _, tc := range []struct {
		name           string
		headRepo       string
		linked, branch bool
	}{
		{name: "a branch of the repository", headRepo: "acme/widgets", branch: true},
		{name: "an unlinked fork", headRepo: "fork/widgets"},
		{name: "a linked fork", headRepo: "fork/widgets", linked: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			var pulls gatePulls
			r := newGateRigServing(t, ":::check{#p1 surface=\"cli\" run=\"go test ./...\" branches=\""+partBranch+"\"}\nThe part passes.\n:::\n\n"+
				":::check{#w1 surface=\"cli\" run=\"go test ./...\"}\nThe whole issue passes.\n:::\n", pulls.routes())
			ctx, pool := t.Context(), r.served.deps.Store.Pool
			if !tc.linked {
				if _, err := pool.Exec(ctx, `delete from issue_external_links where url = 'https://github.com/acme/widgets/pull/70'`); err != nil {
					t.Fatal(err)
				}
			}
			pulls.set(70, "feat: change the widget", partBranch, headCommit, tc.headRepo, "Make the part.\n\nDispatch: "+r.issue, time.Now().Add(-time.Hour))
			r.readClaim(t, 70)
			r.head(t, 71, wholeBranch, newHeadCommit, nil)
			r.head(t, 72, partBranch, ciEachHeadH3, nil)
			r.pass(t, "p1", ciEachHeadH3)
			merged := time.Now()
			r.head(t, 72, partBranch, ciEachHeadH3, &merged)
			r.pass(t, "w1", newHeadCommit)
			if results, ready := r.readinessAt(t, newHeadCommit, 71); ready.Ready == tc.branch || slices.Contains(results.Failing, "w1") != tc.branch {
				t.Fatalf("#71 with #70 from %s: results=%+v readiness=%+v; want w1 out only for a branch of the repository", tc.headRepo, results, ready)
			}
			if tc.branch {
				return
			}
			r.pass(t, "w1", headCommit)
			if results, own := r.readinessAt(t, headCommit, 70); !own.Ready || len(results.Failing) != 0 {
				t.Fatalf("the fork's own gate did not take its claim: results=%+v readiness=%+v", results, own)
			}
			if tc.linked {
				return
			}
			if _, err := pool.Exec(ctx, `update pull_request_heads set event_at = clock_timestamp() where repo = $1 and number = 70`, r.repo); err != nil {
				t.Fatal(err)
			}
			if results, ready := r.readinessAt(t, newHeadCommit, 71); !ready.Ready || len(results.Failing) != 0 {
				t.Fatalf("an unread unlinked fork changed #71's checks: results=%+v readiness=%+v", results, ready)
			}
		})
	}
}

// TestTheGateAsksNothingOfAClaimedHeadGitHubRefusedWithinTheHour holds the gate's claimed heads to
// the rule that last judged each row, as GET's read holds its heads: a refusal that a read under the
// current rule stamped on an unproven claimed head holds the gate's ordinary read off GitHub for
// delivery.CommitPullSettledFor (refusedRecently). #70, which the issue's link claims, is unproven,
// and GitHub no longer has it: the gate's first read reads it again, is refused and stamps the row;
// its second read asks GitHub nothing about it.
func TestTheGateAsksNothingOfAClaimedHeadGitHubRefusedWithinTheHour(t *testing.T) {
	t.Parallel()
	var pulls gatePulls
	r := newGateRigServing(t, gateBranchCheck, pulls.routes())
	if _, err := r.served.deps.Store.Pool.Exec(t.Context(), `
		update pull_request_heads set attribution_complete = false where repo = $1 and number = 70`, r.repo); err != nil {
		t.Fatal(err)
	}
	for read, want := range []int{1, 1} {
		if _, err := r.gate.ResultsAt(t.Context(), r.issue, headCommit, r.repo, r.base, 70, r.evidence); err != nil {
			t.Fatalf("the gate's read %d at #70's head: %v", read+1, err)
		}
		if got := pulls.asks(70); got != want {
			t.Fatalf("after the gate's read %d at #70's head GitHub was asked about #70 %d times, want %d: "+
				"the first read reads the unproven head again, and the refusal it stamps holds the second off GitHub", read+1, got, want)
		}
	}
}

// TestTheGateReadsALinkedHeadProvenAsGETDoes holds the gate's claimed heads to the linked arm of
// GET's read: a pull request the issue links in a repository it does not resolve to is the
// issue's by the link, whatever wrote its row's attribution. #7 of acme/gadgets, which the issue
// of acme/widgets links, is on k1's branch, unproven and credited to nobody, and k1 passes at its
// head: GET's read lets the pass stand, and so does the gate at #7, whose ordinary read takes #7
// as one of its claimed heads.
func TestTheGateReadsALinkedHeadProvenAsGETDoes(t *testing.T) {
	t.Parallel()
	const linked, linkedHead = "acme/gadgets", "e5e5e5e5e5e5e5e5e5e5e5e5e5e5e5e5e5e5e5e5"
	r := newGateRig(t, gateBranchCheck, linked)
	r.headIn(t, linked, 7, gateBranch, linkedHead, nil)
	if _, err := r.served.deps.Store.Pool.Exec(t.Context(), `
		update pull_request_heads set issue_key = null, attribution_source = 'none', attribution_complete = false
		where repo = $1 and number = 7`, linked); err != nil {
		t.Fatal(err)
	}
	r.pass(t, "k1", linkedHead)
	if stands := checkOf(t, readResults(t, r.handler, r.issue), "k1").PassStands; stands.Answer != model.PassStandsYes {
		t.Fatalf("GET's read answers k1 %+v; want its pass at %s#7's head to stand", stands, linked)
	}
	results, err := r.gate.ResultsAt(t.Context(), r.issue, linkedHead, linked, r.base, 7, r.evidence)
	if err != nil {
		t.Fatalf("the gate's answer at %s#7's head: %v", linked, err)
	}
	if !results.Read || len(results.Failing) != 0 {
		t.Fatalf("the gate at %s#7's head answers %+v; want the results read and k1 passing, as GET's read answers it", linked, results)
	}
}

// TestTheGateDropsAClaimedHeadItsOwnReadFindsClosed holds the gate's claimed heads to the answers
// its own read keeps, laid on the stored rows (delivery.MergeBotClaimedHeads' answers): #70, the
// issue's part on p1's branch, is stored open at headCommit, and keeps the whole issue's w1 out at
// #71. A pass of p1 is then recorded at a commit no stored pull request carries, GitHub then names
// #70 for it, closed there, and the database refuses #70's row, so the gate's ordinary read keeps
// GitHub's answer for its request alone. #70 is then no open part of that read, and w1 stands at
// #71, while the stored row still holds #70 open.
func TestTheGateDropsAClaimedHeadItsOwnReadFindsClosed(t *testing.T) {
	t.Parallel()
	const partBranch, wholeBranch = "legion/GATE-1-p1", "legion/GATE-1"
	const closedAt = "d5d5d5d5d5d5d5d5d5d5d5d5d5d5d5d5d5d5d5d5"
	var pulls gatePulls
	r := newGateRigServing(t, ":::check{#p1 surface=\"cli\" run=\"go test ./...\" branches=\""+partBranch+"\"}\nThe part passes.\n:::\n\n"+
		":::check{#w1 surface=\"cli\" run=\"go test ./...\"}\nThe whole issue passes.\n:::\n", pulls.routes())
	r.head(t, 70, partBranch, headCommit, nil)
	r.head(t, 71, wholeBranch, newHeadCommit, nil)
	r.head(t, 72, partBranch, ciEachHeadH3, nil)
	r.pass(t, "p1", ciEachHeadH3)
	merged := time.Now()
	r.head(t, 72, partBranch, ciEachHeadH3, &merged)
	r.pass(t, "w1", newHeadCommit)
	if results, ready := r.readinessAt(t, newHeadCommit, 71); ready.Ready || !slices.Contains(results.Failing, "w1") {
		t.Fatalf("the open part must keep w1 out: results=%+v readiness=%+v", results, ready)
	}
	r.pass(t, "p1", closedAt)
	pulls.set(70, "feat: change the widget", partBranch, closedAt, r.repo, "", time.Now())
	pulls.closed(70)
	pulls.carry(closedAt, 70)
	refuseHeadWrites(t, r.served.deps.Store, 70)
	results, ready := r.readinessAt(t, newHeadCommit, 71)
	if issue := gateHeadIssue(t, r, 70); issue != r.issue {
		t.Fatalf("the database holds #70 open for %q, want it still open for %s: the gate's read stored GitHub's answer", issue, r.issue)
	}
	if !ready.Ready || len(results.Failing) != 0 {
		t.Fatalf("the part the gate's own read found closed must not keep w1 out: results=%+v readiness=%+v", results, ready)
	}
}

// TestTheGateNamesTheRepositoryOfALinkedClaimedHead holds the gate's claimed heads to the repository
// a link names (delivery.AttributedHead.LinkedRepo): the issue resolves to no repository and links
// #70 of acme/widgets, open on p1's branch at headCommit, where p1 passes. #70 is then the issue's
// pull request of acme/widgets, so p1's subject at #70's head names that repository, and the gate
// at #70's head lets the pass stand. Where no link names #70, the subject names no repository and
// the gate fails p1 (TestTheGateFailsForAStoredSubjectOfAnIssueWithoutARepository).
func TestTheGateNamesTheRepositoryOfALinkedClaimedHead(t *testing.T) {
	t.Parallel()
	github := newCIEachHeadGitHub()
	handler, _, served := resultsGitHubServed(t, map[string]bool{"acme/widgets": true}, nil, "main",
		func(string, string) (int, string) { return http.StatusOK, "diverged" }, github.serve)
	issue := createInteractionIssue(t, handler, "NOREPO", "No repository", "A spec\n")
	uploadDocument(t, handler, "/api/v1/issues/"+issue.Key, "verification.md",
		":::check{#p1 surface=\"cli\" run=\"go test ./...\" branches=\"part\"}\nThe part passes.\n:::\n")
	r := gateRig{handler: handler, served: served, gate: NewGateReader(served.deps, nil), issue: issue.Key, repo: "acme/widgets"}
	r.head(t, 70, "part", headCommit, nil)
	r.pass(t, "p1", headCommit)
	results, err := r.gate.ResultsAt(t.Context(), r.issue, headCommit, r.repo, r.base, 70, r.evidence)
	if err != nil {
		t.Fatalf("the gate's answer at #70's head: %v", err)
	}
	if !results.Read || len(results.Failing) != 0 {
		t.Fatalf("the gate at #70's head answers %+v; want the results read and p1 passing at the head the link makes the issue's", results)
	}
}
