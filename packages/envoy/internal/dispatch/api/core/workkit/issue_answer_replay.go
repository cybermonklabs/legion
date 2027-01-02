package workkit

import (
	"bytes"
	"encoding/json"
	"encoding/json/jsontext"
	"errors"
	"fmt"
	"io"
	"regexp"
	"slices"
	"strings"

	"github.com/sjawhar/envoy/internal/contracts/keyshape"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/core/eventkit"
	"github.com/sjawhar/envoy/internal/dispatch/api/core/sightkit"
	"github.com/sjawhar/envoy/internal/dispatch/api/core/wirekit"
	"github.com/sjawhar/envoy/internal/dispatch/apirefusal"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/platform/refusalform"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
)

const KeptRefusalText = "this request was refused when it was first sent: send it under a new Idempotency-Key to read why"

func WithoutIssuePriorities(issue []byte) ([]byte, error) {
	var err error
	for member, none := range eventkit.UnreadPriorities {
		if issue, err = ReplaceMember(issue, member, func([]byte) ([]byte, error) { return none, nil }); err != nil {
			return nil, err
		}
	}
	return issue, nil
}

func RewriteKeptIssues(body []byte, rewrite func(issue []byte) ([]byte, error)) ([]byte, error) {
	kept, err := rewrite(body)
	if err != nil {
		return nil, err
	}
	if kept, err = ReplaceMember(kept, "issue", rewrite); err != nil {
		return nil, err
	}
	return ReplaceMember(kept, "changed", func(changed []byte) ([]byte, error) { return rewriteChangedIssues(changed, rewrite) })
}

func rewriteChangedIssues(changed []byte, rewrite func(issue []byte) ([]byte, error)) ([]byte, error) {
	var entries []json.RawMessage
	if err := json.Unmarshal(changed, &entries); err != nil {
		return nil, err
	}
	modified := false
	for index, entry := range entries {
		kept, err := ReplaceMember(entry, "issue", rewrite)
		if err != nil {
			return nil, err
		}
		modified = modified || !bytes.Equal(kept, entry)
		entries[index] = kept
	}
	if !modified {
		return changed, nil
	}
	return json.Marshal(entries)
}

var WaitedIssueNotFound = regexp.MustCompile("^(?s:" +
	fmt.Sprintf(waitedIssueNotFoundText, "(?:"+BlockedByMember+"|"+needsMember+")", ".*") + ")$")

func AnswersIssue(shape wirekit.RouteShape) bool {
	switch shape.Response.(type) {
	case model.Issue, ClaimAnswer, IssuePatchAnswer, wirekit.StatusChangeAnswer:
		return true
	}
	return false
}

func RefusesOverIssues(shape wirekit.RouteShape, status int) bool {
	listsIssues := func(answer routing.StatusBody) bool {
		if answer.Status != status {
			return false
		}
		switch answer.Body.(type) {
		case ParentStatusConflictBody, ForeignChildOpenError, StatusChangeConflict, StatusChangeRefusal:
			return true
		}
		return false
	}
	return slices.ContainsFunc(shape.Refusals, listsIssues) || slices.ContainsFunc(shape.Also, listsIssues)
}

type KeptIssueSight struct {
	Hides, LeavesOut func(key string) bool `json:"-" dispatch:"private"`
	Kept             refusalform.Form      `json:"-" dispatch:"private"`
}

func (sight KeptIssueSight) Project(body []byte, refused bool) ([]byte, error) {
	var err error
	if refused {
		body, err = sight.refusal(body)
	} else if body, err = sight.issue(body); err == nil {
		body, err = ReplaceMember(body, "issue", sight.issue)
	}
	if err != nil {
		return nil, err
	}
	return ReplaceMember(body, "changed", sight.changes)
}

func (sight KeptIssueSight) issue(issue []byte) ([]byte, error) {
	issue, err := ReplaceMember(issue, "parent", sight.key)
	if err != nil {
		return nil, err
	}
	if issue, err = ReplaceMember(issue, "priority_from", sight.key); err != nil {
		return nil, err
	}
	for _, field := range []string{"unmet_blockers", BlockedByMember, needsMember} {
		if issue, err = ReplaceMember(issue, field, sight.keys); err != nil {
			return nil, err
		}
	}
	if issue, err = ReplaceMember(issue, "needs_change", sight.needsChange); err != nil {
		return nil, err
	}
	return ReplaceMember(issue, "components", func(components []byte) ([]byte, error) {
		return ReplaceMember(components, "inherited_from", sight.key)
	})
}

