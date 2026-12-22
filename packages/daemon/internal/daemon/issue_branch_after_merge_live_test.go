//go:build e2e

// The live proof of an issue's branch row once the issue's pull request has merged. A run that is
// no next change makes no branch where the record holds the issue's own merge, so the implementer's
// completion at the merged head, which the plugin builds while the branch is on origin at no
// commit, is taken. A pull request merged into another issue's branch is no merge of the issue: its
// branch stays, and the completion the plugin builds there is refused. A next change's branch row
// makes the missing branch at the head of the base its merge went into.
// scripts/e2e/issue-branch-after-merge.sh builds this driver with `-tags e2e` and owns the
// nats-server and the PostgreSQL it runs against.
//
// Nothing of the branch's path or of the completion's is stood in for. Dispatch is the real server
// this checkout builds (startHandoffDispatch), on a database of its own on LEGION_TEST_PG_DSN's
// server. The daemon is the whole daemon (run, through startDaemonLogging) with dispatch_url at that
// server, booted on the owner's rig (seededOwnerStepsRig) over four issues of one project. GitHub's
// acme/widgets is a real bare git repository (githubtest.GitRepo): the daemon's branch rows read and
// write its refs through GitHub's REST routes, which the GitHub stand-in answers through that
// repository's own Handler (stepRecordsGitHub.serveRepository). Each implementer's workspace is a
// colocated clone of that repository, made with the real jj and git. Each completion is one run of
// scripts/e2e/issue-branch-after-merge.ts under bun as the implementer's session: the plugin's own
// daemon client and phase op (executePhaseOp), with the implementer's report, whose completion is
// the real paneHandoffReport and findHandoffReport over that workspace, as
// packages/pi-legion/extensions/legion.ts composes them.
//
// What is stood in for lies outside that path: the rest of GitHub's REST API (stepRecordsGitHub,
// which serves each pull request merged at its real head and merge commit), the Apps' tokens,
// Envoy's listener, and the panes, which the package's fake runtime launches and the driver plays
// (stepClaimant). The history before the run is built before the daemon boots: each merge, the
// deletion of a merged branch and GitHub's refs/pull/<n>/head with git in the bare repository, as
// GitHub's squash and merge commit leave them, and the record the daemon keeps of each merge, and
// of a next change's start, through the store, as every daemon test seeds its fixture.
package daemon

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/fixtureenv"
	"github.com/sjawhar/legion/daemon/internal/fixturegit"
	"github.com/sjawhar/legion/daemon/internal/ghrepo"
	"github.com/sjawhar/legion/daemon/internal/githubtest"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/record/recordtest"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/testwait"
	"github.com/sjawhar/legion/daemon/internal/workspace"
)

// afterMergePlan gives the default task an implementer and tester step on the issue branch.
var afterMergePlan = []string{"implementer", "tester"}

// afterMergeRequestEnv names the variable issue-branch-after-merge.ts reads its request from.
const afterMergeRequestEnv = "ISSUE_BRANCH_AFTER_MERGE_REQUEST"

// issueBranchAfterMergeLive is one run of the proof: the owner's rig over four issues of one
// project, the checkout the plugin's code runs from, acme/widgets as a real bare repository
// (origin), the runner of the git and jj commands the driver makes itself, the directory of the
// implementer's shell, and the merge each issue's history holds, by issue.
type issueBranchAfterMergeLive struct {
	*ownerStepsRig
	root    string
	origin  *githubtest.GitRepo
	fixture fixturegit.Runner
	shell   string
	merges  map[string]priorMerge
}

// priorMerge is a merge of an issue's pull request made before the run: the pull request's head,
// the commit the merge left on its base, and that base.
type priorMerge struct {
	head, mergeSHA, base string
}

// afterMergeOutcome is what one run of issue-branch-after-merge.ts printed: the report the real
// reporter built, nil where it threw, with ReportError its message; and the daemon's answer, or
// the class, status, code and message of what the client threw (clientOutcome, whose methods the
// script does not print).
type afterMergeOutcome struct {
	clientOutcome
	Report      *completionHeadReport `json:"report"`
	ReportError string                `json:"reportError"`
}

