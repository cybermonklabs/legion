//go:build e2e

package daemon

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/sjawhar/envoy/dispatchwire/report"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/fixturegit"
	"github.com/sjawhar/legion/daemon/internal/ghrepo"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/testwait"
	"github.com/sjawhar/legion/daemon/internal/workspace"
)

//nolint:paralleltest // The live driver supplies a private evidence directory and worker environment.
func TestNativeNextChangeWorkspaceEmitsNoRefusalNotice(t *testing.T) {
	if os.Getenv("ISSUE_BRANCH_AFTER_MERGE_LIVE") != "1" {
		t.Skip("run scripts/e2e/issue-branch-after-merge.sh")
	}
	t.Setenv("LEGION_E2E_CAPTURE_TASK_PROMPT", "1")
	f := newComposedOutside(t, "issue-branch-after-merge")
	issue := f.issue(f.home, "Continue after protected delivery", "backlog", "")
	readNotices := captureNextChangeWorkspaceNotices(t, f.home.pool, issue.Key)
	listener := f.deliveryListener()
	f.workerRuntimes[f.home].ScriptPodRepository(f.home.architectToken(issue.Key), composedSourceRepo)
	f.home.boot()
	f.admitWithApprovedSpec(f.home, issue)
	approved := f.home.issue(issue.Key)
	team := f.planTeam(f.home, issue.Key)
	branch := claim.IssueBranch(issue.Key)
	pull := f.openDeliveryPull(listener, issue.Key, branch, "main")
	git := fixturegit.Isolated(t, t.TempDir()).With("GIT_ALLOW_PROTOCOL=file")
	sideBranch := branch + ".side"
	git.Run(f.gitHome.Dir(), "git", "update-ref", "refs/heads/"+sideBranch, pull.head, "")
	decoy := f.openDeliveryPull(listener, issue.Key, sideBranch, "main")
	testwait.Eventually(t, "Dispatch to credit both open pulls to the original issue", func() bool {
		type creditedPull struct {
			Repo   string `json:"repo"`
			Number int    `json:"number"`
			State  string `json:"state"`
		}
		var page struct {
			Items []creditedPull `json:"items"`
		}
		body := f.call("open-pulls", http.MethodGet, "/api/v2/issues/"+issue.Key+"/pull-requests", nil, http.StatusOK)
		if err := json.Unmarshal(body, &page); err != nil {
			t.Fatal(err)
		}
		return slices.Contains(page.Items, creditedPull{Repo: composedSourceRepo, Number: pull.number, State: "open"}) &&
			slices.Contains(page.Items, creditedPull{Repo: composedSourceRepo, Number: decoy.number, State: "open"})
	})

	implementation := composedOutsideTask("work")
	implementation["repository"], implementation["pull_request"], implementation["merges"] = composedSourceRepo, pull.number, true
	side := composedOutsideTask("side", "work")
	side["repository"], side["pull_request"], side["merges"] = composedSourceRepo, decoy.number, true
	review := composedTaskAs("review", "reviewer")
	review["attests"] = []string{"work"}
	markdown := composedPlanMarkdown("work", "side", "review")
	artifact := f.publishPlan("first-plan", team, issue.Key, markdown)
	f.selectAs("select-original-plan", team, issue.Key, uuid.NewString(),
		composedPlanBody("owner", artifact, 1, implementation, side, review), http.StatusOK)
	worker := f.worker(f.home, issue.Key, claim.RoleImplementer)
	f.assertStart(worker, issue.Key, f.workflow("original-work", issue.Key).slot(t, "work"))
	work := f.report(worker, report.Facts{Summary: "Deliver the change", Commit: pull.head, Body: `{}`, PullRequest: pull.result()})
	reviewer := f.worker(f.home, issue.Key, claim.RoleReviewer)
	f.assertStart(reviewer, issue.Key, f.workflow("original-review", issue.Key).slot(t, "review"))

	squash := squashForRow1180NextChange(t, f, listener, git, pull)
	readWorkflow := func(label string) dispatch.WorkflowSnapshot {
		var snapshot dispatch.WorkflowSnapshot
		body := f.call(label, http.MethodGet, "/api/v2/issues/"+issue.Key+"/workflow", nil, http.StatusOK)
		if err := json.Unmarshal(body, &snapshot); err != nil || snapshot.Issue != issue.Key {
			t.Fatalf("read workflow for %s: %v, %s", issue.Key, err, body)
		}
		return snapshot
	}
	testwait.Eventually(t, "the exact implementation to stand as delivered", func() bool {
		return slices.ContainsFunc(readWorkflow("protected-delivery").Attempts, func(a dispatch.WorkflowAttempt) bool {
			return a.ID == work.Run && a.Delivered && a.Report != nil && a.Report.ID == work.ID
		})
	})

	sideWorker := f.worker(f.home, issue.Key, claim.RoleImplementer, worker.start.Claim)
	f.assertStart(sideWorker, issue.Key, f.workflow("side-work", issue.Key).slot(t, "side"))
	sideReport := f.report(sideWorker, report.Facts{Summary: "Deliver independent work", Commit: decoy.head, Body: `{}`, PullRequest: decoy.result()})
	later := f.landDeliveryPull(listener, "unrelated-merge", decoy, true)
	if later.Merge == squash || later.Merge == pull.head || f.gitHome.Head(t, branch) != pull.head {
		t.Fatalf("want main advanced independently of the first merge and origin/%s still at %s", branch, pull.head)
	}
	failure := f.report(reviewer, report.Facts{Summary: "Delivered work needs a correction", Commit: pull.head, Verdict: "fail",
		FailedTasks: []string{"work"}, Body: `{}`})
	before := readWorkflow("defect-on-original-attempt")
	if !slices.ContainsFunc(before.PullRequests, func(p dispatch.WorkflowPull) bool {
		return p.Repository == composedSourceRepo && p.Number == decoy.number && p.Protected && p.Merge == later.Merge
	}) {
		t.Fatalf("the later unrelated merge is missing from the same issue's workflow: %+v", before.PullRequests)
	}
	if !before.Approval.Approved || !slices.ContainsFunc(before.Approval.Cited, func(input dispatch.WorkflowApprovalInput) bool {
		return input.ArtifactID == approved.PrimaryArtifactID && input.Version > 0 && input.Approved
	}) {
		t.Fatalf("the original issue's approved spec is missing from its workflow: %+v", before.Approval)
	}
	if !slices.ContainsFunc(before.Defects, func(d dispatch.WorkflowDefect) bool {
		return d.Attempt == work.Run && d.Receipt == failure.ID
	}) {
		t.Fatalf("the late failure %s did not record a defect on delivered attempt %s: %+v", failure.ID, work.Run, before.Defects)
	}
	for _, receipt := range []report.Receipt{work, sideReport, failure} {
		if !slices.ContainsFunc(before.Attempts, func(a dispatch.WorkflowAttempt) bool {
			return a.ID == receipt.Run && a.Report != nil && a.Report.ID == receipt.ID && (a.Delivered || a.PassStands)
		}) {
			t.Fatalf("the current change still owes work for attempt %s at receipt %s", receipt.Run, receipt.ID)
		}
	}

	remedy := composedOutsideTask("next")
	remedy["fixes_defect"] = failure.ID
	markdown += fmt.Sprintf(":::plan_task{#next role=\"implementer\" fixes_defect=\"%s\"}\nCorrect the delivered change.\n:::\n", failure.ID)
	if nextArtifact := f.publishPlan("next-plan", team, issue.Key, markdown); nextArtifact != artifact {
		t.Fatalf("the next change used a different plan document: %s, want %s", nextArtifact, artifact)
	}
	plan := uuid.NewString()
	f.selectAs("authorize-next-change", team, issue.Key, plan,
		composedPlanBody("owner", artifact, 2, implementation, side, review, remedy), http.StatusOK)
	next := f.worker(f.home, issue.Key, claim.RoleImplementer, worker.start.Claim, sideWorker.start.Claim)
	f.assertStart(next, issue.Key, f.workflow("next-change-launch", issue.Key).slot(t, "next"))
	after := readWorkflow("authorized-next-change")
	if next.start.Attempt == work.Run || next.start.Issue != issue.Key || next.start.TeamIssue != issue.Key {
		t.Fatalf("next-change attempt %s ran on %s under %s, want a new attempt on %s distinct from %s",
			next.start.Attempt, next.start.Issue, next.start.TeamIssue, issue.Key, work.Run)
	}
	if after.Plan == nil || after.Plan.ID != plan || after.Plan.ArtifactID == nil || *after.Plan.ArtifactID != artifact ||
		after.Plan.Version == nil || *after.Plan.Version != 2 {
		t.Fatalf("selected plan = %+v, want plan %s and version 2 of %s", after.Plan, plan, artifact)
	}
	attempt, found := taskAttemptOf(after, next.start.Attempt)
	if !found || !attempt.Current || attempt.TaskKey != next.start.Task || attempt.PlanID != plan || attempt.PlanVersion != 2 ||
		attempt.Definition.FixesDefect != failure.ID {
		t.Fatalf("Dispatch attempt %s = %+v, want current task %s on plan %s version 2 for defect receipt %s",
			next.start.Attempt, attempt, next.start.Task, plan, failure.ID)
	}
	if !slices.ContainsFunc(attempt.Launches, func(launch dispatch.WorkflowLaunch) bool {
		return launch.Number == next.start.Launch && launch.Session == next.start.Session &&
			!launch.Retired && launch.ReportWriteRoute == report.DurableWriteRoute
	}) {
		t.Fatalf("Dispatch launches for %s = %+v, want launch %d under %s with the durable report route",
			attempt.ID, attempt.Launches, next.start.Launch, next.start.Session)
	}
	if next.start.BindingID == "" || next.start.BindingID != next.start.Delivery {
		t.Fatalf("the authorized prompt for %s/%d carried binding %q with delivery %q",
			attempt.ID, next.start.Launch, next.start.BindingID, next.start.Delivery)
	}
	prior, found := taskAttemptOf(after, work.Run)
	if !found || !prior.Delivered || prior.Report == nil || prior.Report.ID != work.ID || prior.Report.Commit != pull.head ||
		!prior.Report.ForLaunch(issue.Key, work.Run, worker.start.Launch, worker.start.Session) {
		t.Fatalf("original attempt %s: delivered=%t, receipt=%+v, want delivered with receipt %s at %s from launch %d under %s",
			work.Run, prior.Delivered, prior.Report, work.ID, pull.head, worker.start.Launch, worker.start.Session)
	}
	if !slices.ContainsFunc(after.PullRequests, func(p dispatch.WorkflowPull) bool {
		return p.Repository == composedSourceRepo && p.Number == pull.number && p.State == "merged" && p.Protected &&
			p.Head == pull.head && p.Merge == squash && p.Base == pull.base
	}) {
		t.Fatalf("protected pull %s#%d at head %s, squash %s and base %s is missing after the next change: %+v",
			composedSourceRepo, pull.number, pull.head, squash, pull.base, after.PullRequests)
	}
	t.Logf("plan %s version 2 authorized task %s, attempt %s, launch %d under %s and preserved delivered receipt %s for %s#%d at %s (squash %s)",
		plan, attempt.TaskKey, attempt.ID, next.start.Launch, next.start.Session, work.ID, composedSourceRepo, pull.number, pull.head, squash)
	if current := f.home.issue(issue.Key); !sameComposedParent(current.Parent, approved.Parent) ||
		current.PrimaryArtifactID != approved.PrimaryArtifactID || !after.Approval.Approved ||
		!slices.Equal(after.Approval.Cited, before.Approval.Cited) {
		t.Fatalf("the new task changed the issue's parent or approved spec: %+v, %+v", current, after.Approval)
	}
	composedCapture(t, "next-change-prompt.json", map[string]any{"issue": issue.Key, "attempt": next.start.Attempt, "prompt": next.start.Prompt})
	if !strings.Contains(next.start.Prompt, issue.Key) {
		t.Fatalf("the delivered next-change brief did not name %s: %q", issue.Key, next.start.Prompt)
	}
	branch, base, head := row1180MergeFromPrompt(t, f, next.start.Prompt, pull, decoy, squash)
	if tip := f.gitHome.Head(t, branch); tip != head {
		t.Fatalf("the launch changed origin/%s to %s before the worker ran the command, want %s", branch, tip, head)
	}
	binary := buildLegion(t)
	for _, name := range []string{"prior-head", "deleted-branch"} {
		t.Run(name, func(t *testing.T) {
			checkRow1180WorkingCopy(t, f.gitHome.Dir(), binary, issue.Key, branch, base, head, squash, later.Merge, name)
		})
	}
	f.finish([]composedWorkerStart{worker.start, sideWorker.start, reviewer.start, next.start}, []report.Receipt{work, sideReport, failure})
	readNotices()
}