func (sight KeptIssueSight) needsChange(change []byte) ([]byte, error) {
	change, err := ReplaceMember(change, "added", sight.keys)
	if err != nil {
		return nil, err
	}
	return ReplaceMember(change, "removed", sight.keys)
}

func (sight KeptIssueSight) key(value []byte) ([]byte, error) {
	var key string
	if json.Unmarshal(value, &key) != nil || key == "" || !sight.Hides(key) {
		return value, nil
	}
	return []byte("null"), nil
}

func (sight KeptIssueSight) keys(value []byte) ([]byte, error) {
	var keys []string
	if json.Unmarshal(value, &keys) != nil {
		return value, nil
	}
	held := len(keys)
	keys = slices.DeleteFunc(keys, sight.Hides)
	if len(keys) == held {
		return value, nil
	}
	return json.Marshal(keys)
}

func (sight KeptIssueSight) changes(value []byte) ([]byte, error) {
	var entries []json.RawMessage
	if json.Unmarshal(value, &entries) != nil || entries == nil {
		return value, nil
	}
	seen := make([][]byte, 0, len(entries))
	for _, entry := range entries {
		var change struct{ Key string }
		if err := json.Unmarshal(entry, &change); err != nil {
			return nil, fmt.Errorf("decode a change of a kept issue answer: %w", err)
		}
		if sight.LeavesOut(change.Key) {
			continue
		}
		projected, err := ReplaceMember(entry, "parent", sight.key)
		if err != nil {
			return nil, err
		}
		if projected, err = ReplaceMember(projected, "issue", sight.issue); err != nil {
			return nil, err
		}
		seen = append(seen, projected)
	}
	return slices.Concat([]byte("["), bytes.Join(seen, []byte(",")), []byte("]")), nil
}

func (sight KeptIssueSight) refusal(body []byte) ([]byte, error) {
	details, err := ReadKeptRefusalDetails(body, sight.Kept)
	if err != nil {
		return nil, err
	}
	if details.Code == apicode.PossibleDuplicate.Name() || details.saysOneNamedIssueIsNotFound() ||
		!slices.ContainsFunc(details.named, sight.Hides) {
		return body, nil
	}
	if !details.listsIssues() {
		return WithoutReason(body, sight.Kept)
	}
	issues, reason, err := details.project(sight.Hides)
	if err != nil {
		return nil, err
	}
	if issues != nil {
		if body, err = ReplaceMember(body, "issues", func([]byte) ([]byte, error) { return issues, nil }); err != nil {
			return nil, err
		}
	}
	if body, err = ReplaceMember(body, "error", func([]byte) ([]byte, error) { return reason, nil }); err != nil {
		return nil, err
	}
	return apirefusal.RestatedProblem(body)
}

func ReplaceMember(object []byte, name string, rewrite func(member []byte) ([]byte, error)) ([]byte, error) {
	start, end, found := sightkit.TopLevelMember(object, name)
	if !found {
		return object, nil
	}
	member, err := rewrite(object[start:end])
	if err != nil {
		return nil, err
	}
	return slices.Concat(object[:start], member, object[end:]), nil
}

func WithoutReason(body []byte, kept refusalform.Form) ([]byte, error) {
	var refusal struct {
		Type            json.RawMessage `json:"type,omitempty"`
		Title           json.RawMessage `json:"title,omitempty"`
		Status          json.RawMessage `json:"status,omitempty"`
		Detail          json.RawMessage `json:"detail,omitempty"`
		Code            string          `json:"code"`
		Error           string          `json:"error"`
		Changed         json.RawMessage `json:"changed,omitempty"`
		Steps           json.RawMessage `json:"steps,omitempty"`
		InvocationSteps json.RawMessage `json:"invocation_steps,omitempty"`
	}
	if err := json.Unmarshal(body, &refusal); err != nil {
		return nil, fmt.Errorf("decode a kept issue refusal: %w", err)
	}
	refusal.Error = KeptRefusalText
	if kept == refusalform.V2Problem {
		refusal.Steps = nil
		if refusal.Detail != nil {
			refusal.Detail = json.RawMessage(`"` + KeptRefusalText + `"`)
		}
	} else {
		refusal.InvocationSteps = nil
		refusal.Type, refusal.Title, refusal.Status, refusal.Detail = nil, nil, nil, nil
	}
	reasonless, err := json.Marshal(refusal)
	if err != nil {
		return nil, fmt.Errorf("encode a kept issue refusal: %w", err)
	}
	return apirefusal.RestatedProblem(reasonless)
}