// TestIssueBranchAfterMergeLive drives the proof's three arms against one booted daemon and one
// Dispatch, over four issues of one project: the first's pull request merged into main and its
// branch was deleted; the second's merged into the fourth's branch and its own branch stays; the
// third stands at the start of a next change after its pull request merged into main and its
// branch was deleted. Each arm gives its issue a plan and opens its gate, which starts the issue's
// task again: the first step's start queues the issue's branch row, and the implementer's start
// waits for it.
// The third arm keeps the first run's receipt rather than reporting a new design.
//
//nolint:paralleltest // it gives the process back the operator's own environment, as t.Setenv does (fixtureenv.Live, in newIssueBranchAfterMergeLive).
func TestIssueBranchAfterMergeLive(t *testing.T) {
	l := newIssueBranchAfterMergeLive(t)
	l.note("Dispatch %s, project %s, issues %s (its own merge), %s (merged into %s's branch), %s (a next change) and %s; daemon at %s; origin %s",
		l.dispatch.base, l.cfg.Project, l.issues[0].key, l.issues[1].key, l.issues[3].key, l.issues[2].key, l.issues[3].key, l.d.base, l.origin.Dir())
	l.check("arm-one-no-branch-after-own-merge-completion-at-merged-head-taken", l.ownMerge)
	l.check("arm-two-merge-into-another-issue-refused", l.mergeIntoAnotherIssue)
	l.check("arm-three-next-change-branch-at-base", l.nextChange)
}

// newIssueBranchAfterMergeLive is the run around the proof's arms: the broker the script names (or
// a skip naming the script), the checkout its script runs from and bun on PATH (liveCLICheckout),
// acme/widgets as a real bare repository, and the owner's rig over four issues on a Dispatch this
// checkout builds, whose seed builds each arm's history before the daemon boots (seedHistory).
func newIssueBranchAfterMergeLive(t *testing.T) *issueBranchAfterMergeLive {
	t.Helper()
	fixtureenv.Live(t)
	proof := newLiveProof(t, "scripts/e2e/issue-branch-after-merge.sh")
	root := liveCLICheckout(t)
	owner, name, _ := strings.Cut(liveRepo, "/")
	l := &issueBranchAfterMergeLive{root: root, origin: githubtest.GitRepository(t, owner, name, "main"),
		fixture: fixturegit.Isolated(t, t.TempDir()), shell: t.TempDir(), merges: map[string]priorMerge{}}
	r := seededOwnerStepsRig(t, proof, startHandoffDispatch(t, root).scratchDispatch, 4, config.Project{}, newStepRecordsGitHub(t))
	l.seedHistory(r)
	r.boot()
	r.registerArchitects()
	l.ownerStepsRig = r
	return l
}

