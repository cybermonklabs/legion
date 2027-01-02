package hooks

import (
	"math"

	"github.com/sjawhar/envoy/agenthost/hooks/kit"
)

func parseHookTakeNote(value any) (hookTakeNote, error) {
	object, ok := value.(kit.Object)
	if !ok {
		return hookTakeNote{}, &kit.ZodError{Issues: []kit.Object{kit.ZodInvalidType(nil, "object", kit.ZodTypeOf(value))}}
	}
	var issues []kit.Object
	hook, hookIssues := zodNotedProcess(object, "hook", false)
	issues = append(issues, hookIssues...)
	_, codexIssues := zodNotedProcess(object, "codex", true)
	issues = append(issues, codexIssues...)
	for _, key := range []string{"turnId", "toolUseId"} {
		got := fieldOrUndefined(object, key)
		if _, isString := got.(string); !isString && got != nil {
			issues = append(issues, kit.ZodInvalidType(kit.Path{key}, "string", kit.ZodTypeOf(got)))
		}
	}
	if len(issues) > 0 {
		return hookTakeNote{}, &kit.ZodError{Issues: issues}
	}
	return hookTakeNote{Hook: hook}, nil
}

func fieldOrUndefined(object kit.Object, key string) any {
	if value, ok := object.Get(key); ok {
		return value
	}
	return kit.Undefined
}

func zodNotedProcess(parent kit.Object, key string, withGeneration bool) (processIdentity, []kit.Object) {
	got := fieldOrUndefined(parent, key)
	object, ok := got.(kit.Object)
	if !ok {
		return processIdentity{}, []kit.Object{kit.ZodInvalidType(kit.Path{key}, "object", kit.ZodTypeOf(got))}
	}
	var issues []kit.Object
	var id processIdentity
	pid := fieldOrUndefined(object, "pid")
	number, isNumber := pid.(float64)
	switch {
	case !isNumber:
		issues = append(issues, kit.ZodInvalidType(kit.Path{key, "pid"}, "number", kit.ZodTypeOf(pid)))
	case number != math.Trunc(number):
		issues = append(issues, kit.Object{
			{Key: "expected", Value: "int"},
			{Key: "format", Value: "safeint"},
			{Key: "code", Value: "invalid_type"},
			{Key: "path", Value: []any{key, "pid"}},
			{Key: "message", Value: "Invalid input: expected int, received number"},
		})
	case math.Abs(number) > 1<<53-1:
		issues = append(issues, zodUnsafeInteger(kit.Path{key, "pid"}, number))
	case number <= 0:
		issues = append(issues, kit.Object{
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
		issues = append(issues, kit.ZodInvalidType(kit.Path{key, "started"}, "string", kit.ZodTypeOf(started)))
	}
	if withGeneration {
		generation := fieldOrUndefined(object, "generation")
		if _, isString := generation.(string); !isString && generation != kit.Undefined {
			issues = append(issues, kit.ZodInvalidType(kit.Path{key, "generation"}, "string", kit.ZodTypeOf(generation)))
		}
	}
	return id, issues
}

func zodUnsafeInteger(path kit.Path, number float64) kit.Object {
	if number > 0 {
		return kit.Object{
			{Key: "origin", Value: "number"},
			{Key: "code", Value: "too_big"},
			{Key: "maximum", Value: float64(1<<53 - 1)},
			{Key: "note", Value: "Integers must be within the safe integer range."},
			{Key: "inclusive", Value: true},
			{Key: "path", Value: []any(path)},
			{Key: "message", Value: "Too big: expected number to be <=9007199254740991"},
		}
	}
	return kit.Object{
		{Key: "origin", Value: "number"},
		{Key: "code", Value: "too_small"},
		{Key: "minimum", Value: float64(-(1<<53 - 1))},
		{Key: "note", Value: "Integers must be within the safe integer range."},
		{Key: "inclusive", Value: true},
		{Key: "path", Value: []any(path)},
		{Key: "message", Value: "Too small: expected number to be >=-9007199254740991"},
	}
}
