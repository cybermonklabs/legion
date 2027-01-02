package hook

import (
	"math"

	"github.com/sjawhar/envoy/agenthost/hookkit"
)

func parseHookTakeNote(value any) (hookTakeNote, error) {
	object, ok := value.(hookkit.Object)
	if !ok {
		return hookTakeNote{}, &hookkit.ZodError{Issues: []hookkit.Object{hookkit.ZodInvalidType(nil, "object", hookkit.ZodTypeOf(value))}}
	}
	var issues []hookkit.Object
	hook, hookIssues := zodNotedProcess(object, "hook", false)
	issues = append(issues, hookIssues...)
	_, codexIssues := zodNotedProcess(object, "codex", true)
	issues = append(issues, codexIssues...)
	for _, key := range []string{"turnId", "toolUseId"} {
		got := fieldOrUndefined(object, key)
		if _, isString := got.(string); !isString && got != nil {
			issues = append(issues, hookkit.ZodInvalidType(hookkit.Path{key}, "string", hookkit.ZodTypeOf(got)))
		}
	}
	if len(issues) > 0 {
		return hookTakeNote{}, &hookkit.ZodError{Issues: issues}
	}
	return hookTakeNote{Hook: hook}, nil
}

func fieldOrUndefined(object hookkit.Object, key string) any {
	if value, ok := object.Get(key); ok {
		return value
	}
	return hookkit.Undefined
}

func zodNotedProcess(parent hookkit.Object, key string, withGeneration bool) (processIdentity, []hookkit.Object) {
	got := fieldOrUndefined(parent, key)
	object, ok := got.(hookkit.Object)
	if !ok {
		return processIdentity{}, []hookkit.Object{hookkit.ZodInvalidType(hookkit.Path{key}, "object", hookkit.ZodTypeOf(got))}
	}
	var issues []hookkit.Object
	var id processIdentity
	pid := fieldOrUndefined(object, "pid")
	number, isNumber := pid.(float64)
	switch {
	case !isNumber:
		issues = append(issues, hookkit.ZodInvalidType(hookkit.Path{key, "pid"}, "number", hookkit.ZodTypeOf(pid)))
	case number != math.Trunc(number):
		issues = append(issues, hookkit.Object{
			{Key: "expected", Value: "int"},
			{Key: "format", Value: "safeint"},
			{Key: "code", Value: "invalid_type"},
			{Key: "path", Value: []any{key, "pid"}},
			{Key: "message", Value: "Invalid input: expected int, received number"},
		})
	case math.Abs(number) > 1<<53-1:
		issues = append(issues, zodUnsafeInteger(hookkit.Path{key, "pid"}, number))
	case number <= 0:
		issues = append(issues, hookkit.Object{
			{Key: "origin", Value: "number"},
			{Key: "code", Value: "too_small"},
			{Key: "minimum", Value: 0},
			{Key: "inclusive", Value: false},
			{Key: "path", Value: []any{key, "pid"}},
			{Key: "message", Value: "Too small: expected number to be >0"},
		})
	default:
		id.PID = int(number)
	}
	started := fieldOrUndefined(object, "started")
	if text, isString := started.(string); isString {
		id.Started = text
	} else {
		issues = append(issues, hookkit.ZodInvalidType(hookkit.Path{key, "started"}, "string", hookkit.ZodTypeOf(started)))
	}
	if withGeneration {
		generation := fieldOrUndefined(object, "generation")
		if _, isString := generation.(string); !isString && generation != hookkit.Undefined {
			issues = append(issues, hookkit.ZodInvalidType(hookkit.Path{key, "generation"}, "string", hookkit.ZodTypeOf(generation)))
		}
	}
	return id, issues
}

func zodUnsafeInteger(path hookkit.Path, number float64) hookkit.Object {
	if number > 0 {
		return hookkit.Object{
			{Key: "origin", Value: "number"},
			{Key: "code", Value: "too_big"},
			{Key: "maximum", Value: float64(1<<53 - 1)},
			{Key: "note", Value: "Integers must be within the safe integer range."},
			{Key: "inclusive", Value: true},
			{Key: "path", Value: []any(path)},
			{Key: "message", Value: "Too big: expected number to be <=9007199254740991"},
		}
	}
	return hookkit.Object{
		{Key: "origin", Value: "number"},
		{Key: "code", Value: "too_small"},
		{Key: "minimum", Value: float64(-(1<<53 - 1))},
		{Key: "note", Value: "Integers must be within the safe integer range."},
		{Key: "inclusive", Value: true},
		{Key: "path", Value: []any(path)},
		{Key: "message", Value: "Too small: expected number to be >=-9007199254740991"},
	}
}
