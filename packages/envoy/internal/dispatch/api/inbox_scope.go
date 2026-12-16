package api

import (
	"slices"
	"strings"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
)

// The narrowing the Inbox's filter writes into the list route's query, as the write routes over
// its rows read it off their body: the mark-all (inboxReadRequest, inboxTypedReadRequest) and the
// dismissal (inboxDismissRequest, inboxTypedDismissRequest, api/inbox_dismiss_handlers.go). Each
// request carries the shared fields once (inboxScopeFilters) beside its own selection of rows - the
// kinds of the routes by kind (inboxThreadFilters), the thread types of the routes by type
// (inboxTypedThreadFilters) - and every route reads the shared fields with one parser
// (parseInboxScopeFilters), so no two can drift into refusing different requests.

// inboxReadPriorityLevels are the priorities a request names, as the Inbox's filter writes them,
// against the priority each stands for, the one a thread's issue resolves to. inboxReadNone is the
// value that stands for the absence of one: a thread whose issue resolves no priority, a thread on
// a project document, which has no issue at all, and every Agent row, which has neither issue nor
// project.
var inboxReadPriorityLevels = map[string]int32{"P0": 0, "P1": 1, "P2": 2, "P3": 3}

const inboxReadNone = "none"

// inboxScopeFilters are the fields every request variant narrows by beside its selection of rows.
// Every list is optional and an absent one means every value. Embedded in each variant, they are
// members of its JSON body as they were spelled in each.
type inboxScopeFilters struct {
	Priority []string `json:"priority"`
	Urgency  []string `json:"urgency"`
	Project  []string `json:"project"`
	Issue    string   `json:"issue"`
	Artifact string   `json:"artifact"`
}

// narrows is whether a request carries any of them.
func (filters inboxScopeFilters) narrows() bool {
	return len(filters.Priority) > 0 || len(filters.Urgency) > 0 || len(filters.Project) > 0 ||
		filters.Issue != "" || filters.Artifact != ""
}

// inboxThreadFilters is the narrowing of the routes by kind, POST /api/v1/me/inbox/read and POST
// /api/v1/me/inbox/dismiss: the kinds, and the shared fields.
type inboxThreadFilters struct {
	Kind []string `json:"kind"`
	inboxScopeFilters
}

// narrows is whether a request carries any of them, which is what a request that names its own
// rows may not do (dismissInbox).
func (filters inboxThreadFilters) narrows() bool {
	return len(filters.Kind) > 0 || filters.inboxScopeFilters.narrows()
}

// inboxTypedThreadFilters is the narrowing of the two routes by type, POST
// /api/v1/me/inbox/read-by-type and POST /api/v1/me/inbox/dismiss-by-type: the thread types the
// Inbox's Type filter draws a row as (inboxThreadTypes), in place of kind, and the shared fields.
// A list narrowed to Comment and Message holds no ask's thread, which kind cannot say. Type is
// required and rides on routes of its own rather than on the routes by kind: a build that serves no
// route by type answers it 404, where it would drop a type member of a body by kind and write every
// thread of the kind (decodeJSON, api/server.go).
type inboxTypedThreadFilters struct {
	Type []string `json:"type"`
	inboxScopeFilters
}

// inboxReadScope is one request's narrowing, read off its body. A nil priorities, projects or
// types list is every value; priorityNone and projectNone say whether a row carrying neither is in
// the set, which is what decides whether an Agent row - no issue, no project, no urgency - can be
// marked at all.
type inboxReadScope struct {
	reply, agent bool
	// types are the Reply rows' types a request by type names (inboxThreadTypes less agent), nil
	// for every one: a request by kind, and one by type that names every one of them, narrows the
	// Reply rows by none.
	types        []string
	priorities   []int32
	priorityNone bool
	projects     []string
	projectNone  bool
	// urgencyNone is false only when the request names urgencies and none of them is "none".
	// A Reply row and an Agent row carry no urgency - only an ask the Inbox lists in Waiting on
	// you does - so such a request matches no thread and the route marks nothing.
	urgencyNone bool
	issue       string
	artifact    *string
	// seen is the projects the caller reads (callerProjects), which the Reply read binds
	// (inboxReplyMatchQuery), so a request matches no thread of a project the caller does not
	// read, whatever it narrows to. Each route sets it once it has read its body.
	seen []byte
}