func captureNextChangeWorkspaceNotices(t *testing.T, pool *store.Pool, issue string) func() {
	t.Helper()
	ctx := t.Context()
	for _, statement := range []string{
		`create table row_1180_outbox (row_id bigint not null, issue text not null, kind text not null, notice_kind text)`,
		`create function row_1180_capture_outbox() returns trigger language plpgsql as $$
		begin
			insert into row_1180_outbox values (new.id, new.issue, new.kind, new.payload::jsonb->>'kind');
			return new;
		end $$`,
		`create trigger row_1180_capture_outbox after insert or update of kind, payload on outbox
		for each row execute function row_1180_capture_outbox()`,
	} {
		if _, err := pool.Exec(ctx, statement); err != nil {
			t.Fatalf("install the observation of workspace notices: %v", err)
		}
	}
	const read = `select count(distinct row_id),
		coalesce(array_agg(distinct row_id order by row_id) filter
		(where kind in ('notice', 'controller_notice') and notice_kind = 'next-change-workspace'), array[]::bigint[])
		from row_1180_outbox where issue = $1`
	var planted int64
	rollback := errors.New("discard the planted workspace notice")
	err := store.Transact(ctx, pool, func(ctx context.Context, tx pgx.Tx) error {
		records := record.NewStore()
		for _, kind := range []record.NoticeKind{"next-change", "next-change-workspace"} {
			row, err := record.NewOutboxRow(issue, record.Notice{Kind: kind, Role: claim.RoleArchitect,
				Phase: phase.Implementing, Reason: "The fixture exercises the workspace notice observer."}, time.Now())
			if err != nil {
				return err
			}
			id, err := records.EnqueueID(ctx, tx, row)
			if err != nil {
				return err
			}
			if kind == "next-change-workspace" {
				planted = id
			}
		}
		var rows int
		var notices []int64
		if err := tx.QueryRow(ctx, read, issue).Scan(&rows, &notices); err != nil {
			return err
		}
		if planted == 0 || rows != 2 || !slices.Equal(notices, []int64{planted}) {
			return fmt.Errorf("the notice observer read %d rows with workspace notices %v, want two rows and only %d", rows, notices, planted)
		}
		return rollback
	})
	if !errors.Is(err, rollback) {
		t.Fatalf("confirm the notice observer detects its planted row during the original issue's transaction: %v", err)
	}
	return func() {
		t.Helper()
		var rows int
		var notices []int64
		if err := pool.QueryRow(ctx, read, issue).Scan(&rows, &notices); err != nil {
			t.Fatalf("read notice effects of %s: %v", issue, err)
		}
		if rows == 0 || len(notices) != 0 {
			t.Fatalf("observed %d outbox rows for issue %s and workspace notices %v; want real rows and no workspace notice", rows, issue, notices)
		}
		composedCapture(t, "next-change-workspace-notices.json", map[string]any{
			"issue": issue, "committed_outbox_rows": rows, "next_change_workspace_notice_ids": notices,
			"planted_notice_row_id": planted, "planted_notice_rolled_back": true,
		})
	}
}

