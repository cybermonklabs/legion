package daemon

import (
	"encoding/json"
	"fmt"
	"strconv"
	"time"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/ghbranch"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/texts"
	"github.com/sjawhar/legion/daemon/internal/workflow"
	"github.com/sjawhar/legion/daemon/internal/workspace"
)

// closeKinds exercises the builders of the notices of a merged issue's close and next changes.
// Expected facts come from the inputs, not from the builder's output.
func (b *goldenBuild) closeKinds(r goldenRendering) {
	issue := record.Issue{Key: r.key(400), Title: r.words("close/title", 30), Phase: phase.Implementing,
		Generation: uint64(3 + r.n), NextChange: uint64(4 + r.n), NextChanges: 3 * r.n}
	arch := claim.RoleArchitect
	check, result, commit := "c-"+r.id("close/check"), r.id("close/result"), r.sha("close/commit")
	pull := texts.PullRequestRef(r.repo, 400+r.n)
	beneath := []string{r.key(401), r.key(402)}
	for _, tc := range []struct {
		name    string
		beneath []string
	}{{"entered", nil}, {"beneath", beneath}} {
		want := goldenWant("issue", issue.Key, "pull_request", pull, "status", "testing")
		if len(tc.beneath) > 0 {
			want["waiting_for[0]"] = beneath[0]
			want["waiting_for[1]"] = beneath[1]
		}
		b.notice(r, tc.name, arch, workflow.CloseWaitsEntered(issue.Key, pull, "", tc.beneath), want)
	}
	newest := texts.PullRequestRef(r.repo, 450+r.n)
	b.notice(r, "event-not-newest", arch, workflow.CloseWaitsEntered(issue.Key, pull, newest, nil),
		goldenWant("issue", issue.Key, "pull_request", pull, "checks_at_pull_request", newest, "status", "testing"))
	for _, session := range []string{"", "ses-" + r.id("close/session")} {
		variant := "set-back"
		want := goldenWant("issue", issue.Key, "set_back", "done")
		if session != "" {
			variant = "set-back-session"
			want["session"] = session
		}
		b.notice(r, variant, arch, workflow.CloseWaitsSetBack(issue.Key, session, "", "", nil), want)
	}
	openTasks := []string{"task-" + r.words("close/open-a", 6), "task-" + r.words("close/open-b", 6)}
	b.notice(r, "set-back-held", arch, workflow.CloseWaitsSetBack(issue.Key, "", "in_progress", texts.CloseHeldUnfinishedTasks, openTasks),
		goldenWant("issue", issue.Key, "set_back", "done", "status", "in_progress", "held_cause", texts.CloseHeldUnfinishedTasks,
			"open_tasks", openTasks, "open_tasks[0]", openTasks[0], "open_tasks[1]", openTasks[1]))
	b.notice(r, "deciding-result", arch, workflow.CheckFailedNotice(issue.Key, check,
		record.CloseWait{Checks: []record.CheckWait{{Check: check, Result: result, Commit: commit}}}),
		goldenWant("issue", issue.Key, "check", check, "result", result, "commit", commit))
	b.notice(r, "read-result", arch, workflow.CheckFailedNotice(issue.Key, check, record.CloseWait{}),
		goldenWant("issue", issue.Key, "check", check))
	b.notice(r, "conflicting-results", arch, workflow.CheckUnknownNotice(issue.Key, check),
		goldenWant("issue", issue.Key, "check", check))
	b.notice(r, "changed", arch, workflow.ChecksUnapprovedNotice(issue.Key, []string{check}),
		goldenWant("issue", issue.Key, "checks[0]", check))
	without := []texts.CheckAnswer{{Check: check, Answer: "unknown", Reason: "pass_and_fail"}}
	b.notice(r, "production-closed", arch, workflow.ProductionClosedNoResult(issue.Key,
		record.ProductionCheck{Outcome: record.CheckNotRun, Generation: issue.Generation, MergeSHA: commit}, without),
		goldenWant("issue", issue.Key, "outcome", "not_run", "generation", issue.Generation, "merge_commit", commit,
			"no_pass[0].check", check, "no_pass[0].answer", "unknown", "no_pass[0].reason", "pass_and_fail"))
	b.notice(r, "no-check-role", arch, workflow.NoCheckRoleNoResult(issue.Key,
		[]record.WaitCheck{{ID: check, Answer: "no", Reason: "no_result"}}),
		goldenWant("issue", issue.Key, "no_check_role", true, "no_pass[0].check", check,
			"no_pass[0].answer", "no", "no_pass[0].reason", "no_result"))
	b.notice(r, "reported", arch, workflow.DefectReportedNotice(issue, claim.RoleTester, int64(400+r.n), commit),
		goldenWant("issue", issue.Key, "reported_by", claim.RoleTester, "defect", 400+r.n, "head", commit, "next_change", issue.Generation+1))
	b.notice(r, "after-close", claim.RoleController, workflow.ClosedCheckFailedNotice(issue.Key, check, result),
		goldenWant("issue", issue.Key, "check", check, "result", result))

	// A person's request past the bound: two reasons with a text hold each to texts.EachOfSeveral,
	// which cuts the request and names the count of the rest.
	request := r.words("close/request", 1500)
	reasons := []record.Defect{{ID: int64(410 + r.n), Kind: record.DefectKindDefect, Text: r.words("close/defect", 120),
		Role: claim.RoleTester, ReportedAt: r.at(80), Check: check},
		{ID: int64(420 + r.n), Kind: record.DefectKindRequest, Text: request, Role: record.RequesterPerson, ReportedAt: r.at(81)}}
	cut, restOfRequest := texts.Bound(request, texts.EachOfSeveral)
	reasonWant := func() map[string]string {
		return goldenWant("issue", issue.Key, "reasons[0].id", reasons[0].ID, "reasons[0].kind", "defect",
			"reasons[0].check", check, "reasons[0].text", reasons[0].Text,
			"words.reasons[0].text.by", claim.RoleTester, "words.reasons[0].text.at", r.at(80),
			"reasons[1].id", reasons[1].ID, "reasons[1].kind", "request", "reasons[1].text", cut, "reasons[1].text@whole", request,
			"words.reasons[1].text.by", record.RequesterPerson, "words.reasons[1].text.at", r.at(81),
			"words.reasons[1].text.rest", restOfRequest)
	}
	started := reasonWant()
	started["generation"] = goldenWant("n", issue.Generation)["n"]
	b.notice(r, "started", arch, workflow.NextChangeStarted(issue, reasons), started)
	joined := reasonWant()
	joined["generation"] = goldenWant("n", issue.NextChange)["n"]
	joined["joined"] = "true"
	b.notice(r, "joined", arch, workflow.NextChangeJoined(issue, reasons), joined)
	// The count names each pull request by its number, as changePullRequests writes it.
	countPull := fmt.Sprintf("#%d", 400+r.n)
	for _, reader := range []claim.Role{arch, claim.RoleController} {
		want := reasonWant()
		want["count"] = goldenWant("n", issue.NextChanges)["n"]
		want["pull_requests[0]"] = countPull
		b.notice(r, string(reader), reader, workflow.NextChangeCountNotice(issue, reasons, []string{countPull}), want)
	}
	for _, variant := range []string{"carried-defects", "change-reasons"} {
		move := workflow.PhaseMove{Carried: reasons}
		field := "carried_defects"
		if variant == "change-reasons" {
			move.Carried, move.Changing, field = nil, reasons, "change_reasons"
		}
		b.task(r, variant, claim.RoleImplementer, issue.Key,
			must(workflow.PhaseAssignment(issue, workflow.WorkingCopy(issue, nil), record.PhaseRow{}, nil, move)),
			goldenWant("issue", issue.Key, "title", issue.Title, "phase", issue.Phase,
				field+"[0].id", reasons[0].ID, field+"[0].kind", "defect", field+"[0].check", check,
				field+"[0].text", reasons[0].Text, field+"[0].text@by", claim.RoleTester, field+"[0].text@at", r.at(80),
				field+"[1].id", reasons[1].ID, field+"[1].kind", "request", field+"[1].text", cut, field+"[1].text@whole", request,
				field+"[1].text@by", record.RequesterPerson, field+"[1].text@at", r.at(81), field+"[1].text@rest", restOfRequest))
	}
	b.closeStanding(r, issue, reasons, check, commit)
	b.changeWorkspace(r, issue, commit)

	production := record.ProductionCheck{Repo: r.repo, Number: 400 + r.n, MergeSHA: commit, Looks: 2 + r.n,
		OpenedAt: r.at(81), BoundAt: r.at(81).Add(48 * time.Hour), LookID: r.id("close/look")}
	for _, cause := range []string{"result", "read"} {
		blocks := []dispatch.CheckBlock{{BlockID: check, When: "after_merge", Subject: dispatch.CheckSubjectProduction},
			{BlockID: "c-" + r.id("close/code"), When: "default_branch", Subject: dispatch.CheckSubjectCode}}
		want := goldenWant("issue", issue.Key, "title", issue.Title, "look", production.Looks,
			"look_id", production.LookID, "woken_by", cause, "pull_request", pull,
			"result_of", check, "checks[0].check", check, "checks[0].when", "after_merge", "checks[0].result_at", texts.ResultAtLiveBuild,
			"checks[1].check", blocks[1].BlockID, "checks[1].when", "default_branch", "checks[1].result_at", texts.ResultAtMergeBranch)
		b.task(r, "late-"+cause, claim.RoleTester, issue.Key,
			workflow.CheckLook(issue, production, cause, check+", recorded after the check closed as not run", true, blocks), want)
	}
}

