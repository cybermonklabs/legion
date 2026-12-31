package api

import (
	"bytes"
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
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	apigoing "github.com/sjawhar/envoy/internal/dispatch/api/going"
	"github.com/sjawhar/envoy/internal/dispatch/goingtools"
	"github.com/sjawhar/envoy/internal/dispatch/toolspec"
)

type gapReason string

const (
	gapNoDeclaration    gapReason = "NO_DECLARATION"
	gapInputNotDeclared gapReason = "INPUT_NOT_DECLARED"
	gapRouteNotChosen   gapReason = "ROUTE_NOT_CHOSEN"
)

func noDeclarationGap(command, why string) capabilityGapAnswer {
	return capabilityGapAnswer{Reason: gapNoDeclaration, Input: command, Message: why}
}

func inputNotDeclaredGap(input string) capabilityGapAnswer {
	return capabilityGapAnswer{Reason: gapInputNotDeclared, Input: input,
		Message: input + " is no declared input of the call's step: a step that refuses it says so, and otherwise no verdict covers it"}
}

func routeNotChosenGap(wanted string) capabilityGapAnswer {
	return capabilityGapAnswer{Reason: gapRouteNotChosen, Message: wanted}
}

func (s *server) planCapabilitySteps(caller core.RuleCaller, request capabilityCheckRequest) ([]plannedStep, []capabilityGapAnswer, error) {
	if _, named := request.Targets["actor"]; named {
		return nil, nil, core.Errorf(apicode.InvalidBody, "actor is named in targets: the acting session is policy.actor, so name it there alone")
	}
	arguments := make(goingtools.Arguments, len(request.Targets)+len(request.Policy))
	for name, target := range request.Targets {
		arguments[name] = goingtools.ArgumentString(target)
	}
	var actor json.RawMessage
	for _, name := range slices.Sorted(maps.Keys(request.Policy)) {
		value, err := goingtools.CanonicalArgument(request.Policy[name])
		if err != nil {
			return nil, nil, fmt.Errorf("read policy.%s: %w", name, err)
		}
		if name == "actor" {
			actor = value
			continue
		}
		if _, named := request.Targets[name]; named {
			return nil, nil, core.Errorf(apicode.InvalidBody, "%s is named in both targets and policy: name each argument of the call once", name)
		}
		arguments[name] = value
	}
	var steps []plannedStep
	var gaps []capabilityGapAnswer
	if strings.Contains(request.Command, " ") {
		var held bool
		if steps, gaps, held = cliBindingSteps(s.CapabilityRoutes, request.Command, arguments); !held {
			return nil, []capabilityGapAnswer{noDeclarationGap(request.Command, noDeclarationReason(request.Command))}, nil
		}
	} else {
		entry, held := s.GoingV2.Lookup(request.Command)
		if !held {
			return nil, []capabilityGapAnswer{noDeclarationGap(request.Command, noDeclarationReason(request.Command))}, nil
		}
		var err error
		if steps, gaps, err = goingSteps(s.CapabilityRoutes, entry, arguments, caller.Session); err != nil {
			return nil, nil, err
		}
	}
	judged := make([]plannedStep, 0, len(steps))
	for _, step := range steps {
		name := step.route.Method + " " + step.route.Pattern
		if _, declared := core.JudgedRoutes[name]; !declared {
			gaps = append(gaps, noDeclarationGap(name, "no judge of the capability route runs this route's rules yet, so no verdict here says whether its call would be refused"))
			continue
		}
		if actor != nil {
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

func noDeclarationReason(command string) string {
	for _, left := range apigoing.GoingToolsLeftOut {
		if left.Tool == command {
			return "the going catalogue leaves " + command + " out, so no declaration covers it: " + left.Reason
		}
	}
	if rows, writes := goingtools.WritesV2()[command]; writes && len(rows) == 0 {
		return command + " is bound to no /api/v2 route yet, and its /api/v1 route is no declaration, so no declaration covers it"
	}
	if slices.ContainsFunc(toolspec.DispatchTools, func(tool toolspec.DispatchTool) bool { return tool.Name == command }) {
		return command + " is a read, which the going catalogue maps to no write, so no declaration covers it"
	}
	return "no tool spec and no command binding of a mounted route is named " + strconv.Quote(command) + ", so no declaration covers it"
}

func goingSteps(routes []core.ApiRoute, entry core.GoingAction, arguments goingtools.Arguments, session string) ([]plannedStep, []capabilityGapAnswer, error) {
	declared := make(map[string]toolspec.ToolField, len(entry.Request))
	for _, field := range entry.Request {
		declared[field.Name] = field
	}
	var gaps []capabilityGapAnswer
	called := make(goingtools.Arguments, len(arguments))
	for _, name := range slices.Sorted(maps.Keys(arguments)) {
		field, takes := declared[name]
		if !takes || (entry.Action == core.GoingCLIOnly.Action && name == core.GoingCLIOnly.Argument) {
			gaps = append(gaps, inputNotDeclaredGap(name))
			continue
		}
		if reason := core.CheckGoingValue(field, arguments[name]); reason != "" {
			return nil, nil, core.Errorf(apicode.InvalidBody, "argument %q %s", name, reason)
		}
		called[name] = arguments[name]
	}
	if reason := core.CheckGoingOneOf(entry.Action, called); reason != "" {
		return nil, nil, core.Errorf(apicode.InvalidBody, "%s: %s", entry.Action, reason)
	}
	if reason := core.CheckGoingEndedClose(entry.Action, called); reason != "" {
		return nil, nil, core.Errorf(apicode.InvalidBody, "%s: %s", entry.Action, reason)
	}
	var steps []plannedStep
	for _, call := range commandCallsOf(entry.Action, called) {
		step, uncovered := goingStep(routes, entry, call, session)
		if step != nil {
			steps = append(steps, *step)
		}
		for _, gap := range uncovered {
			if !slices.Contains(gaps, gap) {
				gaps = append(gaps, gap)
			}
		}
	}
	return steps, gaps, nil
}

// goingStep is the step of one call, nil where the call's arguments fill no route of its action.
func goingStep(routes []core.ApiRoute, entry core.GoingAction, call commandCall, session string) (*plannedStep, []capabilityGapAnswer) {
	var gaps []capabilityGapAnswer
	called := call.arguments
	for _, name := range call.ignored {
		gaps = append(gaps, inputNotDeclaredGap(name))
	}
	if call.elsewhere != "" {
		return nil, append(gaps, routeNotChosenGap(call.elsewhere))
	}
	route, path, chosen := core.ChooseGoingRoute(entry, called, session)
	if !chosen {
		return nil, append(gaps, routeNotChosenGap(core.GoingNoRouteReason(entry)))
	}
	values := make(core.StepPath, len(route.Path))
	for placeholder, argument := range route.Path {
		if argument == goingtools.CallerSession {
			values[placeholder] = session
			continue
		}
		values[placeholder] = called.Text(argument)
	}
	mounted := routeMountedAt(routes, route.Method, route.Pattern)
	body := core.GoingRequestBody(entry, route, called)
	for _, name := range slices.Sorted(maps.Keys(called)) {
		member := route.Members[name]
		if member.Unsent != "" || (member.Joins && !core.GoingJoinStarted(body, member.To)) {
			inPath := false
			for _, argument := range route.Path {
				if argument == name {
					inPath = true
					break
				}
			}
			if !inPath {
				gaps = append(gaps, inputNotDeclaredGap(name))
			}
		}
	}
	encoded := body.JSON()
	if members, read := stepBodyMembers(mounted, values, encoded); read {
		for _, member := range slices.Sorted(maps.Keys(body)) {
			if !core.DeclaresMember(members, member) {
				gaps = append(gaps, inputNotDeclaredGap(member))
			}
		}
	}
	return &plannedStep{route: mounted, path: path, values: values, body: encoded, call: call}, gaps
}

func routeMountedAt(routes []core.ApiRoute, method, pattern string) *core.ApiRoute {
	for index := range routes {
		if routes[index].Method == method && routes[index].Pattern == pattern {
			return &routes[index]
		}
	}
	panic("api: no mounted route " + method + " " + pattern)
}

func stepBodyMembers(route *core.ApiRoute, path core.PathValues, data []byte) (map[string]struct{}, bool) {
	switch route.Body.Kind {
	case bodyNone:
		return nil, true
	case core.BodyJSONForAPI, core.BodyUploadForAPI:
		return core.MembersDeclaredBy(reflect.TypeOf(route.Body.Type)), true
	}
	typ, err := mustV2Decoder(*route).armOf(path, data)
	if err != nil {
		return nil, false
	}
	return core.MembersDeclaredBy(typ), true
}

func withStepActor(step plannedStep, actor json.RawMessage) ([]byte, error) {
	members, read := stepBodyMembers(step.route, step.values, step.body)
	if !read || !core.DeclaresMember(members, "actor") {
		return step.body, nil
	}
	body := map[string]json.RawMessage{}
	if len(step.body) > 0 {
		if err := json.Unmarshal(step.body, &body); err != nil {
			return nil, fmt.Errorf("read the body of %s %s: %w", step.route.Method, step.route.Pattern, err)
		}
	}
	body["actor"] = actor
	return json.Marshal(body)
}

func cliBindingSteps(routes []core.ApiRoute, command string, arguments goingtools.Arguments) ([]plannedStep, []capabilityGapAnswer, bool) {
	type binding struct {
		route           *core.ApiRoute
		core.CliBinding `dispatch:"private"`
	}
	var held []binding
	for index := range routes {
		route := &routes[index]
		if route.Version != core.ApiV2 {
			continue
		}
		for _, declared := range route.CLI {
			if declared.Path == command {
				held = append(held, binding{route: route, CliBinding: declared})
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
	path, values, query, body := taken.route.Pattern, core.StepPath{}, url.Values{}, goingtools.Arguments{}
	place := func(input core.CLIInput, value json.RawMessage) {
		switch input.In {
		case PartPath:
			values[input.Name] = printedArgument(value)
			path = strings.ReplaceAll(path, "{"+input.Name+"}", url.PathEscape(values[input.Name]))
		case core.PartQuery:
			query.Set(input.Name, printedArgument(value))
		case core.PartBody:
			body[input.Name] = value
		}
	}
	for _, fixed := range taken.Fixed {
		value, err := json.Marshal(fixed.Value)
		if err != nil {
			panic(fmt.Sprintf("api: the binding %q of %s %s fixes a value JSON cannot hold: %v", command, taken.route.Method, taken.route.Pattern, err))
		}
		place(fixed.CLIInput, value)
	}
	bound := map[string]bool{}
	for _, bind := range taken.Bind {
		if value, named := arguments[bind.Name]; named {
			bound[bind.Name] = true
			place(bind.CLIInput, value)
		}
	}
	var gaps []capabilityGapAnswer
	for _, name := range slices.Sorted(maps.Keys(arguments)) {
		if !bound[name] {
			gaps = append(gaps, inputNotDeclaredGap(name))
		}
	}
	for _, wildcard := range core.PatternWildcards(taken.route.Pattern) {
		if _, filled := values[wildcard]; !filled {
			return nil, append(gaps, routeNotChosenGap(command+" takes "+taken.route.Method+" "+taken.route.Pattern+", and no argument fills {"+wildcard+"}")), true
		}
	}
	if len(query) > 0 {
		path += "?" + query.Encode()
	}
	var encoded []byte
	if taken.route.Body.Kind != bodyNone {
		encoded = body.JSON()
	}
	return []plannedStep{{route: taken.route, path: path, values: values, body: encoded}}, gaps, true
}

func printedArgument(raw json.RawMessage) string {
	var value any
	decoder := json.NewDecoder(bytes.NewReader(raw))
	decoder.UseNumber()
	_ = decoder.Decode(&value)
	return fmt.Sprint(value)
}