// seedHistory builds, once seededOwnerStepsRig has recorded the four issues, what each arm's
// issue holds before the daemon boots, on origin with git and in the store, and has the GitHub
// stand-in serve origin as acme/widgets and each of the three pull requests merged at its real head
// and merge commit:
//   - the first issue: its pull request squash-merged into main and its branch deleted
//     (squashMerged), and the record of that pull request merged into main at its head, the issue's
//     own merge;
//   - the second: its pull request merged into the fourth issue's branch, its own branch kept at
//     the pull request's head (mergedInto), and the record of that pull request merged into the
//     fourth's branch (MergedIntoIssueBase), which is no merge of the second issue;
//   - the third: as the first on origin, and in the store as the start of a next change leaves it
//     (workflow's StartNextChange): generation 2, its next change open at it, the merge its branch
//     starts from (Issue.NextChangeStart) and the merge snapshot (Issue.Merge) naming its pull
//     request merged into main at its head, the change following that merge, an open request
//     carried by the change, and no pull request row. Its status stays the in_progress Dispatch
//     holds for it.
func (l *issueBranchAfterMergeLive) seedHistory(r *ownerStepsRig) {
	t := r.t
	t.Helper()
	ownMerge, intoIssue, nextChange, carrier := r.issues[0], r.issues[1], r.issues[2], r.issues[3]
	l.merges[ownMerge.key] = l.squashMerged(t, ownMerge)
	l.merges[intoIssue.key] = l.mergedInto(t, intoIssue, carrier)
	l.merges[nextChange.key] = l.squashMerged(t, nextChange)
	at := time.Now().UTC().Add(-time.Hour).Truncate(time.Second)
	next := l.merges[nextChange.key]
	start := record.Merge{Number: nextChange.number, Head: next.head, SHA: next.mergeSHA, Base: next.base, Repo: liveRepo, MergedAt: at}
	if err := store.Transact(context.Background(), r.st.Pool(), func(ctx context.Context, tx pgx.Tx) error {
		for _, merged := range []walkIssue{ownMerge, intoIssue} {
			if err := r.records.PutPullRequest(ctx, tx, l.mergedRow(merged, at)); err != nil {
				return err
			}
		}
		issue, err := r.records.Issue(ctx, tx, nextChange.key)
		if err != nil {
			return err
		}
		if issue == nil {
			return fmt.Errorf("the store holds no record of %s", nextChange.key)
		}
		if err := r.records.RecordWorkStart(ctx, tx, issue.Key, issue.Generation,
			record.WorkStart{At: at.Add(-time.Hour), Generation: issue.Generation}); err != nil {
			return err
		}
		issue.Generation, issue.NextChange, issue.NextChanges = 2, 2, 1
		issue.NextChangeFollows, issue.NextChangeFollowsRepo = start.Number, start.Repo
		if err := recordtest.WriteIssue(ctx, tx, r.records, *issue); err != nil {
			return err
		}
		if err := r.records.PutNextChangeStart(ctx, tx, nextChange.key, start); err != nil {
			return err
		}
		if wrote, err := r.records.PutMergeSnapshot(ctx, tx, nextChange.key, start); err != nil || !wrote {
			return fmt.Errorf("the merge snapshot of %s: written %t, %v", nextChange.key, wrote, err)
		}
		if _, err := r.records.PutDefect(ctx, tx, record.Defect{Issue: nextChange.key, Generation: 1,
			Kind: record.DefectKindRequest, Role: claim.RoleController, Text: "Continue the work after the merge.",
			ReportedAt: at, CarriedBy: 2}); err != nil {
			return err
		}
		return nil
	}); err != nil {
		t.Fatalf("seed the merges of %s, %s and %s: %v", ownMerge.key, intoIssue.key, nextChange.key, err)
	}
	for _, merged := range []walkIssue{ownMerge, intoIssue, nextChange} {
		m := l.merges[merged.key]
		r.github.mergedBefore(claim.IssueBranch(merged.key), merged.number, m.base, m.head, m.mergeSHA)
	}
	r.github.serveRepository(l.origin)
}

// squashMerged makes on origin the history of issue's pull request squash-merged into main and its
// branch deleted, and answers that merge: a commit on the issue's branch, made from main's head;
// then a commit of the same change on main, whose parent is main's head before it, as GitHub's
// squash leaves main, so the pull request's head is no ancestor of main; refs/pull/<n>/head at the
// pull request's head, as GitHub keeps it; and the branch deleted, as GitHub deletes it at the
// merge.
func (l *issueBranchAfterMergeLive) squashMerged(t *testing.T, issue walkIssue) priorMerge {
	t.Helper()
	branch := claim.IssueBranch(issue.key)
	head := l.origin.Commit(t, branch, changeOf(issue.key), issue.key+": the change")
	squash := l.origin.Commit(t, "main", changeOf(issue.key), fmt.Sprintf("%s: the change (#%d)", issue.key, issue.number))
	l.fixture.Run(l.origin.Dir(), "git", "update-ref", fmt.Sprintf("refs/pull/%d/head", issue.number), head)
	l.fixture.Run(l.origin.Dir(), "git", "update-ref", "-d", "refs/heads/"+branch, head)
	return priorMerge{head: head, mergeSHA: squash, base: "main"}
}

// mergedInto makes on origin the history of issue's pull request merged into carrier's branch, and
// answers that merge: carrier's branch made from main with a commit of its own; a commit on issue's
// branch, made from main; a merge commit on carrier's branch whose parents are its head and the
// pull request's, as GitHub's merge commit leaves a base; refs/pull/<n>/head at the pull request's
// head; and issue's branch kept where it stands, at that head.
func (l *issueBranchAfterMergeLive) mergedInto(t *testing.T, issue, carrier walkIssue) priorMerge {
	t.Helper()
	branch, base, dir := claim.IssueBranch(issue.key), claim.IssueBranch(carrier.key), l.origin.Dir()
	baseHead := l.origin.Commit(t, base, changeOf(carrier.key), carrier.key+": the change")
	head := l.origin.Commit(t, branch, changeOf(issue.key), issue.key+": the change")
	tree := strings.TrimSpace(l.fixture.Out(dir, "git", "merge-tree", "--write-tree", baseHead, head))
	merge := strings.TrimSpace(l.fixture.Out(dir, "git", "commit-tree", tree, "-p", baseHead, "-p", head,
		"-m", fmt.Sprintf("Merge pull request #%d from %s", issue.number, branch)))
	l.fixture.Run(dir, "git", "update-ref", "refs/heads/"+base, merge, baseHead)
	l.fixture.Run(dir, "git", "update-ref", fmt.Sprintf("refs/pull/%d/head", issue.number), head)
	return priorMerge{head: head, mergeSHA: merge, base: base}
}

