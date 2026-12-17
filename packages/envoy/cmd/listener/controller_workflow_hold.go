package main

// controller_workflow_hold.go keeps GitHub workflow runs from a Legion controller. The
// controller's plugin drops nothing the listener delivers to it, so what reaches the controller is
// what its consumer follows. A Legion daemon from before its alert route names the project's
// watched workflows to the controller, and the controller's plugin of that release follows each
// one's default-branch subject for the controller role; a deployment's role topics can name such a
// subject too. The daemon now sends a failed run of a watched workflow to its alert route, and a
// controller is told no workflow run, so the listener keeps every workflow run topic out of the
// interests of a session that holds a controller role, whatever put the topic there. Only the
// listener sees every such registration: a daemon of an earlier release still names the list to
// its own controller.

import (
	"fmt"
	"slices"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/store"
)

// workflowRunPatterns are the subjects a GitHub workflow run is published on: its workflow's own
// subject (contracts.GithubWorkflowSubject) and, for a run on its repository's default branch, the
// default-branch subject (contracts.GithubDefaultBranchWorkflowSubject), which a watched workflow
// names.
var workflowRunPatterns = []string{
	contracts.GithubTopicPrefix + "*.*.workflow.>",
	contracts.GithubTopicPrefix + "*.*.default_branch.workflow.>",
}

// workflowRunTopic reports whether every subject topic matches is a workflow run's
// (workflowRunPatterns): one run subject, or a wildcard over runs alone. A topic that also matches
// other events, such as one over a whole repository, is no such topic.
func workflowRunTopic(topic string) bool {
	return slices.ContainsFunc(workflowRunPatterns, func(pattern string) bool {
		return bus.SubjectContains(pattern, topic)
	})
}

// heldControllerRole is the first Legion controller role among roles, the role claim keys a
// session holds (store.Registry.RolesHeldBy), read in either form of its name
// (contracts.ParseRoleClaimKey), and "" when roles hold none.
func heldControllerRole(roles []string) string {
	for _, key := range roles {
		_, role := contracts.ParseRoleClaimKey(key)
		if _, controller := bus.ControllerNoticeLane(role); controller {
			return role
		}
	}
	return ""
}

// heldRoles reads the roles a session holds (store.Registry.RolesHeldBy).
type heldRoles interface {
	RolesHeldBy(sessionID string) ([]string, error)
}

// controllerRunsHeld is what withholdControllerRuns took out of a plan: the workflow run topics
// and the controller role that made them go. Its zero value took nothing.
type controllerRunsHeld struct {
	topics []string
	role   string
}

// withholdControllerRuns is plan without its workflow run topics (workflowRunTopic) when sessionID
// holds a Legion controller role, and what it took. The topics leave the session consumer's filter
// and the row the write stores (store.InterestPlan.Withheld), the stored row's own included, and
// the answer names each (controllerRunWarning). The roles are read only for a plan that holds such
// a topic, from the role claim copy, which a claim this listener wrote is in at once. A read the
// copy cannot answer is the error, and the registration is refused 503 rather than stored with a
// topic the session may not follow: the client registers again.
func withholdControllerRuns(roles heldRoles, sessionID string, plan store.InterestPlan) (store.InterestPlan, controllerRunsHeld, error) {
	runs := slices.DeleteFunc(slices.Clone(plan.Topics), func(topic string) bool { return !workflowRunTopic(topic) })
	if len(runs) == 0 {
		return plan, controllerRunsHeld{}, nil
	}
	held, err := roles.RolesHeldBy(sessionID)
	if err != nil {
		return store.InterestPlan{}, controllerRunsHeld{}, fmt.Errorf("decide whether %s holds a Legion controller role, which follows no workflow run: %w", sessionID, err)
	}
	role := heldControllerRole(held)
	if role == "" {
		return plan, controllerRunsHeld{}, nil
	}
	plan.Topics = slices.DeleteFunc(slices.Clone(plan.Topics), workflowRunTopic)
	plan.Withheld = append(slices.Clone(plan.Withheld), runs...)
	return plan, controllerRunsHeld{topics: runs, role: role}, nil
}

// controllerRunWarning is the answer's warning for topic, a workflow run topic withheld from
// sessionID, which holds the Legion controller role role.
func controllerRunWarning(topic, sessionID, role string) string {
	return fmt.Sprintf("%s was removed from the session's interests: %s holds the Legion controller role %s, and a controller follows no GitHub workflow run (the Legion daemon sends each failed run of a watched workflow to its alert route)",
		topic, sessionID, role)
}
