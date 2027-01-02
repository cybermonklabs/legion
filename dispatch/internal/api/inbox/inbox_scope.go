package inbox

import (
	"slices"
	"strings"

	"github.com/cybermonklabs/legion/dispatch/internal/api/apicode"
	"github.com/cybermonklabs/legion/dispatch/internal/api/core"
	"github.com/cybermonklabs/legion/dispatch/internal/platform/routing"
	"github.com/cybermonklabs/legion/dispatch/internal/pmdoc"
)

var inboxReadPriorityLevels = map[string]int32{"P0": 0, "P1": 1, "P2": 2, "P3": 3}

const inboxThreadTypeCheckIn = "check-in"

type inboxScopeFilters struct {
	Priority []string `json:"priority"`
	Urgency  []string `json:"urgency" closedset:"urgency_filter"`
	Project  []string `json:"project"`
	Issue    string   `json:"issue"`
	Artifact string   `json:"artifact"`
}

func (filters inboxScopeFilters) narrows() bool {
	return len(filters.Priority) > 0 || len(filters.Urgency) > 0 || len(filters.Project) > 0 ||
		filters.Issue != "" || filters.Artifact != ""
}

type inboxThreadFilters struct {
	Kind []string `json:"kind"`
	inboxScopeFilters
}

func (filters inboxThreadFilters) narrows() bool {
	return len(filters.Kind) > 0 || filters.inboxScopeFilters.narrows()
}

type inboxTypedThreadFilters struct {
	Type []string `json:"type"`
	inboxScopeFilters
}

type inboxReadScope struct {
	reply, agent bool
	credential   []byte
	types        []string
	priorities   []int32
	priorityNone bool
	projects     []string
	projectNone  bool
	urgencyNone  bool
	issue        string
	artifact     *string
}

var inboxThreadTypes = []string{"question", "decision", "approval", "comment", inboxThreadTypeCheckIn, "message", myReplyKindAgent}

func parseThreadTypes(values []string) (reply, agent bool, types []string, err error) {
	if len(values) == 0 {
		return false, false, nil, core.Errorf(apicode.InvalidQuery,
			"type is required: name one or more of %s", strings.Join(inboxThreadTypes, ", "))
	}
	for _, value := range values {
		name := strings.TrimSpace(value)
		switch {
		case name == myReplyKindAgent:
			agent = true
		case slices.Contains(inboxThreadTypes, name):
			reply = true
			if !slices.Contains(types, name) {
				types = append(types, name)
			}
		default:
			return false, false, nil, core.Errorf(apicode.InvalidQuery,
				"type takes %s", strings.Join(inboxThreadTypes, ", "))
		}
	}
	if len(types) == len(inboxThreadTypes)-1 {
		types = nil
	}
	return reply, agent, types, nil
}

func parseInboxReadScope(input inboxThreadFilters) (inboxReadScope, error) {
	reply, agent, err := parseThreadKinds(input.Kind)
	if err != nil {
		return inboxReadScope{}, err
	}
	if !reply && !agent {
		reply, agent = true, true
	}
	scope, err := parseInboxScopeFilters(input.inboxScopeFilters)
	if err != nil {
		return scope, err
	}
	scope.reply, scope.agent = reply, agent
	return scope, nil
}

func parseInboxTypedScope(input inboxTypedThreadFilters) (inboxReadScope, error) {
	reply, agent, types, err := parseThreadTypes(input.Type)
	if err != nil {
		return inboxReadScope{}, err
	}
	scope, err := parseInboxScopeFilters(input.inboxScopeFilters)
	if err != nil {
		return scope, err
	}
	scope.reply, scope.agent, scope.types = reply, agent, types
	return scope, nil
}

func parseInboxScopeFilters(input inboxScopeFilters) (inboxReadScope, error) {
	scope := inboxReadScope{priorityNone: true, projectNone: true, urgencyNone: true}
	if len(input.Priority) > 0 {
		scope.priorities, scope.priorityNone = []int32{}, false
		for _, value := range input.Priority {
			name := strings.TrimSpace(value)
			if name == routing.QueryNone {
				scope.priorityNone = true
				continue
			}
			level, known := inboxReadPriorityLevels[name]
			if !known {
				return scope, core.Errorf(apicode.InvalidQuery,
					"priority takes P0, P1, P2, P3 and %s", routing.QueryNone)
			}
			scope.priorities = append(scope.priorities, level)
		}
	}
	if len(input.Urgency) > 0 {
		scope.urgencyNone = false
		for _, value := range input.Urgency {
			name := strings.TrimSpace(value)
			if name == routing.QueryNone {
				scope.urgencyNone = true
				continue
			}
			if !slices.Contains(pmdoc.AskUrgencyChoices, name) {
				return scope, core.Errorf(apicode.InvalidQuery,
					"urgency takes low, med, high, blocking and %s", routing.QueryNone)
			}
		}
	}
	if len(input.Project) > 0 {
		scope.projects, scope.projectNone = []string{}, false
		for _, value := range input.Project {
			key := strings.TrimSpace(value)
			if key == routing.QueryNone {
				scope.projectNone = true
				continue
			}
			scope.projects = append(scope.projects, key)
		}
	}
	issue, artifact, err := parseThreadOwner(input.Issue, input.Artifact)
	if err != nil {
		return scope, err
	}
	scope.issue, scope.artifact = issue, artifact
	return scope, nil
}

func (scope inboxReadScope) wantsReplyThreads() bool {
	return scope.reply && scope.urgencyNone
}

func (scope inboxReadScope) wantsAgentThreads() bool {
	return scope.agent && scope.urgencyNone && scope.priorityNone && scope.projectNone &&
		scope.issue == "" && scope.artifact == nil
}