// inboxThreadTypes are the types the Inbox draws a thread row as, which a request's type names:
// an ask's thread the type of its ask (askThreadTypeOf, api/replies.go), a comment thread and an
// issue message thread by their kinds, and an Agent row. Every one but agent is a Reply row's.
var inboxThreadTypes = []string{"question", "decision", "approval", "comment", "message", myReplyKindAgent}

// parseThreadTypes reads a request's type: whether it names a Reply row's type, the Reply rows'
// types it names, nil where it names every one of them, and whether it names agent. A value named
// twice counts once, and any other value is refused, the empty one included, and so is a type
// that names none, since a route by type with no type would be the route by kind's every thread.
func parseThreadTypes(values []string) (reply, agent bool, types []string, err error) {
	if len(values) == 0 {
		return false, false, nil, errorf(apicode.InvalidQuery,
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
			return false, false, nil, errorf(apicode.InvalidQuery,
				"type takes %s", strings.Join(inboxThreadTypes, ", "))
		}
	}
	if len(types) == len(inboxThreadTypes)-1 {
		types = nil
	}
	return reply, agent, types, nil
}

// parseInboxReadScope reads the narrowing of a route by kind. kind defaults to both, unlike the
// list route's default of reply alone: the button sits over one list of both kinds, and a person
// who has filtered nothing means all of it.
func parseInboxReadScope(input inboxThreadFilters) (inboxReadScope, error) {
	reply, agent, err := parseThreadKinds(input.Kind)
	if err != nil {
		return inboxReadScope{}, err
	}
	// A request that named no kind means both of them, which is this route's default alone: the
	// list route's is reply.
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

// parseInboxTypedScope reads the narrowing of a route by type: the thread types it names in place
// of the kinds, and the shared fields.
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

// parseInboxScopeFilters reads the shared fields into a scope that selects no rows yet: its
// caller sets reply, agent and types from its own selection.
func parseInboxScopeFilters(input inboxScopeFilters) (inboxReadScope, error) {
	scope := inboxReadScope{priorityNone: true, projectNone: true, urgencyNone: true}
	if len(input.Priority) > 0 {
		scope.priorities, scope.priorityNone = []int32{}, false
		for _, value := range input.Priority {
			name := strings.TrimSpace(value)
			if name == inboxReadNone {
				scope.priorityNone = true
				continue
			}
			level, known := inboxReadPriorityLevels[name]
			if !known {
				return scope, errorf(apicode.InvalidQuery,
					"priority takes P0, P1, P2, P3 and %s", inboxReadNone)
			}
			scope.priorities = append(scope.priorities, level)
		}
	}
	if len(input.Urgency) > 0 {
		scope.urgencyNone = false
		for _, value := range input.Urgency {
			name := strings.TrimSpace(value)
			if name == inboxReadNone {
				scope.urgencyNone = true
				continue
			}
			if !validUrgency(name) {
				return scope, errorf(apicode.InvalidQuery,
					"urgency takes low, med, high, blocking and %s", inboxReadNone)
			}
		}
	}
	if len(input.Project) > 0 {
		scope.projects, scope.projectNone = []string{}, false
		for _, value := range input.Project {
			key := strings.TrimSpace(value)
			if key == inboxReadNone {
				scope.projectNone = true
				continue
			}
			scope.projects = append(scope.projects, key)
		}
	}
	// The owner narrowing is the list route's (parseThreadOwner), read from the body rather than
	// the query.
	issue, artifact, err := parseThreadOwner(input.Issue, input.Artifact)
	if err != nil {
		return scope, err
	}
	scope.issue, scope.artifact = issue, artifact
	return scope, nil
}

// wantsReplyThreads and wantsAgentThreads say which of the two reads this scope can match a row
// in. An Agent row carries no issue, no document, no project, no priority and no urgency, so any
// narrowing to one of those leaves it out, exactly as the list route leaves it out of an
// owner-narrowed page.
func (scope inboxReadScope) wantsReplyThreads() bool {
	return scope.reply && scope.urgencyNone
}

func (scope inboxReadScope) wantsAgentThreads() bool {
	return scope.agent && scope.urgencyNone && scope.priorityNone && scope.projectNone &&
		scope.issue == "" && scope.artifact == nil
}
