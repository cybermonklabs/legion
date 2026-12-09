package api

import (
	"fmt"
	"net/http"
	"slices"
	"strings"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/plan"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/reviewround"
)

// stepReportRefusal is the one rule of what a report of a step carries, which both reports of a
// step take: a worker's completion and the owner's report of a step of its own (completeStep).
// role is the role of the place the report ends, the step's role or the role of the retro; retro is
// whether that place is the retro; reviewByVerdict is whether no review on GitHub decides a
// reviewer's step there: an issue with no pull request record, in any state, and the owner's step;
// noImplementation is whether the issue's task has no step of the type implementation
// (taskOfNoImplementation), where no pull request can be opened; issue names it in a sentence. It is
// nil where the report carries what its place asks, and each refusal is a 400 its caller writes
// before anything is read further or recorded. The review a registered reviewer submits on GitHub
// is untouched: it is no report of a step.
//
//   - MISSING_FIELD commit: the implementer, the merger and a role of the deployment report the
//     commit they stand on or read, and so does every step that reports a verdict but the tester's:
//     a step of the type review records the commit it read. In a task with no step of the type
//     implementation the tester and the planner report theirs too, so the step after them, an
//     owner's review step or a fresh agent of acceptance among them, has a commit to read: the
//     default steps and every plan with an implementer keep the rule before, so a default planner,
//     which reports before any pull request exists, is taken with no commit. A retro needs none.
//   - VERDICT_ROLE_FORBIDDEN on the retro: a retro passes or fails nothing, so its report sends the
//     rating of the plan and no verdict.
//   - TESTER_VERDICT_REQUIRED: the tester reports pass or fail.
//   - STEP_VERDICT_REQUIRED: a role claim.IsDeploymentRole names (a role of the deployment or of the
//     plan) and the role acceptance report pass or fail, and so does a reviewer where no review on
//     GitHub decides its step: on an issue with no pull request record, where none can exist, and in
//     the owner's step, which no review on GitHub ends.
//   - VERDICT_ROLE_FORBIDDEN: any other report names no verdict.
func stepReportRefusal(role claim.Role, retro, reviewByVerdict, noImplementation bool, verdict, commit, issue string) *intake.Refusal {
	deployment := claim.IsDeploymentRole(role)
	verdictStep := !retro && (deployment || role == claim.RoleAcceptance || role == claim.RoleReviewer && reviewByVerdict)
	readsAhead := !retro && noImplementation && (role == claim.RoleTester || role == claim.RolePlanner)
	if !retro && (role == claim.RoleImplementer || role == claim.RoleMerger || deployment || verdictStep || readsAhead) && strings.TrimSpace(commit) == "" {
		return &intake.Refusal{Status: 400, Code: "MISSING_FIELD", Message: "commit is required"}
	}
	if retro {
		if verdict != "" {
			return &intake.Refusal{Status: 400, Code: "VERDICT_ROLE_FORBIDDEN", Message: fmt.Sprintf("the retro of %s rates its plan and reports no verdict; nothing was recorded", issue)}
		}
		return nil
	}
	valid := verdict == "pass" || verdict == "fail"
	switch {
	case role == claim.RoleTester && !valid:
		return &intake.Refusal{Status: 400, Code: "TESTER_VERDICT_REQUIRED", Message: "tester verdict must be pass or fail"}
	case verdictStep && !valid:
		return &intake.Refusal{Status: 400, Code: "STEP_VERDICT_REQUIRED", Message: fmt.Sprintf("a step of the role %s reports the verdict pass or fail; nothing was recorded", role)}
	case role != claim.RoleTester && !verdictStep && verdict != "":
		return &intake.Refusal{Status: 400, Code: "VERDICT_ROLE_FORBIDDEN", Message: "this step ends without a verdict; nothing was recorded"}
	}
	return nil
}

// taskOfNoImplementation says whether task, an issue's task on its plan rows steps ("" for an issue
// with no plan rows, which walks the default steps), has no step of the type implementation: no
// step of it opens a pull request, so every report of its steps carries the commit it stands on
// or read (stepReportRefusal).
func taskOfNoImplementation(task string, steps []record.PlanStep) bool {
	return task != "" && !slices.ContainsFunc(steps, func(step record.PlanStep) bool { return step.Type == plan.TypeImplementation })
}

// namedCommit is the `commit` a sign_off or a request_backward_move names (reviewCommitContract),
// or a complete_step names, "" where it names none. A commit of any other shape than GitHub's
// spelling of a head, 40 lower-case hexadecimal characters (reviewround.IsHead), the empty string
// among them, is refused 400 INVALID_COMMIT, recording nothing, and namedCommit answers false: the
// workflow holds the commit to the heads the record's merge forwards name, and a commit spelled
// otherwise names none.
func (s *server) namedCommit(w http.ResponseWriter, r *http.Request, commit *string) (string, bool) {
	if commit == nil {
		return "", true
	}
	if !reviewround.IsHead(*commit) {
		s.writeFailure(w, r, http.StatusBadRequest, "INVALID_COMMIT", "commit must be 40 lower-case hexadecimal characters; nothing was recorded")
		return "", false
	}
	return *commit, true
}

// commitRequired says whether the plugin contract token's claim recorded at its registration is at
// or above reviewCommitContract's entry, whose plugin sends `commit`: an owner's sign_off or
// request_backward_move that names none where its step waited for a merge forward that landed is
// refused OWNER_COMMIT_REQUIRED for such a caller alone (the fact's CommitRequired, which
// workflow's ownersReviewedCommit reads), since a plugin
// below the entry cannot send the field. A claim the daemon supervises no machine of records no
// contract, and is read as below it.
func (s *server) commitRequired(token claim.Token) bool {
	machine, running := s.supervisor.Machine(token)
	return running && machine.Claim().PluginContract >= entryNumber(reviewCommitContract)
}
