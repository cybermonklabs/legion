//go:build e2e

// This proof distinguishes completion after an issue's own merge from completion after a merge
// into another issue. It also checks that the implementer's next-change task names the previous
// merge even though its branch is missing. The script runs the real reporter in a colocated jj
// clone to check what it sends to the daemon.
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
	"github.com/sjawhar/legion/daemon/internal/githubrest"
	"github.com/sjawhar/legion/daemon/internal/githubtest"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/procgroup"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/record/recordtest"
	"github.com/sjawhar/legion/daemon/internal/shimwire"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/testwait"
	"github.com/sjawhar/legion/daemon/internal/workspace"
)

// afterMergePlan is the plan each arm's issue is given: one task a, the implementer then the
// tester, so an implementer's completion the daemon takes moves the issue into testing.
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

// TestIssueBranchAfterMergeLive boots one daemon over fixtures for merges into main and into
// another issue's branch, and for a new change after a merge into main.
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

// An own-merge retry must not be told to recreate the deleted branch. The reporter must accept
// the merged head while that branch is absent on origin.
func (l *issueBranchAfterMergeLive) ownMerge() {
	t := l.t
	issue := l.issues[0]
	l.on(issue.key)
	merged, branch := l.merges[issue.key], claim.IssueBranch(issue.key)
	l.note("before the boot: %s's pull request #%d squash-merged into main at head %s as %s, %s deleted on origin with refs/pull/%d/head at %s; the record holds #%d merged into main, into no other issue's branch",
		issue.key, issue.number, merged.head, merged.mergeSHA, branch, issue.number, merged.head, issue.number)
	implementer, prompt := l.startTask()
	tip := l.origin.Head(t, branch)
	l.note("%s's implementer took its task; origin's branches: %s", issue.key, l.originBranches())
	workspace := l.workspace(issue.key)
	l.standOnMergedHead(workspace, workspace, issue.key, merged.head)
	report := string(headBody(issue.key, "implement", merged.head))
	l.fixture.Run(workspace, "jj", "-R", workspace, "git", "fetch")
	l.note("workspace %s, a colocated clone of origin, stands on @- %s after the fetch of the merged head into a tag, jj git import and jj new; the implement report names head %s; jj git fetch run",
		workspace, l.standing(workspace), merged.head)
	outcome, line := l.completeAsPlugin(implementer, workspace, report)
	l.note("issue-branch-after-merge.ts as %s printed %s", implementer.session, line)
	var failures []string
	if tip != "" {
		failures = append(failures, fmt.Sprintf("origin holds %s at %s after the implementer took its task, want no such branch", branch, tip))
	}
	command := "legion working-copy --branch " + branch
	for _, line := range strings.Split(prompt.Message, "\n") {
		if strings.Contains(line, command+" --from ") || strings.Contains(line, command+" --base ") {
			failures = append(failures, fmt.Sprintf("the delivered retry brief offers to recreate deleted ref refs/heads/%s: %s", branch, line))
		}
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

// Merging into another issue does not make that merge a completion of this issue.
func (l *issueBranchAfterMergeLive) mergeIntoAnotherIssue() {
	t := l.t
	issue, carrier := l.issues[1], l.issues[3]
	l.on(issue.key)
	merged, branch := l.merges[issue.key], claim.IssueBranch(issue.key)
	l.note("before the boot: %s's pull request #%d merged into %s at head %s as the merge commit %s, %s kept on origin at %s; the record holds #%d merged into %s's branch (MergedIntoIssueBase)",
		issue.key, issue.number, merged.base, merged.head, merged.mergeSHA, branch, merged.head, issue.number, carrier.key)
	implementer, prompt := l.startTask()
	tip := l.origin.Head(t, branch)
	l.note("%s's implementer took its task; origin's branches: %s", issue.key, l.originBranches())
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
		failures = append(failures, fmt.Sprintf("origin holds %s at %q after the implementer took its task, want it still at %s", branch, tip, merged.head))
	}
	if command := "legion working-copy --branch " + branch + " --from "; !strings.Contains(prompt.Message, command) {
		failures = append(failures, fmt.Sprintf("the delivered brief for a merge into another issue has no branch preparation %q", command))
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

// The next-change prompt gives the implementer enough information to prepare its own branch.
func (l *issueBranchAfterMergeLive) nextChange() {
	t := l.t
	issue := l.issues[2]
	l.on(issue.key)
	merged, branch := l.merges[issue.key], claim.IssueBranch(issue.key)
	l.note("before the boot: %s's pull request #%d squash-merged into %s at head %s as %s, %s deleted on origin; the record holds %s at generation 2, its next change open there, starting from #%d merged into %s at %s, the merge snapshot naming that merge, and no pull request row",
		issue.key, issue.number, merged.base, merged.head, merged.mergeSHA, branch, issue.key, issue.number, merged.base, merged.head)
	_, prompt := l.startTask()
	start := fmt.Sprintf("legion working-copy --branch %s --base %s --merged-head %s", branch, merged.base, merged.head)
	if !strings.Contains(prompt.Message, start) {
		t.Fatalf("%s's next-change task is %q, want the working-copy start `%s`", issue.key, prompt.Message, start)
	}
	if state := l.d.state().Issues[issue.key]; state.Generation != 2 || state.Phase != phase.Implementing {
		t.Fatalf("%s is in %s at generation %d, want implementing at generation 2", issue.key, state.Phase, state.Generation)
	}
	if tip := l.origin.Head(t, branch); tip != "" {
		t.Fatalf("origin holds %s at %s before the agent prepares it, want no branch", branch, tip)
	}
	ws := l.nextChangeWorkspace(issue.key)
	l.standOnMergedHead(ws.Dir, ws.Clone, issue.key, merged.head)
	if parent := l.standing(ws.Dir); parent != merged.head {
		t.Fatalf("the working copy stands on %s before preparation, want the previous pull request's head %s", parent, merged.head)
	}
	base := l.origin.Head(t, merged.base)
	ctx, cancel := context.WithTimeout(t.Context(), time.Minute)
	defer cancel()
	began := time.Now()
	run := func(args ...string) (string, error) {
		return workspace.RunCommand(ctx, procgroup.NoReaper, time.Minute, began, l.fixture.Env, ws.Dir, nil, args)
	}
	// Stand in for the role's authenticated gh command with the existing GitHub fixture.
	roleGitHub := githubrest.Client{API: l.github.url, Token: "fixture-implementer"}
	create := func(repo, ref, commit string) (bool, error) {
		return false, roleGitHub.Post(ctx, "/repos/"+repo+"/git/refs", map[string]string{"ref": ref, "sha": commit}, nil)
	}
	preparation := workspace.WorkingCopyStart{Branch: branch, Base: merged.base, MergedHead: merged.head}
	started, err := preparation.Prepare(run, create, "git", "jj", ws.Dir)
	if head := l.standing(ws.Dir); err != nil || !started.Moved || started.At != base || head != base {
		t.Fatalf("the agent's next-change checkout = %+v, %v; its parent is %s, want %s's head %s", started, err, head, merged.base, base)
	}
	if tip := l.origin.Head(t, branch); tip != base {
		t.Fatalf("origin holds %s at %q after the agent prepares it, want %s", branch, tip, base)
	}
}

func (l *issueBranchAfterMergeLive) startTask() (*stepClaimant, shimwire.Prompt) {
	l.t.Helper()
	l.givePlan(afterMergePlan...)
	l.openGate(phase.Implementing)
	implementer := l.worker(claim.RoleImplementer)
	return implementer, implementer.take()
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

// nextChangeWorkspace uses the shared clone layout required by branch preparation.
func (l *issueBranchAfterMergeLive) nextChangeWorkspace(issue string) workspace.Workspace {
	t := l.t
	t.Helper()
	state := t.TempDir()
	located, err := workspace.Location(state, ghrepo.MustParse(liveRepo), issue)
	if err != nil {
		t.Fatal(err)
	}
	for _, dir := range []string{filepath.Dir(located.Clone), filepath.Dir(located.Dir)} {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	l.fixture.Run(state, "jj", "git", "clone", "--colocate", l.origin.Dir(), located.Clone)
	// Keep the origin's repository identity but send Git traffic to the test's bare repository.
	url := workspace.GitHubURL(located.Repo)
	l.fixture.Run(located.Clone, "git", "config", "url."+l.origin.Dir()+".insteadOf", url)
	l.fixture.Run(located.Clone, "git", "config", "remote.origin.url", url)
	l.fixture.Run(located.Clone, "jj", "workspace", "add", "--name", filepath.Base(located.Dir), located.Dir)
	return located
}

// standOnMergedHead stands workspace on head, the merged head of issue's pull request, as the
// plugin tells an implementer whose branch GitHub deleted (findHandoffReport): the head fetched
// into a local tag, the fetch imported, and a new working copy on it, so `@-` is head.
func (l *issueBranchAfterMergeLive) standOnMergedHead(workspace, clone, issue, head string) {
	l.t.Helper()
	l.fixture.Run(clone, "git", "fetch", "origin", "+"+head+":refs/tags/legion-merged/"+issue)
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
