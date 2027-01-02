package issuekit

const IssueFoldText = "To cancel a child whose work moves to another issue the caller can read, its current parent's proven architect sends status done, folded_into and fold_reason with expected_sequence from the child's read. " +
	"A fold accepts no other edits. It records the target and reason with the cancelled close and keeps the child's check results. " +
	"An exact retry from the same proven session returns the already closed issue even after later edits. A retry with an old sequence after reopening changes nothing (409 ISSUE_CHANGED). "

const IssueRankText = "rank is {before, after}: the issues this one lands directly before and after in the one board " +
	"order across every project (rank in byte order, then creation time, then key), each an issue of any project the " +
	"caller may see; a move naming one lands directly next to it. A neighbour no issue holds, and one of another project " +
	"the caller may not see, are 400 RANK_INPUT 'rank neighbor does not exist'; the issue itself is 'rank neighbor must " +
	"name another issue'; and an after that does not come before before is 'rank neighbors are not ordered'. A move " +
	"between two neighbours of one rank gives each issue of that rank from before on a new rank that keeps every issue's " +
	"place, each with an issue.updated naming the moved issue as its cause; while a process of an earlier release still " +
	"serves, that move is 409 RANK_CONTENDED, and so is any move whose place changed three times under it; neither " +
	"changes anything."

const ChildStatusRightsText = "In projects the parent-status rule lists, a status change on a Legion child needs " +
	"a person, its proven project controller, or its proven managing architect for a permitted move. " +
	"In every project, the only agent session that can move a Legion child to testing or needs_review is the child's own proven architect; " +
	"in a listed project it can make that move from an active status when the parent does not change. " +
	"A person, the proven project controller and the project's daemon keep their rights to these moves. " +
	"The managing architect can move an unstarted and unpaused child from triage to todo. " +
	"In listed projects and projects with proven sessions enabled, the managing architect can park an active child in backlog. " +
	"The same session can return that child to todo if the child can run and the parent is unchanged. " +
	"Only a person or the project's controller can resume a child they stopped or a child without a verified parent park. " +
	"The daemon keeps lifecycle writes for children already in Todo or in flight. " +
	"A move of a Legion root to backlog in a listed project also needs a person or its proven controller. " +
	"With proven sessions enabled, a move of Legion work to triage, icebox, backlog or done, or a parent change, " +
	"needs a person or its proven controller. The managing architect can park its active child or move work inside its own Legion tree. " +
	"The daemon's status writes still follow the listed-project rule. The other requirements for changing parents still apply. " +
	"A refusal is 403 STATUS_WRITE_NOT_PERMITTED. The status_role on an event records the permission used to park, stop or admit the child. "

const LegionLabelRightsText = "Removing the legion label (case-insensitive) needs a person (a person's own " +
	"credential, not a person's pod token) or the issue's proven project controller, or the entire patch is " +
	"refused with 403 LEGION_LABEL_NOT_PERMITTED. "

const ChildReopenRuleText = "Only a person or the child's project controller can reopen a cancelled child, " +
	"or a closed child in or beneath a listed project. Other requests receive 403 STATUS_WRITE_NOT_PERMITTED. "

const AcceptanceUndoRuleText = "The issue's proven Legion daemon can use a status-only PATCH with expected_sequence " +
	"to restore the status that preceded its own current acceptance close. It cannot reopen other closes. " +
	"When a person has since closed an ancestor, the undo writes nothing and answers 200 with the issue as it stands, " +
	"so the person's close stays. "

const DependencyConflictText = "A write that meets other writes of the same parents or dependencies at each of its attempts " +
	"is 503 WRITE_CONFLICT with Retry-After: it changed nothing, so send the same request again. "

// PriorityText says what an issue's priority decides.
const PriorityText = "an issue priority, P0 to P3. " +
	"Board rank orders admission, the merge window and the next issue. Numeric priority does not. " +
	"These P0 effects remain until a later change retires them: P0 starts bypass ordinary start limits, subject to a separate P0 cap, " +
	"and P0 work uses the high model-gateway class. " +
	"A holder's resolved priority decides which cap counts it and which gateway class it gets."

const CloseBasisPreviewText = " A status change to done may carry external_links, repo or parent only with dry_run: true. " +
	"Dispatch checks the proposed comparison basis without storing any discovery or changing the issue. " +
	"A new unjudged merged basis returns 409 ISSUE_CLOSE_BASIS_CHANGED."
