package main

// controller_workflow_hold.go keeps from a Legion controller each workflow run's default-branch
// subject it follows only for its role. A Legion daemon from before its alert route names the
// project's watched workflows to its controller, and the controller's plugin of that release
// follows each one's default-branch subject for the controller role; a deployment's role topics can
// name such a subject too. The daemon now sends a failed run of a watched workflow to its alert
// route, and the controller's plugin drops nothing the listener delivers to it, so the listener
// keeps those subjects out of the interests of a session that holds a controller role. A client of
// this release names the topics its session follows only for a role
// (listenerwire.SubscribeRequest.RoleTopics): only a default-branch subject among them goes, and
// each one the session subscribed to itself stays. A client that names none, as every client before
// the field and Claude Code's channel server, gives the listener no word on which topics the session
// subscribed to itself, so for such a session the hold takes the default-branch family whole; the
// plugins of the earlier release that follow watched workflows are among those clients. A
// controller follows every other topic it registers, a workflow's own subject among them, which
// carries each default-branch run too (contracts.GithubEnvelopes). Only the listener sees every
// such registration: a daemon of an earlier release still names the list to its own controller.

import (
	"fmt"
	"log/slog"
	"math"
	"slices"
	"time"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/logging"
	"github.com/sjawhar/envoy/internal/store"
)

// defaultBranchRunPattern is every subject a workflow run of a repository's default branch is
// copied to (contracts.GithubDefaultBranchWorkflowSubject), the subject a watched workflow names.
const defaultBranchRunPattern = contracts.GithubTopicPrefix + "*.*.default_branch.workflow.>"