// changeOf is the change the pull request of issue makes: one file of its own.
func changeOf(issue string) map[string]string {
	return map[string]string{strings.ToLower(issue) + ".txt": "The change " + issue + " asks for.\n"}
}

// mergedRow is the record of issue's pull request as the daemon keeps it once GitHub merged it
// (priorMerge): merged onto its base at its head, the issue's own merge where that base is main,
// and no merge of the issue where it is another issue's branch (MergedIntoIssueBase).
func (l *issueBranchAfterMergeLive) mergedRow(issue walkIssue, at time.Time) record.PullRequest {
	m := l.merges[issue.key]
	intoIssue := m.base != "main"
	return record.PullRequest{State: record.PullRequestMerged, Issue: issue.key, Repo: liveRepo, Number: issue.number,
		Branch: claim.IssueBranch(issue.key), Base: m.base, HeadSHA: m.head, MergeSHA: m.mergeSHA, MergedAt: at, HeadUpdatedAt: at,
		MergedIntoIssueBase: intoIssue, MergedAsOwn: !intoIssue, Failing: []string{}}
}

// ownMerge is arm one, on the first issue, whose pull request merged into main and whose branch
// GitHub deleted. Once its task starts again and the branch row has settled (startTask), origin
// holds no legion/<KEY>. The implementer stands on the merged head as the plugin tells it to
// (standOnMergedHead), refreshes jj's remote state and completes through the plugin's code with a
// report naming that head (completeAsPlugin): the completion carries the merged head, and the
// daemon takes it, which moves the issue into testing. Every observation is noted before the
// check judges any, so a run whose branch row made the branch again shows both the branch and the
// reporter's refusal.
func (l *issueBranchAfterMergeLive) ownMerge() {
	t := l.t
	issue := l.issues[0]
	l.on(issue.key)
	merged, branch := l.merges[issue.key], claim.IssueBranch(issue.key)
	l.note("before the boot: %s's pull request #%d squash-merged into main at head %s as %s, %s deleted on origin with refs/pull/%d/head at %s; the record holds #%d merged into main, into no other issue's branch",
		issue.key, issue.number, merged.head, merged.mergeSHA, branch, issue.number, merged.head, issue.number)
	implementer := l.startTask()
	tip, main := l.origin.Head(t, branch), l.origin.Head(t, "main")
	l.note("%s's plan given and its gate opened; the implementer's task delivered and no issue_branch row of %s unfinished; origin's branches: %s",
		issue.key, issue.key, l.originBranches())
	workspace := l.workspace(issue.key)
	l.standOnMergedHead(workspace, issue.key, merged.head)
	report := string(headBody(issue.key, "implement", merged.head))
	l.fixture.Run(workspace, "jj", "-R", workspace, "git", "fetch")
	l.note("workspace %s, a colocated clone of origin, stands on @- %s after the fetch of the merged head into a tag, jj git import and jj new; the implement report names head %s; jj git fetch run",
		workspace, l.standing(workspace), merged.head)
	outcome, line := l.completeAsPlugin(implementer, workspace, report)
	l.note("issue-branch-after-merge.ts as %s printed %s", implementer.session, line)
	var failures []string
	if tip != "" {
		failures = append(failures, fmt.Sprintf("origin holds %s at %s once the branch row settled (main's tip is %s), want no such branch", branch, tip, main))
	}
	if err := reportsAt(outcome, merged.head, report); err != nil {
		failures = append(failures, err.Error())
	}
	if !outcome.OK {
		failures = append(failures, fmt.Sprintf("the client %s, want the completion taken", outcome))
	} else {
		stands := l.phaseAfterWait(issue.key, phase.Testing)
		l.note("the daemon took the completion; %s stands in %s", issue.key, stands)
		if stands != phase.Testing {
			failures = append(failures, fmt.Sprintf("%s stands in %s after the completion was taken, want testing", issue.key, stands))
		}
	}
	if len(failures) > 0 {
		t.Fatal(strings.Join(failures, "; "))
	}
}

