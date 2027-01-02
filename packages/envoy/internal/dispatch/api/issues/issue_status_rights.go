package issues

const ChildStatusRightsText = "In projects the parent-status rule lists, a status change on a Legion child needs " +
	"a person, its proven project controller, or its proven managing architect for a permitted move. " +
	"In every project, the only agent session that can move a Legion child to testing or needs_review is the child's own proven architect; " +
	"in a listed project it can make that move from an active status when the parent does not change. " +
	"A person, the proven project controller and the project's daemon keep their rights to these moves. " +
	"The managing architect can move an unstarted and unpaused child from triage to todo. " +
	"In listed projects and projects with proven sessions enabled, the managing architect can move an active child to backlog. " +
	"The same session can return that child to todo if the child can run and the parent is unchanged. " +
	"Only a person or the project's controller can resume a child they stopped or a child whose move to backlog by its parent Dispatch cannot verify. " +
	"The daemon keeps lifecycle writes for children already in Todo or in flight. " +
	"A move of a Legion root to backlog in a listed project also needs a person or its proven controller. " +
	"With proven sessions enabled, a move of Legion work to triage, icebox, backlog or done, or a parent change, " +
	"needs a person or its proven controller. The managing architect can move its active child to backlog or move work inside its own Legion tree. " +
	"The daemon's status writes still follow the listed-project rule. The other requirements for changing parents still apply. " +
	"A refusal is 403 STATUS_WRITE_NOT_PERMITTED. The status_role on an event records the permission used to move the child to backlog, stop it or admit it. "

const legionLabelRightsText = "Removing the legion label (case-insensitive) needs a person (a person's own " +
	"credential, not a person's pod token) or the issue's proven project controller, or the entire patch is " +
	"refused with 403 LEGION_LABEL_NOT_PERMITTED. "