func squashForRow1180NextChange(t *testing.T, f *composedOutside, listener *statesListener, git fixturegit.Runner, pull composedPull) string {
	t.Helper()
	origin := f.gitHome.Dir()
	before := f.gitHome.Head(t, pull.base)
	squash := git.Run(origin, "git", "commit-tree", pull.head+"^{tree}", "-p", before, "-m", fmt.Sprintf("Squash pull request #%d", pull.number))
	git.Run(origin, "git", "update-ref", "refs/heads/"+pull.base, squash, before)
	if squash == pull.head || f.gitHome.Head(t, pull.base) != squash {
		t.Fatalf("protecting %s did not create a distinct squash of %s: %s", pull.base, pull.head, squash)
	}
	object := maps.Clone(pull.object)
	now := time.Now().UTC().Format(time.RFC3339Nano)
	object["state"], object["merged"], object["merge_commit_sha"] = "closed", true, squash
	object["merged_at"], object["closed_at"], object["updated_at"] = now, now, now
	f.deliveryObservation(listener, "closed", pull, object)
	want := composedFinalization{Repository: composedSourceRepo, Number: pull.number, Head: pull.head,
		Merge: squash, State: "merged", Base: pull.base, Protected: true}
	testwait.Eventually(t, "Dispatch to publish the original issue's exact protected squash", func() bool {
		for _, event := range scratchEventsOf(t, f.board.base, pull.issue) {
			if event.Type != "pull_request.finalized" {
				continue
			}
			var got composedFinalization
			if err := json.Unmarshal(event.Payload, &got); err != nil {
				t.Fatal(err)
			}
			if got == want && event.ID > 0 && event.Actor == (scratchActor{Kind: "system", ID: "pull-request-finalized"}) {
				composedCapture(t, "prior-protected-merge.json", event)
				return true
			}
		}
		return false
	})
	return squash
}