// mergeIntoAnotherIssue is arm two, on the second issue, whose pull request merged into the fourth
// issue's branch, which is no merge of the second issue, and whose own branch stays on origin at
// the merged head. Once its task starts again and the branch row has settled, that branch still
// stands at the head. The implementer stands on it and completes through the plugin's code with a
// report naming it: the completion carries that head, and the daemon refuses it
// 409 HANDOFF_NO_PULL_REQUEST, the issue staying in implementing.
func (l *issueBranchAfterMergeLive) mergeIntoAnotherIssue() {
	t := l.t
	issue, carrier := l.issues[1], l.issues[3]
	l.on(issue.key)
	merged, branch := l.merges[issue.key], claim.IssueBranch(issue.key)
	l.note("before the boot: %s's pull request #%d merged into %s at head %s as the merge commit %s, %s kept on origin at %s; the record holds #%d merged into %s's branch (MergedIntoIssueBase)",
		issue.key, issue.number, merged.base, merged.head, merged.mergeSHA, branch, merged.head, issue.number, carrier.key)
	implementer := l.startTask()
	tip := l.origin.Head(t, branch)
	l.note("%s's plan given and its gate opened; the implementer's task delivered and no issue_branch row of %s unfinished; origin's branches: %s",
		issue.key, issue.key, l.originBranches())
	workspace := l.workspace(issue.key)
	l.fixture.Run(workspace, "jj", "-R", workspace, "git", "fetch")
	l.fixture.Run(workspace, "jj", "-R", workspace, "new", branch+"@origin")
	report := string(headBody(issue.key, "implement", merged.head))
	l.note("workspace %s, a colocated clone of origin, stands on @- %s after jj git fetch and jj new %s@origin; the implement report names head %s",
		workspace, l.standing(workspace), branch, merged.head)
	outcome, line := l.completeAsPlugin(implementer, workspace, report)
	l.note("issue-branch-after-merge.ts as %s printed %s", implementer.session, line)
	stands := l.holdsIn(issue.key, phase.Implementing)
	l.note("%s stands in %s for %s after the answer", issue.key, stands, liveSettle)
	var failures []string
	if tip != merged.head {
		failures = append(failures, fmt.Sprintf("origin holds %s at %q once the branch row settled, want it still at the merged head %s", branch, tip, merged.head))
	}
	if err := reportsAt(outcome, merged.head, report); err != nil {
		failures = append(failures, err.Error())
	}
	if err := refused(outcome.clientOutcome, http.StatusConflict, "HANDOFF_NO_PULL_REQUEST"); err != nil {
		failures = append(failures, err.Error())
	}
	if stands != phase.Implementing {
		failures = append(failures, fmt.Sprintf("%s moved to %s after the answer, want it to stay in implementing", issue.key, stands))
	}
	if len(failures) > 0 {
		t.Fatal(strings.Join(failures, "; "))
	}
}