// closeStanding adds the close-wait-standing samples, whose reasons are the tester's defect and the
// person's request that the bound cuts (closeKinds). The read that does not count is built as the
// workflow builds it (workflow.UnreadOf), a cause of each variant: a read whose bases name no merge
// commit, with what Dispatch said of two checks, one of whose texts holds a new line and a quote
// (open); a failed read, whose error holds both (closed); and no read since the merge (lingering).
// The fourth variant (earlier-cause) holds that failed read as an earlier release stored it, its
// sentence in the cause, read back as every reader of a stored wait decodes it (record.WaitUnread's
// UnmarshalJSON): the word the sentence's start names in the cause, and the sentence whole in
// earlier_cause. The notice quotes the far side's texts, so their new lines and quotes stay inside
// their fields.
func (b *goldenBuild) closeStanding(r goldenRendering, issue record.Issue, reasons []record.Defect, check, commit string) {
	defect, request := reasons[0], reasons[1]
	cut, rest := texts.Bound(request.Text, texts.EachOfSeveral)
	entered, readAt := r.at(78), r.at(79)
	saidChecks := []string{"c-" + r.id("close/said-first"), "c-" + r.id("close/said-second")}
	saidTexts := []string{"not_merged-" + r.words("close/said-first-text", 30) + "\nkind: no-basis\n\"quoted\"", "no_subject-" + r.words("close/said-second-text", 20)}
	failure := "Dispatch-" + r.words("close/read-error", 40) + "\nkind: close-read\n\"quoted\""
	answer := &record.CheckReadAnswer{Results: dispatch.IssueResults{Checks: []dispatch.CheckBlock{
		{BlockID: saidChecks[0], ComparedNothing: saidTexts[0]}, {BlockID: check}, {BlockID: saidChecks[1], ComparedNothing: saidTexts[1]}}}}
	earlier := "the read failed: " + failure
	legacy, err := json.Marshal(map[string]any{"cause": earlier})
	if err != nil {
		b.t.Fatalf("encode an earlier release's unread read: %v", err)
	}
	var earlierRead record.WaitUnread
	if err := json.Unmarshal(legacy, &earlierRead); err != nil {
		b.t.Fatalf("read an earlier release's unread read back: %v", err)
	}
	unreads := map[string]record.WaitUnread{
		"open":          workflow.UnreadOf(&record.CheckRead{ReadAt: readAt, Answer: []byte(`{}`)}, entered, answer, commit),
		"closed":        workflow.UnreadOf(&record.CheckRead{ReadAt: readAt, Failure: failure}, entered, nil, commit),
		"lingering":     workflow.UnreadOf(nil, entered, nil, commit),
		"earlier-cause": earlierRead,
	}
	causes := map[string]string{"open": texts.UnreadNoBasis, "closed": texts.UnreadReadFailed, "lingering": texts.UnreadNoRead,
		"earlier-cause": texts.UnreadReadFailed}
	for _, variant := range []string{"open", "closed", "lingering", "earlier-cause"} {
		next := r.at(83)
		opened, nextOther, openedOther := r.at(81), r.at(84), r.at(82)
		otherCommit := r.sha("close/other-commit")
		unread := unreads[variant]
		unread.Since = r.at(80)
		stored := record.StoredWait{
			Unread:       &unread,
			Unapproved:   &record.WaitUnapproved{Checks: []string{check}, Since: r.at(81)},
			Beneath:      []record.WaitIssue{{Key: r.key(403), Status: "testing", Since: r.at(82)}},
			OpenChildren: []record.WaitIssue{{Key: r.key(404), Status: "todo", Since: r.at(83)}},
			Checks:       []record.WaitCheck{{ID: check, Answer: "no", Reason: "no_result", Since: r.at(84)}},
			ProductionChecks: []record.WaitProduction{
				{Generation: issue.Generation, MergeSHA: commit, State: "open", OpenedAt: &opened, NextLookAt: &next, Since: r.at(85)},
				{Generation: issue.Generation, MergeSHA: otherCommit, State: "open", OpenedAt: &openedOther, NextLookAt: &nextOther, Since: r.at(86)}},
			PullRequests: []record.WaitPullRequest{{Repo: r.repo, Number: 470 + r.n, Hold: record.PullRequestHoldOpen, Since: r.at(87)}},
			Defects: []record.WaitReason{{ID: defect.ID, Kind: defect.Kind, Text: defect.Text, Check: check, Role: defect.Role, Since: defect.ReportedAt},
				{ID: request.ID, Kind: request.Kind, Text: request.Text, Role: request.Role, Since: request.ReportedAt}},
		}
		want := goldenWant("issue", issue.Key, "unread.cause", causes[variant], "unread.since", r.at(80),
			"unapproved.checks[0]", check, "unapproved.since", r.at(81),
			"beneath[0].key", r.key(403), "beneath[0].status", "testing", "beneath[0].since", r.at(82),
			"open_children[0].key", r.key(404), "open_children[0].status", "todo", "open_children[0].since", r.at(83),
			"no_pass[0].check", check, "no_pass[0].answer", "no", "no_pass[0].reason", "no_result", "no_pass[0].since", r.at(84),
			"production_checks#", 2, "production_checks[0].generation", issue.Generation, "production_checks[0].merge_commit", commit,
			"production_checks[0].since", r.at(85), "production_checks[0].opened_at", opened,
			"production_checks[1].generation", issue.Generation, "production_checks[1].merge_commit", otherCommit,
			"production_checks[1].since", r.at(86), "production_checks[1].opened_at", openedOther, "production_checks[1].state", "open",
			"production_checks[1].next_look_at", nextOther, "held_pull_requests#", 1,
			"held_pull_requests[0].pull_request", texts.PullRequestRef(r.repo, 470+r.n), "held_pull_requests[0].hold", "open",
			"held_pull_requests[0].since", r.at(87),
			"reasons[0].id", defect.ID, "reasons[0].kind", "defect", "reasons[0].check", check,
			"reasons[0].text", defect.Text, "reasons[0].since", defect.ReportedAt,
			"words.reasons[0].text.by", claim.RoleTester, "words.reasons[0].text.at", defect.ReportedAt,
			"reasons[1].id", request.ID, "reasons[1].kind", "request", "reasons[1].since", request.ReportedAt,
			"reasons[1].text", cut, "reasons[1].text@whole", request.Text,
			"words.reasons[1].text.by", record.RequesterPerson, "words.reasons[1].text.at", request.ReportedAt,
			"words.reasons[1].text.rest", rest)
		switch variant {
		case "open":
			want["unread.merge_commit"] = commit
			for i := range saidChecks {
				want["unread.said["+strconv.Itoa(i)+"].check"] = saidChecks[i]
				want["unread.said["+strconv.Itoa(i)+"].text"] = strconv.Quote(saidTexts[i])
			}
		case "closed":
			want["unread.read_error"] = strconv.Quote(failure)
		case "earlier-cause":
			want["unread.earlier_cause"] = strconv.Quote(earlier)
		}
		if variant == "closed" {
			stored.ProductionChecks[0].State, stored.ProductionChecks[0].Outcome, stored.ProductionChecks[0].NextLookAt = "not_run", record.CheckNotRun, nil
			want["production_checks[0].outcome"] = "not_run"
		} else {
			want["production_checks[0].next_look_at"] = goldenWant("at", next)["at"]
		}
		want["production_checks[0].state"] = stored.ProductionChecks[0].State
		if variant == "lingering" {
			want["tree_lingers"] = "true"
		}
		notice, held := workflow.CloseWaitStandingNotice(issue.Key, stored, variant == "lingering")
		if !held {
			b.t.Fatal("a stored wait with each term set holds no close")
		}
		b.notice(r, variant, claim.RoleArchitect, notice, want)
	}
}