var row1180NextChangePullLink = regexp.MustCompile(`\]\((https://github\.com/[A-Za-z0-9_.-]+/[A-Za-z0-9_.-]+/pull/[0-9]+)\)`)

func row1180MergeFromPrompt(t *testing.T, f *composedOutside, prompt string, pull, decoy composedPull, squash string) (branch, base, head string) {
	t.Helper()
	want := fmt.Sprintf("https://github.com/%s/pull/%d", composedSourceRepo, pull.number)
	unrelated := fmt.Sprintf("https://github.com/%s/pull/%d", composedSourceRepo, decoy.number)
	links := row1180NextChangePullLink.FindAllStringSubmatch(prompt, -1)
	if len(links) != 1 || links[0][1] != want || strings.Contains(prompt, unrelated) {
		t.Fatalf("earlier merge link in the delivered brief = %v, want only %s: %q", links, want, prompt)
	}
	target, err := url.Parse(links[0][1])
	if err != nil {
		t.Fatal(err)
	}
	apiPath := "/repos" + strings.Replace(target.Path, "/pull/", "/pulls/", 1)
	var record struct {
		Number int    `json:"number"`
		Merged bool   `json:"merged"`
		Merge  string `json:"merge_commit_sha"`
		Head   struct {
			Ref string `json:"ref"`
			SHA string `json:"sha"`
		} `json:"head"`
		Base struct {
			Ref string `json:"ref"`
		} `json:"base"`
	}
	status, body := dispatchAnswerWith(t, f.home.github, http.MethodGet, apiPath, nil, func(*http.Request) {})
	if err := json.Unmarshal(body, &record); status != http.StatusOK || err != nil || !record.Merged ||
		record.Number != pull.number || record.Merge != squash || record.Head.SHA != pull.head ||
		record.Head.Ref != pull.branch || record.Base.Ref != pull.base {
		t.Fatalf("the earlier merge link did not resolve to the witnessed head, branch and protected base: HTTP %d %s", status, body)
	}
	composedCapture(t, "resolved-prior-merge.json", json.RawMessage(body))
	return record.Head.Ref, record.Base.Ref, record.Head.SHA
}

