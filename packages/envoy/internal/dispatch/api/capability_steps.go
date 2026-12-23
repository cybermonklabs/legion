package api

// capability_steps.go plans a capability check's steps: the bindings the call takes, from the
// declarations the server holds (the going catalogue's /api/v2 bindings of a tool, or a mounted
// route's command binding), each with the path and the body the call sends, and the gaps, the
// parts of the call no declared step covers.

import (
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"net/http"
	"net/url"
	"reflect"
	"slices"
	"strconv"
	"strings"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/goingtools"
	"github.com/sjawhar/envoy/internal/dispatch/toolspec"
)

// gapReason is why a part of a call has no step the check can judge: no declaration holds the
// command or covers the step's route, no declared step reads one of its inputs, or its arguments
// fill no route.
type gapReason string

const (
	gapNoDeclaration    gapReason = "NO_DECLARATION"
	gapInputNotDeclared gapReason = "INPUT_NOT_DECLARED"
	gapRouteNotChosen   gapReason = "ROUTE_NOT_CHOSEN"
)

// noDeclarationGap is a command, or a step's route, that no declaration covers, and why.
func noDeclarationGap(command, why string) capabilityGapAnswer {
	return capabilityGapAnswer{Reason: gapNoDeclaration, Input: command, Message: why}
}

// inputNotDeclaredGap is an input of the call that no declared step reads.
func inputNotDeclaredGap(input string) capabilityGapAnswer {
	return capabilityGapAnswer{Reason: gapInputNotDeclared, Input: input,
		Message: input + " is an input no declared step of the call reads, so no verdict here says what the call does with it"}
}

// routeNotChosenGap is a call whose arguments fill no route of its command, and what each route
// wanted.
func routeNotChosenGap(wanted string) capabilityGapAnswer {
	return capabilityGapAnswer{Reason: gapRouteNotChosen, Message: wanted}
}

// planCapabilitySteps plans the steps of request's call for caller: actor, taken out of the
// policy first, is the acting session a step's body takes, and the rest of the policy and the
// targets are the call's arguments, a name in both refused 400 INVALID_BODY. A command with a
// space is a route's command binding path (cliBindingSteps), any other a tool of the going
// catalogue (goingSteps), and one neither holds is a NO_DECLARATION gap saying why. A step of a
// route no judge covers (declareCapabilityJudge) is no step but a NO_DECLARATION gap naming the
// route. actor goes into each step whose body declares it, and into no other; an actor in targets
// is refused 400 INVALID_BODY, so the acting session has one source.
func (s *server) planCapabilitySteps(ctx context.Context, q queryer, caller ruleCaller, request capabilityCheckRequest) ([]plannedStep, []capabilityGapAnswer, error) {
	if _, named := request.Targets["actor"]; named {
		return nil, nil, errorf(apicode.InvalidBody, "actor is named in targets: the acting session is policy.actor, so name it there alone")
	}
	arguments := make(map[string]any, len(request.Targets)+len(request.Policy))
	for name, target := range request.Targets {
		arguments[name] = target
	}
	for _, name := range slices.Sorted(maps.Keys(request.Policy)) {
		if name == "actor" {
			continue
		}
		if _, named := request.Targets[name]; named {
			return nil, nil, errorf(apicode.InvalidBody, "%s is named in both targets and policy: name each argument of the call once", name)
		}
		arguments[name] = request.Policy[name]
	}
	var steps []plannedStep
	var gaps []capabilityGapAnswer
	if strings.Contains(request.Command, " ") {
		var held bool
		if steps, gaps, held = cliBindingSteps(s.capabilityRoutes, request.Command, arguments); !held {
			return nil, []capabilityGapAnswer{noDeclarationGap(request.Command, noDeclarationReason(request.Command))}, nil
		}
	} else {
		entry, held := s.goingV2.Lookup(request.Command)
		if !held {
			return nil, []capabilityGapAnswer{noDeclarationGap(request.Command, noDeclarationReason(request.Command))}, nil
		}
		var err error
		if steps, gaps, err = goingSteps(s.capabilityRoutes, entry, arguments, caller.session); err != nil {
			return nil, nil, err
		}
	}
	actor, acting := request.Policy["actor"]
	judged := make([]plannedStep, 0, len(steps))
	for _, step := range steps {
		name := step.route.Method + " " + step.route.Pattern
		if _, declared := judgedRoutes[name]; !declared {
			gaps = append(gaps, noDeclarationGap(name, "no judge of the capability route runs this route's rules yet, so no verdict here says whether its call would be refused"))
			continue
		}
		if acting {
			body, err := withStepActor(step, actor)
			if err != nil {
				return nil, nil, err
			}
			step.body = body
		}
		judged = append(judged, step)
	}
	return judged, gaps, nil
}

