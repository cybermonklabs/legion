package requestkit

import (
	"bytes"
	"encoding/json"
	"fmt"
	"maps"
	"net/http"
	"net/url"

	"slices"

	"strings"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/goingtools"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/platform/routing"
)

type gapReason string

const (
	gapNoDeclaration    gapReason = "NO_DECLARATION"
	gapInputNotDeclared gapReason = "INPUT_NOT_DECLARED"
	gapRouteNotChosen   gapReason = "ROUTE_NOT_CHOSEN"
)

func NoDeclarationGap(command, why string) CapabilityGapAnswer {
	return CapabilityGapAnswer{Reason: gapNoDeclaration, Input: command, Message: why}
}

func InputNotDeclaredGap(input string) CapabilityGapAnswer {
	return CapabilityGapAnswer{Reason: gapInputNotDeclared, Input: input,
		Message: input + " is no declared input of the call's step: a step that refuses it says so, and otherwise no verdict covers it"}
}

func RouteNotChosenGap(wanted string) CapabilityGapAnswer {
	return CapabilityGapAnswer{Reason: gapRouteNotChosen, Message: wanted}
}

func RouteMountedAt(routes []core.ApiRoute, method, pattern string) *core.ApiRoute {
	for index := range routes {
		if routes[index].Method == method && routes[index].Pattern == pattern {
			return &routes[index]
		}
	}
	panic("api: no mounted route " + method + " " + pattern)
}

func CliBindingSteps(routes []core.ApiRoute, command string, arguments goingtools.Arguments) ([]PlannedStep, []CapabilityGapAnswer, bool) {
	type binding struct {
		route              *core.ApiRoute
		routing.CLIBinding `dispatch:"private"`
	}
	var held []binding
	for index := range routes {
		route := &routes[index]
		if route.Version != core.ApiV2 {
			continue
		}
		for _, declared := range route.CLI {
			if declared.Path == command {
				held = append(held, binding{route: route, CLIBinding: declared})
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
		return nil, []CapabilityGapAnswer{RouteNotChosenGap("these arguments name no one route of " + command + ": " + strings.Join(wants, "; "))}, true
	}
	taken := chosen[0]
	if taken.route.Method == http.MethodGet {
		return nil, []CapabilityGapAnswer{NoDeclarationGap(command, command+" is a read, which no step of a capability check judges")}, true
	}
	path, values, query, body := taken.route.Pattern, core.StepPath{}, url.Values{}, goingtools.Arguments{}
	place := func(input routing.CLIInput, value json.RawMessage) {
		switch input.In {
		case routing.PartPath:
			values[input.Name] = printedArgument(value)
			path = strings.ReplaceAll(path, "{"+input.Name+"}", url.PathEscape(values[input.Name]))
		case routing.PartQuery:
			query.Set(input.Name, printedArgument(value))
		case routing.PartBody:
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
	var gaps []CapabilityGapAnswer
	for _, name := range slices.Sorted(maps.Keys(arguments)) {
		if !bound[name] {
			gaps = append(gaps, InputNotDeclaredGap(name))
		}
	}
	for _, wildcard := range routing.PatternWildcards(taken.route.Pattern) {
		if _, filled := values[wildcard]; !filled {
			return nil, append(gaps, RouteNotChosenGap(command+" takes "+taken.route.Method+" "+taken.route.Pattern+", and no argument fills {"+wildcard+"}")), true
		}
	}
	if len(query) > 0 {
		path += "?" + query.Encode()
	}
	var encoded []byte
	if taken.route.Body.Kind != routing.BodyNone {
		encoded = body.JSON()
	}
	return []PlannedStep{{Route: taken.route, Path: path, Values: values, Body: encoded}}, gaps, true
}

func printedArgument(raw json.RawMessage) string {
	var value any
	decoder := json.NewDecoder(bytes.NewReader(raw))
	decoder.UseNumber()
	_ = decoder.Decode(&value)
	return fmt.Sprint(value)
}
