package issues

// IssueFoldText says how a child is cancelled in favour of another issue.
const IssueFoldText = "To cancel a child whose work moves to another issue the caller can read, its current parent's proven architect sends status done, folded_into and fold_reason with expected_sequence from the child's read. " +
	"A fold accepts no other edits. It records the target and reason with the cancelled close and keeps the child's check results. " +
	"An exact retry from the same proven session returns the already closed issue even after later edits. A retry with an old sequence after reopening changes nothing (409 ISSUE_CHANGED). "

// IssueRankText says how a write moves an issue in the board's order.
const IssueRankText = "rank is {before, after}: the issues this one lands directly before and after in the one board " +
	"order across every project (rank in byte order, then creation time, then key), each an issue of any project the " +
	"caller may see; a move naming one lands directly next to it. A neighbour no issue holds, and one of another project " +
	"the caller may not see, are 400 RANK_INPUT 'rank neighbor does not exist'; the issue itself is 'rank neighbor must " +
	"name another issue'; and an after that does not come before before is 'rank neighbors are not ordered'. A move " +
	"between two neighbours of one rank gives each issue of that rank from before on a new rank that keeps every issue's " +
	"place, each with an issue.updated naming the moved issue as its cause; while a process of an earlier release still " +
	"serves, that move is 409 RANK_CONTENDED, and so is any move whose place changed three times under it; neither " +
	"changes anything."

// ChildStatusRightsText says who may change the status of a Legion child.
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

// LegionLabelRightsText says who may remove the legion label.
const LegionLabelRightsText = "Removing the legion label (case-insensitive) needs a person (a person's own " +
	"credential, not a person's pod token) or the issue's proven project controller, or the entire patch is " +
	"refused with 403 LEGION_LABEL_NOT_PERMITTED. "

// ChildReopenRuleText says who may reopen a child.
const ChildReopenRuleText = "Only a person or the child's project controller can reopen a cancelled child, " +
	"or a closed child in or beneath a listed project. Other requests receive 403 STATUS_WRITE_NOT_PERMITTED. "

// AcceptanceUndoRuleText says how a project's daemon undoes its own acceptance close.
const AcceptanceUndoRuleText = "The issue's proven Legion daemon can use a status-only PATCH with expected_sequence " +
	"to restore the status that preceded its own current acceptance close. It cannot reopen other closes. " +
	"When a person has since closed an ancestor, the undo writes nothing and answers 200 with the issue as it stands, " +
	"so the person's close stays. "

// DependencyConflictText says what a write answers that met other writes of the same parents or dependencies.
const DependencyConflictText = "A write that meets other writes of the same parents or dependencies at each of its attempts " +
	"is 503 WRITE_CONFLICT with Retry-After: it changed nothing, so send the same request again. "

// PriorityText says what an issue's priority decides.
const PriorityText = "an issue priority, P0 to P3. " +
	"Board rank orders admission, the merge window and the next issue. Numeric priority does not. " +
	"These P0 effects remain until a later change retires them: P0 starts bypass ordinary start limits, subject to a separate P0 cap, " +
	"and P0 work uses the high model-gateway class. " +
	"A holder's resolved priority decides which cap counts it and which gateway class it gets."

// CloseBasisPreviewText says what a close may change only in a dry run.
const CloseBasisPreviewText = " A status change to done may carry external_links, repo or parent only with dry_run: true. " +
	"Dispatch checks the proposed comparison basis without storing any discovery or changing the issue. " +
	"A new unjudged merged basis returns 409 ISSUE_CLOSE_BASIS_CHANGED."

// IssueCloseChecksText says what a close answers while a check does not pass.
const IssueCloseChecksText = " A close of an issue with a merged pull request is refused with " +
	"409 ISSUE_CHECKS_NOT_PASSING while any check of its Verification document, including after_merge checks, " +
	"does not pass at the head where dispatch results --issue <KEY> compares it. If every check that does not pass " +
	"could not be read (read_failed), Dispatch returns 503 ISSUE_CHECKS_UNREADABLE and asks the caller to retry. " +
	"Both refusals leave the issue open, name the first ten checks that do not pass and the number of any more, " +
	"and give the command that shows them all. Close the issue once every check passes, or remove checks that no " +
	"longer apply from its Verification document. An issue with no merged pull request or no Verification document " +
	"closes as before. A status change's dry run answers the same check refusal. A real status change checks all " +
	"issues it would close before changing any status. Document versions settled before a recheck are saved even " +
	"if the recheck refuses. Retry 503 ISSUE_CHECKS_CHANGED if the stored inputs keep changing. " +
	"409 ISSUE_CLOSE_BASIS_CHANGED means the close also changes the pull requests that decide its checks; " +
	"save the links, repository, or parent first, then retry."

// ProjectNamesDescription says whom a limited member can name.
const ProjectNamesDescription = "A limited member can name only themselves, the project owner, and people who wrote, acted, or were named on items the member can read in the project. "

// LimitedAssigneeDescription says whom a limited member can assign.
const LimitedAssigneeDescription = ProjectNamesDescription + "Other emails are refused with 400 ASSIGNEE_NOT_ALLOWED. "

// LimitedPrioritiesDescription says what a limited member reads and writes of advances.
const LimitedPrioritiesDescription = "A limited member reads advances empty and advances_revision 0, and their write leaves the issue's advances as they are, whatever priorities or revision it names. "

// LimitedRouteDescription says which route a limited member can set.
const LimitedRouteDescription = "A limited member, or an agent of theirs, can make only an agent the route whose login names the issue's project, or a role whose name gives a project that they see. Any other route, an id or a role that nobody has included, is refused alike with 400 ROUTE_INVALID, unless the issue has that route already. "