// noDeclarationReason says why no declaration holds command: the going catalogue leaves the tool
// out, with its reason, the tool waits for an /api/v2 route, it is a read, or nothing names it.
func noDeclarationReason(command string) string {
	for _, left := range goingToolsLeftOut {
		if left.Tool == command {
			return "the going catalogue leaves " + command + " out, so no declaration covers it: " + left.Reason
		}
	}
	if rows, writes := goingtools.WritesV2()[command]; writes && len(rows) == 0 {
		return command + " has no /api/v2 route yet, and its /api/v1 route is no declaration, so no declaration covers it"
	}
	if slices.ContainsFunc(toolspec.DispatchTools, func(tool toolspec.DispatchTool) bool { return tool.Name == command }) {
		return command + " is a read, which the going catalogue maps to no write, so no declaration covers it"
	}
	return "no tool spec and no command binding of a mounted route is named " + strconv.Quote(command) + ", so no declaration covers it"
}

// goingSteps is the step a call of entry, the going catalogue's action, with arguments takes, as
// GoingCaller.Do sends it for a caller acting as session ("" for none): each argument the tool
// spec does not declare is an INPUT_NOT_DECLARED gap, and so is an argument only the command line
// performs (goingCLIOnly); a value the spec refuses, and a call checkGoingOneOf refuses, are 400
// INVALID_BODY, as Do refuses them before it sends anything; a required argument left out is no
// refusal, since a client sends no prose and no file bytes to a check. The arguments that fill no
// row are a ROUTE_NOT_CHOSEN gap. The step's body is goingRequestBody's; each argument it leaves
// out, one the row sends nowhere (goingtools.Member.Unsent) or one that joins an object no other
// argument of the call started (goingtools.Member.Joins), is an INPUT_NOT_DECLARED gap, and so is each member of
// the body the step's decoder does not declare.
func goingSteps(routes []apiRoute, entry GoingAction, arguments map[string]any, session string) ([]plannedStep, []capabilityGapAnswer, error) {
	declared := make(map[string]toolspec.ToolField, len(entry.Request))
	for _, field := range entry.Request {
		declared[field.Name] = field
	}
	var gaps []capabilityGapAnswer
	called := make(map[string]any, len(arguments))
	for _, name := range slices.Sorted(maps.Keys(arguments)) {
		field, takes := declared[name]
		if !takes || (entry.Action == goingCLIOnly.action && name == goingCLIOnly.argument) {
			gaps = append(gaps, inputNotDeclaredGap(name))
			continue
		}
		if reason := checkGoingValue(field, arguments[name]); reason != "" {
			return nil, nil, errorf(apicode.InvalidBody, "argument %q %s", name, reason)
		}
		called[name] = arguments[name]
	}
	if reason := checkGoingOneOf(entry.Action, called); reason != "" {
		return nil, nil, errorf(apicode.InvalidBody, "%s: %s", entry.Action, reason)
	}
	route, path, chosen := chooseGoingRoute(entry, called, session)
	if !chosen {
		return nil, append(gaps, routeNotChosenGap(goingNoRouteReason(entry))), nil
	}
	values := make(stepPath, len(route.path))
	for placeholder, argument := range route.path {
		if argument == goingtools.CallerSession {
			values[placeholder] = session
			continue
		}
		values[placeholder] = called[argument].(string)
	}
	mounted := routeMountedAt(routes, route.Method, route.Pattern)
	body := goingRequestBody(entry, route, called, apiV2)
	for _, name := range slices.Sorted(maps.Keys(called)) {
		member := route.members[name]
		if member.Unsent != "" || (member.Joins && !goingJoinStarted(body, member.To)) {
			gaps = append(gaps, inputNotDeclaredGap(name))
		}
	}
	encoded, err := json.Marshal(body)
	if err != nil {
		return nil, nil, fmt.Errorf("encode the body of %s: %w", entry.Action, err)
	}
	if members, read := stepBodyMembers(mounted, values, encoded); read {
		for _, member := range slices.Sorted(maps.Keys(body)) {
			if !declaresMember(members, member) {
				gaps = append(gaps, inputNotDeclaredGap(member))
			}
		}
	}
	return []plannedStep{{route: mounted, path: path, values: values, body: encoded}}, gaps, nil
}

// routeMountedAt is the route of routes mounted at method and pattern. The going catalogue names
// only rows the table mounts (buildGoingCatalogue), so a binding always finds its route.
func routeMountedAt(routes []apiRoute, method, pattern string) *apiRoute {
	for index := range routes {
		if routes[index].Method == method && routes[index].Pattern == pattern {
			return &routes[index]
		}
	}
	panic("api: no mounted route " + method + " " + pattern)
}

// stepBodyMembers is the members route's decoder declares for a body of data, the arm its
// discriminating member names on a union, and none for a route that reads no body; read is false
// where the decoder names no arm for data, which judgeStep answers INPUT_REFUSED.
func stepBodyMembers(route *apiRoute, path pathValues, data []byte) (map[string]struct{}, bool) {
	switch route.Body.Kind {
	case bodyNone:
		return nil, true
	case bodyJSON, bodyUpload:
		return membersDeclaredBy(reflect.TypeOf(route.Body.Type)), true
	}
	typ, err := armOf(route, path, data)
	if err != nil {
		return nil, false
	}
	return membersDeclaredBy(typ), true
}