// defaultBranchRunTopic reports whether every subject topic matches is a default-branch run's
// (defaultBranchRunPattern): one such subject, or a wildcard over them alone. A workflow's own
// subject is no such topic, nor is one that also matches other events, such as a topic over a
// whole repository.
func defaultBranchRunTopic(topic string) bool {
	return bus.SubjectContains(defaultBranchRunPattern, topic)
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

// controllerRunsHeld is what withholdControllerRuns decided for a plan: the default-branch run
// topics it took out and the controller role that made them go, or, where the session's roles
// could not be read, the read's error, with the topics the plan kept. Its zero value took nothing
// and read nothing.
type controllerRunsHeld struct {
	topics []string
	role   string
	// unread is the role read's error; topics are then the default-branch run topics the plan
	// kept, since the read could not say whether the session holds a controller role.
	unread error
}

// withholdControllerRuns is plan without its default-branch run topics (defaultBranchRunTopic) that
// the session follows only for its role, when sessionID holds a Legion controller role, and what it
// decided. roleTopics is the registration's role_topics (listenerwire.SubscribeRequest.RoleTopics):
// where the client names them, a default-branch run topic goes only if they name it, in any form of
// its name (contracts.TopicForms), and every other one is the session's own and stays; nil, from a
// client that names none, says nothing of which topics the session subscribed to itself, so every
// default-branch run topic goes. The topics leave the session consumer's filter and the row the
// write stores (store.InterestPlan.Withheld), the stored row's own included, and the answer names
// each (controllerRunWarning). The roles are read only for a plan that holds such a topic, from the
// role claim copy, which a claim this listener wrote is in at once.
//
// A read the copy cannot answer leaves the plan whole: a refusal would cost the session every topic
// it registers, and a hold would take the subject from a session that may hold no controller role,
// such as one whose own subscription follows a watched workflow. A controller whose plan keeps such
// a topic this way follows it until its next registration whose read answers, which withholds it
// and takes it out of the row.
func withholdControllerRuns(roles heldRoles, sessionID string, plan store.InterestPlan, roleTopics []string) (store.InterestPlan, controllerRunsHeld) {
	held := func(topic string) bool {
		return defaultBranchRunTopic(topic) && (roleTopics == nil || namesTopic(roleTopics, topic))
	}
	runs := slices.DeleteFunc(slices.Clone(plan.Topics), func(topic string) bool { return !held(topic) })
	if len(runs) == 0 {
		return plan, controllerRunsHeld{}
	}
	roleKeys, err := roles.RolesHeldBy(sessionID)
	if err != nil {
		return plan, controllerRunsHeld{topics: runs, unread: err}
	}
	role := heldControllerRole(roleKeys)
	if role == "" {
		return plan, controllerRunsHeld{}
	}
	plan.Topics = slices.DeleteFunc(slices.Clone(plan.Topics), held)
	plan.Withheld = append(slices.Clone(plan.Withheld), runs...)
	return plan, controllerRunsHeld{topics: runs, role: role}
}

// namesTopic reports whether topics name topic in any form of its name (contracts.TopicForms).
func namesTopic(topics []string, topic string) bool {
	forms := contracts.TopicForms(topic)
	return slices.ContainsFunc(topics, func(named string) bool {
		return slices.ContainsFunc(contracts.TopicForms(named), func(form string) bool { return slices.Contains(forms, form) })
	})
}

// withheld is the default-branch run topics the plan took out, none where the role read failed.
func (h controllerRunsHeld) withheld() []string {
	if h.unread != nil {
		return nil
	}
	return h.topics
}

// controllerRunWarning is the answer's warning for topic, a default-branch run topic withheld from
// sessionID, which holds the Legion controller role role.
func controllerRunWarning(topic, sessionID, role string) string {
	return fmt.Sprintf("%s was removed from the session's interests: %s holds the Legion controller role %s, and a controller follows a workflow run's default-branch subject only where it subscribed to the subject itself and its registration's role_topics leaves the subject out (the Legion daemon sends each failed run of a watched workflow to its alert route); each such run is published on its workflow's own subject too, %s<owner>.<repo>.workflow.<file>.<action>, which a controller follows",
		topic, sessionID, role, contracts.GithubTopicPrefix)
}

// controllerRunLogWindow is how long a registration's line for one session and one withheld topic
// stands before the same pair is logged again: for the process's life, so the line is logged once
// per session. A plugin sends every topic it follows again on each heartbeat, and a plugin of an
// earlier release keeps a withheld subject among them, so a line per registration would repeat
// every 90 s for as long as the session runs, while each answer names the topic again
// (controllerRunWarning). The memory holds one entry per controller session and default-branch
// topic it registered since the process started.
const controllerRunLogWindow = time.Duration(math.MaxInt64)

// controllerRunLogs limits the line of a withheld topic (controllerRunLogWindow), and
// controllerRunUnreadLogs the line of a topic a failed role read kept, once per session and topic
// an hour, as registrationLeftOutLogs limits a left-out topic's line: a role claim view that
// cannot answer is a state of the process that ends, and a later failure is worth its own line.
var (
	controllerRunLogs       = leftOutLogLimiter{window: controllerRunLogWindow}
	controllerRunUnreadLogs = leftOutLogLimiter{window: registrationLeftOutLogWindow}
)

// logControllerRuns logs what withholdControllerRuns decided for sessionID's registration, each
// topic within its limiter (controllerRunLogs, controllerRunUnreadLogs). A plan it left alone logs
// nothing.
func logControllerRuns(logger *logging.Logger, sessionID string, held controllerRunsHeld) {
	if logger == nil {
		return
	}
	for _, topic := range held.topics {
		switch {
		case held.unread != nil:
			if controllerRunUnreadLogs.allow(sessionID, topic) {
				logger.Warn("listener registered a workflow run's default-branch subject without reading whether the session holds a Legion controller role",
					slog.String("session_id", sessionID), slog.String("topic", topic), slog.String("error", held.unread.Error()))
			}
		case controllerRunLogs.allow(sessionID, topic):
			logger.Warn("listener kept a workflow run's default-branch subject out of a Legion controller's interests",
				slog.String("session_id", sessionID), slog.String("topic", topic), slog.String("role", held.role))
		}
	}
}