func (b *goldenBuild) changeWorkspace(r goldenRendering, issue record.Issue, commit string) {
	branch := workspace.Bookmark(issue.Key)
	for _, tc := range []struct {
		variant       string
		moved, behind bool
	}{{"moved", true, false}, {"behind", false, true}, {"moved-behind", true, true}} {
		at := runtime.StartAt{Bookmark: branch, Base: "main-" + r.words("close/base", 6)}
		started := runtime.StartedAt{Moved: tc.moved, BehindBase: tc.behind, From: commit, At: r.sha("close/started")}
		note, ok := supervise.BranchStartNote(issue.Key, at, started)
		if !ok {
			b.t.Fatal("a moved or behind working copy has no branch-start note")
		}
		want := goldenWant("issue", issue.Key, "branch", branch)
		if tc.moved {
			want["moved_from"], want["moved_to"] = commit, started.At
		}
		if tc.behind {
			want["base"], want["base_ahead"] = at.Base, "true"
		}
		b.task(r, tc.variant, claim.RoleImplementer, issue.Key, note, want)
	}
	b.notice(r, "no-merged-head", claim.RoleArchitect,
		noStartMergedHeadNotice(issue, record.SuperviseRequest{Phase: phase.Implementing}, branch),
		goldenWant("issue", issue.Key, "phase", phase.Implementing, "cause", texts.WorkspaceNoMergedHead, "branch", branch))
	for _, merged := range []bool{false, true} {
		variant := "branch-left-unknown-merge"
		from := record.BranchFrom{}
		want := goldenWant("issue", issue.Key, "cause", texts.WorkspaceBranchLeft, "branch", branch, "tip", commit,
			"base", "main-"+r.words("close/base", 6), "base_head", r.sha("close/base"))
		if merged {
			variant, from.MergedHead = "branch-left", r.sha("close/merged")
			want["merged_head"] = from.MergedHead
		}
		b.notice(r, variant, claim.RoleArchitect, BranchLeftNotice(issue.Key, from,
			ghbranch.Result{Tip: commit, Base: want["base"], Head: want["base_head"]}), want)
	}
	// The shim's answer and GitHub's error are a far side's text, which the notice quotes, so their
	// new lines and quotes stay inside the field.
	answer := "shim-" + r.words("close/shim", 30) + "\nkind: next-change\n\"quoted\""
	b.notice(r, "start-refused", claim.RoleArchitect,
		StartAtRefusedNotice(supervise.Claim{Issue: issue.Key, Role: claim.RoleImplementer},
			supervise.Delivery{Phase: phase.Implementing, StartAt: supervise.StartAt{StartAt: runtime.StartAt{Bookmark: branch}}}, answer),
		goldenWant("issue", issue.Key, "role", claim.RoleImplementer, "phase", phase.Implementing,
			"cause", texts.WorkspaceStartRefused, "branch", branch, "shim_answer", strconv.Quote(answer)))
	for _, write := range []record.BranchWrite{record.BranchWriteCreate, record.BranchWriteMove} {
		failure := "GitHub-" + r.words("close/github", 40) + "\nkind: branch-refused\n\"quoted\""
		b.notice(r, string(write), claim.RoleArchitect, BranchRefusedNotice(record.BranchRefusal{
			Issue: issue.Key, Write: write, Kind: "forbidden", Reason: failure}),
			goldenWant("issue", issue.Key, "branch", branch, "write", string(write), "refusal", "forbidden",
				"error", strconv.Quote(failure), "retried", write == record.BranchWriteCreate))
	}
}