func checkRow1180WorkingCopy(t *testing.T, sourceOrigin, binary, issue, branch, base, head, squash, liveBase, arm string) {
	t.Helper()
	root := t.TempDir()
	git := fixturegit.Isolated(t, t.TempDir()).With("GIT_ALLOW_PROTOCOL=file")
	remote := filepath.Join(root, "origin.git")
	git.Run(root, "git", "clone", "--bare", "--no-local", "file://"+sourceOrigin, remote)
	origin := "file://" + remote
	ref := "refs/heads/" + branch
	readTip := func() string {
		return git.Run(root, "git", "ls-remote", "--exit-code", "--refs", origin, ref)
	}
	if got := readTip(); got != head+"\t"+ref {
		t.Fatalf("the copied origin has %s, want %s at the prior head %s", got, ref, head)
	}
	deleted := arm == "deleted-branch"
	if deleted {
		git.Run(remote, "git", "update-ref", "-d", ref, head)
	}
	ws, err := workspace.Location(root, ghrepo.MustParse(composedSourceRepo), issue)
	if err != nil {
		t.Fatal(err)
	}
	for _, dir := range []string{filepath.Dir(ws.Clone), filepath.Dir(ws.Dir)} {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	githubURL := workspace.GitHubURL(ws.Repo)
	git.Run(root, "jj", "git", "clone", "--colocate", origin, ws.Clone)
	git.Run(ws.Clone, "git", "config", "url."+origin+".insteadOf", githubURL)
	git.Run(ws.Clone, "git", "config", "remote.origin.url", githubURL)
	git.Run(ws.Clone, "jj", "workspace", "add", "--name", filepath.Base(ws.Dir), "-r", head, ws.Dir)
	parent := func() string { return git.Run(ws.Dir, "jj", "log", "-r", "@-", "--no-graph", "-T", "commit_id") }
	if start := parent(); start != head {
		t.Fatalf("the workspace starts at %s, want the final reviewed head %s", start, head)
	}
	checkout := git.With("LEGION_WORKSPACE=" + ws.Dir)
	command := []string{binary, "working-copy", "--branch", branch, "--base", base, "--merged-head"}
	if deleted {
		bin := t.TempDir()
		gh := `#!/bin/sh
set -eu
test "$#" -eq 8
test "$1 $2 $3 $4" = "api -X POST repos/$ROW958_REPOSITORY/git/refs"
test "$5" = "-f"
test "$6" = "ref=$ROW958_REF"
test "$7" = "-f"
case "$8" in sha=*) ;; *) exit 3 ;; esac
exec git --git-dir="$ROW958_ORIGIN" update-ref "$ROW958_REF" "${8#sha=}" ""
`
		if err := os.WriteFile(filepath.Join(bin, "gh"), []byte(gh), 0o700); err != nil {
			t.Fatal(err)
		}
		checkout = checkout.With("PATH="+bin+string(os.PathListSeparator)+os.Getenv("PATH"), "ROW958_ORIGIN="+remote,
			"ROW958_REPOSITORY="+composedSourceRepo, "ROW958_REF="+ref)
		out, err := git.Try(root, "git", "ls-remote", "--exit-code", "--refs", origin, ref)
		var status *exec.ExitError
		if !errors.As(err, &status) || status.ExitCode() != 2 || out != "" {
			t.Fatalf("the deleted branch must be absent immediately before checkout: git exit %v, output %q", err, out)
		}
		composedCapture(t, "deleted-branch-before-checkout.json", map[string]any{"ref": ref, "ls_remote_status": status.ExitCode()})
	} else {
		result := checkout.Run(ws.Dir, append(slices.Clone(command), squash)...)
		if tip, local := readTip(), parent(); tip != head+"\t"+ref || local != head {
			t.Fatalf("passing the squash commit moved the branch or workspace: ref %s, parent %s, want both at %s", tip, local, head)
		}
		composedCapture(t, "squash-head-control.json", map[string]string{"requested_head": squash, "branch_tip": head, "workspace_parent": head, "output": result})
	}
	if stdout := checkout.Out(ws.Dir, append(command, head)...); stdout != ws.Dir+"\n" {
		t.Fatalf("legion working-copy printed %q, want %q", stdout, ws.Dir+"\n")
	}
	remoteBase := git.Run(root, "git", "ls-remote", "--exit-code", "--refs", origin, "refs/heads/"+base)
	if tip, local := readTip(), parent(); tip != liveBase+"\t"+ref || local != liveBase || remoteBase != liveBase+"\trefs/heads/"+base {
		t.Fatalf("origin/%s is %s, the working-copy parent is %s, and origin/%s is %s, want all three at the current base %s", branch, tip, local, base, remoteBase, liveBase)
	}
	composedCapture(t, arm+"-working-copy-at-base.json", map[string]string{"branch": branch, "base": base, "final_pull_head": head,
		"branch_tip": liveBase, "workspace_parent": liveBase, "workspace": ws.Dir})
}
