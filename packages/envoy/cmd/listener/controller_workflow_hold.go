package main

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

const defaultBranchRunPattern = contracts.GithubTopicPrefix + "*.*.default_branch.workflow.>"

func defaultBranchRunTopic(topic string) bool {
	return bus.SubjectContains(defaultBranchRunPattern, topic)
}

func heldControllerRole(roles []string) string {
	for _, key := range roles {
		_, role := contracts.ParseRoleClaimKey(key)
		if _, controller := bus.ControllerNoticeLane(role); controller {
			return role
		}
	}
	return ""
}

type heldRoles interface {
	RolesHeldBy(sessionID string) ([]string, error)
}

type controllerRunsHeld struct {
	topics []string
	role   string
	unread error
}

// withholdControllerRuns is plan without its default-branch run topics (defaultBranchRunTopic) that
// the session follows only for its role, when sessionID holds a Legion controller role, and what it
// decided. roleTopics is the registration's role_topics (listenerwire.SubscribeRequest.RoleTopics):
// where the client names them, only a listed default-branch run topic goes. A nil list, from a
// client that names none, says nothing of which topics the session subscribed to itself, so every
// default-branch run topic goes.
//
// The topics leave the session consumer's filter and the row the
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
	if roleTopics != nil && len(roleTopics) == 0 {
		return plan, controllerRunsHeld{}
	}
	held := func(topic string) bool {
		return defaultBranchRunTopic(topic) && (roleTopics == nil || slices.Contains(roleTopics, topic))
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

func (h controllerRunsHeld) withheld() []string {
	if h.unread != nil {
		return nil
	}
	return h.topics
}

func controllerRunWarning(topic, sessionID, role string) string {
	return fmt.Sprintf("%s was removed from the session's interests: %s holds the Legion controller role %s, and a controller follows a workflow run's default-branch subject only where it subscribed to the subject itself and its registration's role_topics leaves the subject out (the Legion daemon sends each failed run of a watched workflow to its alert route); each such run is published on its workflow's own subject too, %s<owner>.<repo>.workflow.<file>.<action>, which a controller follows",
		topic, sessionID, role, contracts.GithubTopicPrefix)
}

const controllerRunLogWindow = time.Duration(math.MaxInt64)

var (
	controllerRunLogs       = leftOutLogLimiter{window: controllerRunLogWindow}
	controllerRunUnreadLogs = leftOutLogLimiter{window: registrationLeftOutLogWindow}
)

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
