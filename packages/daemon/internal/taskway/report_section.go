package taskway

import (
	"cmp"
	"encoding/json"
	"fmt"
	"slices"
	"strings"

	"github.com/sjawhar/envoy/dispatchwire/report"
	"github.com/sjawhar/envoy/steprecord"
)

// ReportCommand is the command that sends the report of an agent's task. It adds the task's launch
// and binding itself, so the agent gives neither.
const ReportCommand = "dispatch report"

// Task is a task of a plan, as far as its report depends on it.
type Task struct {
	Role string
	// Type is the type of the task as Dispatch has it, and Dispatch decides by it. A task of a role that the
	// repository defines can have none there. RoleType is then the type of its role.
	Type     string
	RoleType string
	// Production is a check of a merge in production.
	Production bool
	// Revision, Repository and PullRequest are where the task's launch is placed.
	Revision    string
	Repository  string
	PullRequest int
	// Judges are the IDs of the tasks whose work this task passes or fails.
	Judges []string
	// Delivers says that Dispatch made this task to merge the work of another one.
	Delivers      bool
	ReportOwnPull bool
	DeliveredTask string
}

// reportField is one field of a report: its name, a value to show and what the agent puts there.
type reportField struct {
	name  string
	value any
	says  string
}

type reportForm struct {
	before string
	fields []reportField
	after  string
}

const (
	shownCommit     = "4f0c2b7a9d1e6835c7f2a0b94d8e13562c7b9fa0"
	shownMerge      = "c81e3d5f70a2b4967e1d0c3b5a8f92647d0e1b3c"
	shownRepository = "acme/widgets"
	shownPull       = 17
)

// ReportSection is the end of the task's text: how its agent reports it with ReportCommand.
func (t Task) ReportSection() string {
	form := t.form()
	var text, fields strings.Builder
	text.WriteString("### Report your result\n\n" + form.before)
	text.WriteString("Send one report, in this form, with your own values:\n\n```sh\n" + ReportCommand + ` --body "$(cat <<'REPORT'` + "\n{")
	for i, f := range form.fields {
		if i > 0 {
			text.WriteByte(',')
		}
		fmt.Fprintf(&text, "\n  %q: %s", f.name, shownJSON(f.value))
		fmt.Fprintf(&fields, "- `%s`: %s\n", f.name, f.says)
	}
	text.WriteString("\n}\nREPORT\n)\"\n```\n\n" + fields.String())
	return text.String() + form.after + "\nIf the command refuses the report, correct what it names and run it again. After the report, end your turn."
}

// form follows the order of Dispatch's own rules: what the task is for decides before the role does.
func (t Task) form() reportForm {
	kind := cmp.Or(t.Type, t.RoleType)
	switch {
	case t.Role == "retro":
		return t.retroForm()
	case t.Production:
		return t.productionForm()
	case t.Role == "acceptance":
		return t.acceptanceForm()
	case t.Role == "merger" && t.Delivers && t.PullRequest != 0:
		return t.mergerForm()
	case t.Role == "tester" || t.Type == "testing":
		return t.testForm()
	case report.IsReviewTaskRole(t.Role, kind), kind == "testing":
		// Dispatch tests no task without that type of its own: the verdict decides it, as for a review.
		return t.reviewForm()
	case t.Role == "merger":
		return t.judgedForm(t.otherMergerForm())
	case t.Role == "planner" && t.Type != "implementation" && t.Type != "joining",
		kind == "planning" && report.HandoffPhase(t.Role) == "":
		return t.judgedForm(t.withoutHandoff(plannerForm()))
	case len(t.Judges) != 0 && !t.producesWork():
		return t.reviewForm()
	}
	return t.judgedForm(t.withoutHandoff(workForm()))
}

// producesWork is Dispatch's own rule. A check by any other task names the commit of its launch.
func (t Task) producesWork() bool {
	return t.Role == "implementer" || t.Role == "joiner" || t.Type == "implementation" || t.Type == "joining"
}

// withoutHandoff takes the handoff out of the report of a role that the plan or the repository defines.
// Dispatch refuses one from such a role.
func (t Task) withoutHandoff(form reportForm) reportForm {
	if report.HandoffPhase(t.Role) == "" {
		form.fields = slices.DeleteFunc(form.fields, func(f reportField) bool { return f.name == "body" })
	}
	return form
}

// judgedForm adds the verdict to the report of other work whose task also checks a task of the plan.
// Dispatch takes no report without one from any task that checks another.
func (t Task) judgedForm(form reportForm) reportForm {
	if len(t.Judges) == 0 {
		return form
	}
	form.fields = slices.Insert(form.fields, 1, reportField{"verdict", "pass", "`pass` or `fail` for the work that your task checks. It decides the task."})
	form.after += t.failedTasks()
	return form
}