// nextChange is arm three, on the third issue, at the start of a next change after its pull request
// merged into main and GitHub deleted its branch. Once the change's task starts and the branch row
// has settled, origin holds the branch at the head of the base the merge went into, main, read at
// that moment.
func (l *issueBranchAfterMergeLive) nextChange() {
	t := l.t
	issue := l.issues[2]
	l.on(issue.key)
	merged, branch := l.merges[issue.key], claim.IssueBranch(issue.key)
	l.note("before the boot: %s's pull request #%d squash-merged into %s at head %s as %s, %s deleted on origin; the record holds %s at generation 2, its next change open there, starting from #%d merged into %s at %s, the merge snapshot naming that merge, and no pull request row",
		issue.key, issue.number, merged.base, merged.head, merged.mergeSHA, branch, issue.key, issue.number, merged.base, merged.head)
	l.givePlan(afterMergePlan...)
	spec := l.specs[issue.key]
	l.person(http.MethodPost, "/api/v1/artifacts/"+spec+"/reviews", map[string]any{"state": "approved"}, http.StatusCreated, nil)
	status, body := l.d.request(http.MethodPost, "/legion/v1/gates/register", map[string]any{
		"grantId": l.worker(claim.RoleArchitect).grant(), "issue": issue.key, "artifactId": spec, "version": 1}, false)
	if status != http.StatusOK {
		t.Fatalf("register_gate for the next change of %s = %d %s, want 200", issue.key, status, body)
	}
	var first phase.Phase
	testwait.WithinPolling(t, stepRecordsWait, 100*time.Millisecond, issue.key+" to leave admitted with its earlier start", func() bool {
		first = l.d.state().Issues[issue.key].Phase
		return first != "" && first != phase.Admitted
	})
	if first != phase.Implementing {
		t.Fatalf("%s's gate opened and its first step is %s, want %s", issue.key, first, phase.Implementing)
	}
	l.takeImplementer()
	start := readIssue(t, l.st.Pool(), issue.key).WorkStart
	if start == nil || start.Generation != 1 || start.ReportedByArchitect() {
		t.Fatalf("next change has work-start receipt %+v, want the seeded generation-1 receipt", start)
	}
	tip, base := l.origin.Head(t, branch), l.origin.Head(t, merged.base)
	l.note("%s's plan given and its gate opened at generation %d; the implementer's task delivered and no issue_branch row of %s unfinished; origin's branches: %s; the base %s's head %s",
		issue.key, l.d.state().Issues[issue.key].Generation, issue.key, l.originBranches(), merged.base, base)
	if tip == "" || tip != base {
		t.Fatalf("origin holds %s at %q once the branch row settled, want it at %s's head %s (the merged head is %s)", branch, tip, merged.base, base, merged.head)
	}
}

// startTask gives the walk's issue its plan (afterMergePlan) and opens its gate, which starts its
// task: the first step's start queues the issue's branch row, and the implementer's start waits
// for it. It returns once the branch row has settled: the implementer's task delivered (take) and
// no issue_branch row of the issue unfinished in the outbox. It answers the implementer.
func (l *issueBranchAfterMergeLive) startTask() *stepClaimant {
	l.t.Helper()
	artifact := l.document("plan.md", planOfTask("default", afterMergePlan...))
	if status, body := l.registerPlan(artifact, 1); status != http.StatusOK {
		l.t.Fatalf("register the default task's plan for %s: %d %s", l.key, status, body)
	}
	l.openGate(phase.Implementing)
	return l.takeImplementer()
}

func (l *issueBranchAfterMergeLive) takeImplementer() *stepClaimant {
	l.t.Helper()
	implementer := l.worker(claim.RoleImplementer)
	implementer.take()
	testwait.WithinPolling(l.t, stepRecordsWait, 100*time.Millisecond, "no unfinished issue_branch row of "+l.key, func() bool {
		return l.unfinishedRows(record.OutboxKindIssueBranch) == 0
	})
	return implementer
}

// workspace is the implementer's workspace of issue: a colocated jj clone of origin, made by the
// real jj under an environment of the test's own (fixturegit.Isolated), at the canonical location
// workspace.Location gives the issue in its own temporary state directory.
func (l *issueBranchAfterMergeLive) workspace(issue string) string {
	l.t.Helper()
	state := l.t.TempDir()
	located, err := workspace.Location(state, ghrepo.MustParse(liveRepo), issue)
	if err != nil {
		l.t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Dir(located.Dir), 0o755); err != nil {
		l.t.Fatal(err)
	}
	l.fixture.Run(state, "jj", "git", "clone", "--colocate", l.origin.Dir(), located.Dir)
	return located.Dir
}

// standOnMergedHead stands workspace on head, the merged head of issue's pull request, as the
// plugin tells an implementer whose branch GitHub deleted (findHandoffReport): the head fetched
// into a local tag, the fetch imported, and a new working copy on it, so `@-` is head.
func (l *issueBranchAfterMergeLive) standOnMergedHead(workspace, issue, head string) {
	l.t.Helper()
	l.fixture.Run(workspace, "git", "-C", workspace, "fetch", "origin", "+"+head+":refs/tags/legion-merged/"+issue)
	l.fixture.Run(workspace, "jj", "-R", workspace, "git", "import")
	l.fixture.Run(workspace, "jj", "-R", workspace, "new", head)
}

// standing is the commit workspace stands on, `@-`.
func (l *issueBranchAfterMergeLive) standing(workspace string) string {
	l.t.Helper()
	return strings.TrimSpace(l.fixture.Out(workspace, "jj", "-R", workspace, "log", "-r", "@-", "--no-graph", "-T", "commit_id"))
}