// withStepActor is step's body with actor, policy's acting session, as its actor member where
// the step's decoder declares one, and the body as it is otherwise.
func withStepActor(step plannedStep, actor any) ([]byte, error) {
	members, read := stepBodyMembers(step.route, step.values, step.body)
	if !read || !declaresMember(members, "actor") {
		return step.body, nil
	}
	body := map[string]json.RawMessage{}
	if len(step.body) > 0 {
		if err := json.Unmarshal(step.body, &body); err != nil {
			return nil, fmt.Errorf("read the body of %s %s: %w", step.route.Method, step.route.Pattern, err)
		}
	}
	named, err := json.Marshal(actor)
	if err != nil {
		return nil, fmt.Errorf("encode the acting session: %w", err)
	}
	body["actor"] = named
	return json.Marshal(body)
}

// cliBindingSteps is the step a call of command, a route's command binding path, with arguments
// takes, and whether a mounted /api/v2 route of routes holds a binding of that path at all. Each
// argument is keyed by the input its bind fills (cliInput.Name: the wildcard, the query key or the
// body member), never by its flag. A path that bindings of several routes share is told apart by
// the variant whose target flag the arguments name, through the bind whose flag it is; none or
// more than one is a ROUTE_NOT_CHOSEN gap, and so is a wildcard no argument fills. The step takes
// the binding's fixed inputs and the inputs its binds name; each other argument is an
// INPUT_NOT_DECLARED gap. A binding of a GET is a read, which no step judges: a NO_DECLARATION gap.
func cliBindingSteps(routes []apiRoute, command string, arguments map[string]any) ([]plannedStep, []capabilityGapAnswer, bool) {
	type binding struct {
		route *apiRoute
		cliBinding
	}
	var held []binding
	for index := range routes {
		route := &routes[index]
		if route.Version != apiV2 {
			continue
		}
		for _, declared := range route.CLI {
			if declared.Path == command {
				held = append(held, binding{route: route, cliBinding: declared})
			}
		}
	}
	if len(held) == 0 {
		return nil, nil, false
	}
	chosen := held
	if len(held) > 1 || held[0].Variant != nil {
		chosen = slices.DeleteFunc(slices.Clone(held), func(candidate binding) bool {
			if candidate.Variant == nil {
				return true
			}
			for _, bind := range candidate.Bind {
				if bind.Flag == candidate.Variant.TargetFlag {
					_, named := arguments[bind.Name]
					return !named
				}
			}
			return true
		})
	}
	if len(chosen) != 1 {
		wants := make([]string, 0, len(held))
		for _, candidate := range held {
			want := candidate.route.Method + " " + candidate.route.Pattern
			if candidate.Variant != nil {
				want += " takes " + candidate.Variant.TargetFlag
			}
			wants = append(wants, want)
		}
		return nil, []capabilityGapAnswer{routeNotChosenGap("these arguments name no one route of " + command + ": " + strings.Join(wants, "; "))}, true
	}
	taken := chosen[0]
	if taken.route.Method == http.MethodGet {
		return nil, []capabilityGapAnswer{noDeclarationGap(command, command+" is a read, which no step of a capability check judges")}, true
	}
	path, values, query, body := taken.route.Pattern, stepPath{}, url.Values{}, map[string]any{}
	place := func(input cliInput, value any) {
		text, isText := value.(string)
		if !isText {
			text = fmt.Sprint(value)
		}
		switch input.In {
		case partPath:
			values[input.Name] = text
			path = strings.ReplaceAll(path, "{"+input.Name+"}", url.PathEscape(text))
		case partQuery:
			query.Set(input.Name, text)
		case partBody:
			body[input.Name] = value
		}
	}
	for _, fixed := range taken.Fixed {
		place(fixed.cliInput, fixed.Value)
	}
	bound := map[string]bool{}
	for _, bind := range taken.Bind {
		if value, named := arguments[bind.Name]; named {
			bound[bind.Name] = true
			place(bind.cliInput, value)
		}
	}
	var gaps []capabilityGapAnswer
	for _, name := range slices.Sorted(maps.Keys(arguments)) {
		if !bound[name] {
			gaps = append(gaps, inputNotDeclaredGap(name))
		}
	}
	for _, wildcard := range patternWildcards(taken.route.Pattern) {
		if _, filled := values[wildcard]; !filled {
			return nil, append(gaps, routeNotChosenGap(command+" takes "+taken.route.Method+" "+taken.route.Pattern+", and no argument fills {"+wildcard+"}")), true
		}
	}
	if len(query) > 0 {
		path += "?" + query.Encode()
	}
	var encoded []byte
	if taken.route.Body.Kind != bodyNone {
		var err error
		if encoded, err = json.Marshal(body); err != nil {
			// Every argument came out of a decoded JSON body, so only a fixed value of the
			// table's own binding can fail to encode.
			panic(fmt.Sprintf("api: the binding %q of %s %s fixes a value JSON cannot hold: %v", command, taken.route.Method, taken.route.Pattern, err))
		}
	}
	return []plannedStep{{route: taken.route, path: path, values: values, body: encoded}}, gaps, true
}
