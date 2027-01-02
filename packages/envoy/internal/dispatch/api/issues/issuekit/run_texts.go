package issuekit

const StepMembersText = "rating and " +
	"rating_reason a retro's alone, experiment and variant the experiment a draw put the issue in and the " +
	"variant it drew there, start_commit, end_commit and fix_check the commits the run's task's head was at " +
	"when it started and when it ended and the block id of the CI check a fix run fixes, and repo and " +
	"pull_request the pull request the run worked on, its repository as owner/name and its number, each null " +
	"where the run holds none"

const HiddenRunText = "A run that an agent of a private project recorded is left out for a caller who cannot see that " +
	"project, and attempt counts the runs that are left. "

const ContinuedRunText = "A run of the older form that an import carried on as a taken run keeps its id, task, step, kind, generation and " +
	"attempt. Once the taken run has ended or is retired, it has that run's end: ended_at, result, report, " +
	"end_commit, rating and rating_reason, and its agent, session, model, start_commit, repo and pull_request where it names them. "

const (
	IssueRoleHolderOrderText = "holders, Legion's six roles in workflow order and then each other role, a " +
		"role the issue's plan defines, by name, [] when no session "
	SeenIssueRoleHoldersText = IssueRoleHolderOrderText + "that the caller may see holds a role"
)