// originBranches is each branch origin holds with its commit, as git reads them in the bare
// repository.
func (l *issueBranchAfterMergeLive) originBranches() string {
	l.t.Helper()
	refs := l.fixture.Run(l.origin.Dir(), "git", "for-each-ref", "--format=%(refname:short) %(objectname)", "refs/heads/")
	return strings.ReplaceAll(refs, "\n", ", ")
}

// completeAsPlugin runs issue-branch-after-merge.ts under bun as c's session, in the shell an omp
// session runs a program of its pane's in (cliShell), with the issue and the workspace a pane
// carries (LEGION_ISSUE, LEGION_WORKSPACE): the `legion` tool's handoff_complete with report as
// the plugin makes it. It answers what the script printed, decoded and as the line it printed.
func (l *issueBranchAfterMergeLive) completeAsPlugin(c *stepClaimant, workspace, report string) (afterMergeOutcome, string) {
	t := l.t
	t.Helper()
	request, err := json.Marshal(map[string]any{
		"daemon": l.d.base,
		"claim": map[string]any{"sessionID": c.session, "tree": c.tree, "issue": c.issue, "role": string(c.role), "secret": c.secret,
			"claimToken": string(c.token), "generation": lastLaunch(t, l.rt, c.token).Generation},
		"summary": "the change, at the head its report names",
		"report":  report,
	})
	if err != nil {
		t.Fatal(err)
	}
	shell := cliShell{t: t, dir: l.shell, session: c.session, base: l.dispatch.base, token: l.dispatch.token}
	out, code := shell.bun([]string{"LEGION_ISSUE=" + c.issue, "LEGION_WORKSPACE=" + workspace, afterMergeRequestEnv + "=" + string(request)},
		filepath.Join(l.root, "scripts", "e2e", "issue-branch-after-merge.ts"))
	var line string
	for _, printed := range strings.Split(string(out.stdout), "\n") {
		if printed = strings.TrimSpace(printed); strings.HasPrefix(printed, "{") {
			line = printed
		}
	}
	if code != 0 || line == "" {
		t.Fatalf("issue-branch-after-merge.ts as %s exited %d: stdout %q, stderr %q", c.session, code, out.stdout, out.stderr)
	}
	var outcome afterMergeOutcome
	if err := json.Unmarshal([]byte(line), &outcome); err != nil {
		t.Fatalf("decode what issue-branch-after-merge.ts printed, %q: %v (stderr %q)", line, err, out.stderr)
	}
	return outcome, line
}

// reportsAt is nil when outcome's completion, the one the real reporter built, carries head as its
// commit beside report.
func reportsAt(outcome afterMergeOutcome, head, report string) error {
	built := outcome.Report
	if built == nil {
		return fmt.Errorf("the reporter built no completion, refusing: %s", outcome.ReportError)
	}
	if built.Commit == nil || *built.Commit != head || built.Report == nil || *built.Report != report {
		printed, _ := json.Marshal(built)
		return fmt.Errorf("the reporter built %s, want commit %s beside the report %q", printed, head, report)
	}
	return nil
}

// phaseAfterWait waits until key stands in want, and answers the phase it stands in at the wait's
// end: want, or the last other phase it read.
func (l *issueBranchAfterMergeLive) phaseAfterWait(key string, want phase.Phase) phase.Phase {
	var stands phase.Phase
	testwait.Holds(stepRecordsWait, 100*time.Millisecond, func() bool {
		stands = l.d.state().Issues[key].Phase
		return stands == want
	})
	return stands
}

// holdsIn watches key for liveSettle, and answers want where it stood in want throughout, or the
// first other phase it read.
func (l *issueBranchAfterMergeLive) holdsIn(key string, want phase.Phase) phase.Phase {
	for deadline := time.Now().Add(liveSettle); time.Now().Before(deadline); time.Sleep(200 * time.Millisecond) {
		if stands := l.d.state().Issues[key].Phase; stands != want {
			return stands
		}
	}
	return want
}

// check is ownerStepsLive's check: `== <name>`, the notes of what the arm drove and read back, and
// `ok <name>` or `FAIL <name>`.
func (l *issueBranchAfterMergeLive) check(name string, body func()) {
	(&ownerStepsLive{ownerStepsRig: l.ownerStepsRig}).check(name, body)
}