type keptRefusalIssue struct {
	Key, Status string
	record      json.RawMessage
}

type KeptRefusalDetails struct {
	Code, Reason string `json:"-" dispatch:"private"`
	issues       []keptRefusalIssue
	named        []string
}

func (details KeptRefusalDetails) saysOneNamedIssueIsNotFound() bool {
	return len(details.named) == 1 && slices.ContainsFunc(
		[]string{ParentNotFoundText, foldTargetNotFoundText, eventkit.AdvancesIssueNotFoundText},
		func(text string) bool { return details.Reason == fmt.Sprintf(text, details.named[0]) })
}

func (details KeptRefusalDetails) listsIssues() bool {
	return details.Code == apicode.ParentStatusConflict.Name() || details.Code == apicode.ForeignChildOpen.Name()
}

func ReadKeptRefusalDetails(body []byte, kept refusalform.Form) (KeptRefusalDetails, error) {
	var wire struct {
		Code, Error string
		Issues      []json.RawMessage
	}
	if err := json.Unmarshal(body, &wire); err != nil {
		return KeptRefusalDetails{}, fmt.Errorf("decode a kept issue refusal: %w", err)
	}
	named, err := issueKeysIn(body, "changed", refusalform.InvocationStepsMember(kept))
	if err != nil {
		return KeptRefusalDetails{}, fmt.Errorf("decode the members of a kept issue refusal: %w", err)
	}
	details := KeptRefusalDetails{
		Code: wire.Code, Reason: wire.Error, issues: make([]keptRefusalIssue, 0, len(wire.Issues)), named: named,
	}
	for _, record := range wire.Issues {
		issue := keptRefusalIssue{record: record}
		if err := json.Unmarshal(record, &issue); err != nil {
			return KeptRefusalDetails{}, fmt.Errorf("decode an issue in a kept refusal: %w", err)
		}
		details.issues = append(details.issues, issue)
	}
	return details, nil
}

var IssueKeyInText = regexp.MustCompile(keyshape.IssueKeyShape)

func issueKeysIn(body []byte, leftOut ...string) ([]string, error) {
	var keys []string
	decoder := jsontext.NewDecoder(bytes.NewReader(body), jsontext.AllowDuplicateNames(true), jsontext.AllowInvalidUTF8(true))
	for {
		token, err := decoder.ReadToken()
		if errors.Is(err, io.EOF) {
			return keys, nil
		}
		if err != nil {
			return nil, err
		}
		if token.Kind() != '"' {
			continue
		}
		depth := decoder.StackDepth()
		if within, read := decoder.StackIndex(depth); within != '{' || read%2 == 0 {
			keys = append(keys, IssueKeyInText.FindAllString(token.String(), -1)...)
		} else if depth == 1 && slices.Contains(leftOut, token.String()) {
			if err := decoder.SkipValue(); err != nil {
				return nil, err
			}
		}
	}
}

func (details KeptRefusalDetails) hidesIssue(hides func(string) bool) bool {
	return slices.ContainsFunc(details.issues, func(issue keptRefusalIssue) bool { return hides(issue.Key) })
}

func (details KeptRefusalDetails) project(hides func(string) bool) (issues, reason []byte, err error) {
	opening, rule := "this change would leave a parent's status out of line with its children's.", " A closed issue has no open issue below it."
	if details.Code == apicode.ForeignChildOpen.Name() {
		opening, rule = "this issue has an open child of another project.",
			" It is accepted only once each child is done or in icebox, and closed only once each child is done."
	}
	var words strings.Builder
	words.WriteString(opening)
	var visible []json.RawMessage
	if details.hidesIssue(hides) {
		visible = make([]json.RawMessage, 0, len(details.issues))
	}
	for _, issue := range details.issues {
		if hides(issue.Key) {
			continue
		}
		if visible != nil {
			visible = append(visible, issue.record)
		}
		fmt.Fprintf(&words, " %s (%s).", issue.Key, issue.Status)
	}
	words.WriteString(rule)
	if visible != nil {
		issues, err = json.Marshal(visible)
		if err != nil {
			return nil, nil, err
		}
	}
	reason, err = json.Marshal(words.String())
	return issues, reason, err
}
