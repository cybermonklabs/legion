package envoytools

import (
	"bytes"
	"encoding/json"
	"fmt"
	"strings"

	"github.com/sjawhar/envoy/clikit/problem"
)

type zodTypeIssue struct {
	Expected string `json:"expected"`
	Format   string `json:"format,omitempty"`
	Code     string `json:"code"`
	Path     []any  `json:"path"`
	Message  string `json:"message"`
}

type zodValueIssue struct {
	Code    string            `json:"code"`
	Values  []json.RawMessage `json:"values"`
	Path    []any             `json:"path"`
	Message string            `json:"message"`
}

type zodSmallIssue struct {
	Origin    string `json:"origin"`
	Code      string `json:"code"`
	Minimum   int    `json:"minimum"`
	Inclusive bool   `json:"inclusive"`
	Path      []any  `json:"path"`
	Message   string `json:"message"`
}

type zodBigIssue struct {
	Origin    string `json:"origin"`
	Code      string `json:"code"`
	Maximum   int    `json:"maximum"`
	Inclusive bool   `json:"inclusive"`
	Path      []any  `json:"path"`
	Message   string `json:"message"`
}

type zodCustomIssue struct {
	Code    string `json:"code"`
	Path    []any  `json:"path"`
	Message string `json:"message"`
}

// zodText is the refusal of a call whose arguments do not fit, in the form of today's TypeScript
// servers: the issues as zod lists them, in JSON indented by two spaces.
func zodText(issues []issue) string {
	out := make([]any, 0, len(issues))
	for _, i := range issues {
		switch i.code {
		case invalidType:
			z := zodTypeIssue{Expected: i.expected, Code: invalidType, Path: i.path, Message: "Invalid input: expected " + i.expected + ", received " + received(i.input)}
			if i.expected == "int" {
				z.Format = "safeint"
			}
			out = append(out, z)
		case invalidValue:
			values := make([]json.RawMessage, 0, len(i.values))
			for _, v := range i.values {
				values = append(values, json.RawMessage(v))
			}
			out = append(out, zodValueIssue{Code: invalidValue, Values: values, Path: i.path, Message: "Invalid option: expected one of " + strings.Join(i.values, "|")})
		case tooSmall:
			out = append(out, zodSmallIssue{Origin: "string", Code: tooSmall, Minimum: i.limit, Inclusive: true, Path: i.path,
				Message: fmt.Sprintf("Too small: expected string to have >=%d characters", i.limit)})
		case tooBig:
			out = append(out, zodBigIssue{Origin: "string", Code: tooBig, Maximum: i.limit, Inclusive: true, Path: i.path, Message: overLimit(i.units, i.limit)})
		default:
			out = append(out, zodCustomIssue{Code: custom, Path: i.path, Message: i.message})
		}
	}
	var b bytes.Buffer
	encoder := json.NewEncoder(&b)
	encoder.SetEscapeHTML(false)
	encoder.SetIndent("", "  ")
	_ = encoder.Encode(out)
	return strings.TrimSuffix(b.String(), "\n")
}

// received names the JSON type of input as zod does: undefined when absent.
func received(input json.RawMessage) string {
	v := bytes.TrimSpace(input)
	if len(v) == 0 {
		return "undefined"
	}
	switch v[0] {
	case 'n':
		return "null"
	case '[':
		return "array"
	case '{':
		return "object"
	case '"':
		return "string"
	case 't', 'f':
		return "boolean"
	}
	return "number"
}

// messageText is a failed operation in the form of today's TypeScript servers: one message with no
// code, applied or key lines. An envoy_send whose outcome is unknown names the key to send again
// with, and whether the listener can know the resend for a repeat.
func messageText(tool string, a arguments, p problem.Problem) string {
	if tool == "envoy_send" && p.Applied == problem.AppliedUnknown && p.IdempotencyKey != "" {
		target := a.text("session_id")
		resend := "Sending it again with idempotency_key " + p.IdempotencyKey + fmt.Sprintf(" within %d hours is the safe resend: ", duplicateWindowHours) +
			"Envoy drops it as a repeat if the first copy arrived (a recipient that restarted in between can rarely see it twice)."
		if !sendKey.MatchString(p.IdempotencyKey) || strings.Contains(strings.TrimSpace(target), ".") {
			resend = "Envoy cannot recognise a resend under idempotency_key " + p.IdempotencyKey + " as a repeat " +
				"(the key is not a lower-case UUID, or the session id holds a dot): ask the recipient whether it arrived before sending it again."
		}
		return fmt.Sprintf("The send to %s is not confirmed delivered. %s It may or may not have arrived. %s", target, p.Detail, resend)
	}
	parts := []string{p.Detail}
	parts = append(parts, p.Problems...)
	if p.Hint != "" {
		parts = append(parts, p.Hint)
	}
	return strings.Join(parts, " ")
}