func workForm() reportForm {
	return reportForm{
		before: "Push first. Then report the commit that `origin` holds. `git ls-remote origin <branch>` shows it.\n\n",
		fields: []reportField{
			{"summary", "The worker's retry loop now stops after five tries. A sixth try is an error.", "what the next worker needs to know."},
			{"commit", shownCommit, "the full ID of the commit that `origin` holds. If the task needed no change, give the commit that you checked and say in `summary` why it needs none."},
			{"body", `{"inputs": [{"repository": "acme/widgets", "commit": "9b1d3e5f7a2c4b6d8e0f1a3c5b7d9e2f4a6c8b0d"}], "checks": ["go test ./retry"]}`,
				"one JSON object, written as text. Name the inputs that you used and their commits, also inputs from other repositories."},
			workPullField("only if you opened or reused a pull request."),
		},
	}
}

func workPullField(when string) reportField {
	return reportField{"pull_request", shownPullRequest{Repository: shownRepository, Number: shownPull, RepositoryID: 7340125, PullID: 2291746803},
		when + " In GitHub's answer, `repository_id` is `base.repo.id` and `pull_id` is `id`."}
}

func plannerForm() reportForm {
	return reportForm{fields: []reportField{
		{"summary", "Version 4 of plan.md has five tasks. Both reviews passed.", "what the architect and the next worker need to know."},
		{"body", `{"plan_version": 4, "open_blockers": []}`,
			"one JSON object, written as text. Name the version of `plan.md` if your task wrote it, and each blocker that is still open."},
	}}
}

// retroForm adds the rating of the plan to what the task itself needs. Dispatch takes both fields of the
// rating together or neither. The retro that Dispatch makes has no type of its own and checks no task, so
// it needs no verdict and no commit, although its role has the type of a review.
func (t Task) retroForm() reportForm {
	form := reportForm{fields: []reportField{
		{"summary", "Three lessons are in a comment on the issue. No defect is open.", "what you recorded, and where."},
	}}
	switch {
	case t.producesWork():
		form = t.judgedForm(t.withoutHandoff(workForm()))
	case t.Type == "testing":
		form = t.testForm()
	case report.IsReviewTaskRole(t.Role, t.Type), len(t.Judges) != 0:
		form = t.reviewForm()
	}
	form.fields = append(form.fields,
		reportField{"rating", 4, fmt.Sprintf("a whole number from %d, the plan hindered the work, to %d, the plan fit the work.", steprecord.RatingLeast, steprecord.RatingMost)},
		reportField{"rating_reason", "The tester's task found the missing case before the review, as the plan meant it to.",
			fmt.Sprintf("one sentence of at most %d characters. Name the tasks or reports behind the rating.", steprecord.RatingReasonMax)})
	return form
}

func (t Task) testForm() reportForm {
	form := reportForm{fields: []reportField{
		{"summary", "The retry loop stops after five tries, and a sixth try is an error. All three checks passed.", "what you tested and what you found."},
		{"verdict", "pass", "`pass` or `fail`. The results that you recorded with `dispatch result` decide the task, so record each of them before you report."},
		t.checkedCommit("tested"),
	}}
	if report.HandoffPhase(t.Role) != "" {
		form.fields = append(form.fields, reportField{"body",
			`{"implementerProof": {"verdict": "verified", "how": "Each recorded result names this commit and the command that it ran."}, "failures": [], "failed": 0}`,
			"one JSON object, written as text. `implementerProof` is your judgment of the implementer's recorded results: `verified` or `rejected`, and in `how` the reason. " +
				"`failures` has one `{check, evidence}` for each failure, and `failed` is their number."})
	}
	form.after = t.failedTasks()
	return form
}

func (t Task) reviewForm() reportForm {
	form := reportForm{
		before: "If your task tells you to post a review on GitHub, post it first.\n\n",
		fields: []reportField{
			{"summary", "The retry loop meets both requirements. No finding blocks it.", "what you reviewed and what you found."},
			{"verdict", "pass", "`pass` or `fail`. It decides the task."},
			t.checkedCommit("reviewed"),
		},
	}
	if report.HandoffPhase(t.Role) != "" {
		form.fields = append(form.fields, reportField{"body", `{"findings": [], "review": "https://github.com/acme/widgets/pull/17#pullrequestreview-2291746803"}`,
			"one JSON object, written as text. Name each finding, its file and line, and whether it blocks. Give the link of your review on GitHub if you posted one."})
	}
	if t.ReportOwnPull {
		form.fields = append(form.fields, workPullField("only for a pull request your own task delivers. Omit it for the pull request whose work you checked."))
	}
	form.after = t.failedTasks()
	return form
}

func (t Task) acceptanceForm() reportForm {
	return reportForm{
		fields: []reportField{
			{"summary", "Both requirements are met at the accepted commit. The tester's and the reviewer's reports cover it.", "what you accept, and the evidence for it."},
			{"verdict", "pass", "`pass` or `fail`. It decides the task."},
			t.checkedCommit("accepted"),
		},
		after: t.failedTasks(),
	}
}

func (t Task) productionForm() reportForm {
	form := reportForm{
		before: "Report only what you saw in production. If production does not run the merge yet, or evidence is missing, send no report and tell the architect what is missing.\n\n",
		fields: []reportField{
			{"summary", "Production runs the merge. A worker that fails five times now stops with an error.", "what you saw in production, and where."},
			{"verdict", "pass", "`pass`, or `fail` for a requirement that production does not meet."},
			{"commit", cmp.Or(t.Revision, shownMerge), "the merge commit that you checked. " + onlyThisCommit(t.Revision)},
		},
	}
	if report.HandoffPhase(t.Role) != "" {
		form.fields = append(form.fields, reportField{"body", `{"evidence": ["The log of worker-7 at 14:02:11Z: stopped after 5 tries"]}`,
			"one JSON object, written as text. Name the evidence for each requirement that you checked."})
	}
	return form
}

// mergerForm is the report of a merger that Dispatch made for the pull request of a delivered task. Dispatch
// takes a merge commit from no other.
func (t Task) mergerForm() reportForm {
	failedTasks := "the delivered task's slug in `failed_tasks`"
	if t.DeliveredTask != "" {
		failedTasks = fmt.Sprintf("`failed_tasks` with `[%q]`", t.DeliveredTask)
	}
	return reportForm{
		before: "Report when GitHub shows that the pull request is merged. A place in a merge queue is no merge.\n\n",
		fields: []reportField{
			{"summary", fmt.Sprintf("Merged %s#%d through the merge queue.", t.Repository, t.PullRequest), "what you merged, and what you changed to merge it."},
			{"commit", shownCommit, "the full ID of the pull request's head that was merged. If you pushed a merge of the base, it is that newer head."},
			{"pull_request", shownPullRequest{Repository: t.Repository, Number: t.PullRequest, MergeCommit: shownMerge},
				"the pull request of your task. `merge_commit` is the full ID of the commit on the base branch: `merge_commit_sha` in GitHub's answer."},
		},
		after: "\nTo return the work instead of merging it, where your role's text allows that, send only `summary`, `\"verdict\": \"fail\"` and `commit` with the pull request's head. " +
			"In `summary`, name the required check that failed and each defect.\n\n" +
			"If you found defects in the delivered work, wait until Dispatch records the merge. Then send `summary` with the defects and their evidence, `\"verdict\": \"fail\"`, " +
			"`commit` with the merged pull request's head, and " + failedTasks + ". Omit `pull_request`. Use this as your completion report. " +
			"Dispatch keeps the task delivered and informs the architect so the defects can be fixed in the next change.\n\n" +
			"Dispatch takes the report of a merge only after GitHub has told it of the merge. If it has not recorded the merge yet, wait one minute in the shell and send the same report again.\n",
	}
}

// otherMergerForm is the report of a merger that the plan itself names, or whose work has no pull request.
func (t Task) otherMergerForm() reportForm {
	commit := reportField{"commit", cmp.Or(t.Revision, shownCommit),
		"the full ID of the head that was merged. If there was nothing to merge, give the commit that you worked on."}
	if len(t.Judges) != 0 {
		commit = t.checkedCommit("checked")
	}
	return reportForm{
		before: "If your task merges a pull request, report when GitHub shows that it is merged. A place in a merge queue is no merge.\n\n",
		fields: []reportField{
			{"summary", fmt.Sprintf("Merged %s#%d through the merge queue as %s.", shownRepository, shownPull, shownMerge),
				"what you merged and its commit on the base branch, or why there was nothing to merge. Dispatch takes no `merge_commit` for this task."},
			commit,
		},
	}
}

// checkedCommit is the commit of a check. Dispatch takes no other than the one that the launch is bound to.
func (t Task) checkedCommit(checked string) reportField {
	return reportField{"commit", cmp.Or(t.Revision, shownCommit), "the full ID of the commit that you " + checked + ". " + onlyThisCommit(t.Revision)}
}

func onlyThisCommit(revision string) string {
	if revision == "" {
		return "`git rev-parse HEAD` shows it."
	}
	return "This task is bound to the commit in the form, and Dispatch takes no other."
}

// failedTasks asks a check of several tasks for the ones that failed. With one, Dispatch knows it.
func (t Task) failedTasks() string {
	if len(t.Judges) < 2 {
		return ""
	}
	return fmt.Sprintf("- `failed_tasks`: only with the verdict `fail`. List the tasks that failed by these IDs: `%s`. For example, `\"failed_tasks\": [%q]`.\n",
		strings.Join(t.Judges, "`, `"), t.Judges[0])
}

type shownPullRequest struct {
	Repository   string `json:"repository"`
	Number       int    `json:"number"`
	RepositoryID int64  `json:"repository_id,omitempty"`
	PullID       int64  `json:"pull_id,omitempty"`
	MergeCommit  string `json:"merge_commit,omitempty"`
}

func shownJSON(value any) string {
	var out strings.Builder
	encoder := json.NewEncoder(&out)
	encoder.SetEscapeHTML(false)
	if err := encoder.Encode(value); err != nil {
		panic(fmt.Sprintf("taskway: write a shown report: %v", err))
	}
	return strings.TrimSuffix(out.String(), "\n")
}
