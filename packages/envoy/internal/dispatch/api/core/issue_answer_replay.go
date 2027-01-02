package core

import (
	"bytes"
	"context"
	"encoding/json"
	"encoding/json/jsontext"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"regexp"
	"slices"
	"strings"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/contracts/keyshape"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/apirefusal"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/platform/refusalform"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

const keptRefusalText = "this request was refused when it was first sent: send it under a new Idempotency-Key to read why"

func ProjectKeptIssueAnswer(ctx context.Context, q store.Queryer, named string, status int, body []byte, kept refusalform.Form) ([]byte, error) {
	body, err := withoutKeptIssueEligibility(ctx, body)
	if err != nil {
		return nil, err
	}
	if body, err = withoutKeptPriorities(ctx, status, body, kept); err != nil {
		return nil, err
	}
	return ProjectKeptIssueKeys(ctx, q, named, status, body, kept)
}

func withoutKeptIssueEligibility(ctx context.Context, body []byte) ([]byte, error) {
	route, mounted := MountedRoute(ctx)
	if !mounted || route.Version != ApiV1 || !answersIssue(route.Shape) {
		return body, nil
	}
	return rewriteKeptIssues(body, withoutIssueEligibility)
}

func withoutKeptPriorities(ctx context.Context, status int, body []byte, kept apirefusal.Form) ([]byte, error) {
	route, mounted := MountedRoute(ctx)
	_, limited := RestrictedPersonViewer(ctx)
	if !limited || !mounted || !answersIssue(route.Shape) && !refusesOverIssues(route.Shape, status) {
		return body, nil
	}
	if status >= http.StatusBadRequest {
		details, err := readKeptRefusalDetails(body, kept)
		if err != nil {
			return nil, err
		}
		if slices.ContainsFunc(PriorityRefusals, func(code apicode.Code) bool { return code.Name() == details.code }) {
			return withoutReason(body, kept)
		}
	}
	return rewriteKeptIssues(body, withoutIssuePriorities)
}

func withoutIssuePriorities(issue []byte) ([]byte, error) {
	var err error
	for member, none := range unreadPriorities {
		if issue, err = replaceMember(issue, member, func([]byte) ([]byte, error) { return none, nil }); err != nil {
			return nil, err
		}
	}
	return issue, nil
}

func rewriteKeptIssues(body []byte, rewrite func(issue []byte) ([]byte, error)) ([]byte, error) {
	kept, err := rewrite(body)
	if err != nil {
		return nil, err
	}
	if kept, err = replaceMember(kept, "issue", rewrite); err != nil {
		return nil, err
	}
	return replaceMember(kept, "changed", func(changed []byte) ([]byte, error) { return rewriteChangedIssues(changed, rewrite) })
}

func rewriteChangedIssues(changed []byte, rewrite func(issue []byte) ([]byte, error)) ([]byte, error) {
	var entries []json.RawMessage
	if err := json.Unmarshal(changed, &entries); err != nil {
		return nil, err
	}
	modified := false
	for index, entry := range entries {
		kept, err := replaceMember(entry, "issue", rewrite)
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

func withoutIssueEligibility(stored []byte) ([]byte, error) {
	if !bytes.HasPrefix(bytes.TrimSpace(stored), []byte("{")) {
		return stored, nil
	}
	return contracts.WithoutMembers(stored, "eligible", "unmet_blockers")
}

// ProjectKeptIssueKeys takes out of a kept answer of a route that changes an issue each issue that its reader may not see. A refusal
// can quote what the request sent, so there a key of a project that the reader doesn't see counts as hidden whether that project
// exists or not: a rule that told the two apart would tell the sender which of the names exist. To a reader who sees every project
// no key is hidden.
func ProjectKeptIssueKeys(ctx context.Context, q store.Queryer, named string, status int, body []byte, kept refusalform.Form) ([]byte, error) {
	route, mounted := MountedRoute(ctx)
	if !mounted || !ViewerHidesRows(ctx) || !answersIssue(route.Shape) && !refusesOverIssues(route.Shape, status) {
		return body, nil
	}
	refused := status >= http.StatusBadRequest
	if refused {
		var err error
		if body, err = withoutWaitedIssueNotFound(ctx, q, body, kept); err != nil {
			return nil, err
		}
	}
	var keys []string
	records := func(key string) bool { keys = append(keys, key); return false }
	looksBelow := refused
	if _, err := (keptIssueSight{hides: records, leavesOut: func(key string) bool {
		looksBelow = true
		return records(key)
	}, kept: kept}).project(body, refused); err != nil {
		return nil, err
	}
	if len(keys) == 0 {
		return body, nil
	}
	hidden, err := HiddenIssueKeys(ctx, q, keys)
	if err == nil && refused {
		err = addKeysOfUnseenProjects(ctx, q, keys, hidden)
	}
	var below map[string]bool
	if err == nil && looksBelow {
		below, err = BelowHiddenIssues(ctx, q, named)
	}
	if err != nil {
		slog.WarnContext(ctx, "dispatch: omit unverified issue details from a kept reply", "route", RouteName(ctx), "error", err)
	} else if len(hidden) == 0 && len(below) == 0 {
		return body, nil
	}
	hides := func(key string) bool { return err != nil || hidden[key] || refused && below[key] }
	return keptIssueSight{hides: hides, leavesOut: func(key string) bool {
		return key != named && (hides(key) || below[key])
	}, kept: kept}.project(body, refused)
}

func addKeysOfUnseenProjects(ctx context.Context, q store.Queryer, keys []string, hidden map[string]bool) error {
	misses, err := CallerMissesProject(ctx, q)
	if err != nil || !misses {
		return err
	}
	sees := ReferenceSeen(ctx)
	for _, key := range keys {
		if project, _ := contracts.IssueProject(key); key != "" && !sees(project) {
			hidden[key] = true
		}
	}
	return nil
}

var waitedIssueNotFound = regexp.MustCompile("^(?s:" +
	fmt.Sprintf(waitedIssueNotFoundText, "(?:"+BlockedByMember+"|"+needsMember+")", ".*") + ")$")

func withoutWaitedIssueNotFound(ctx context.Context, q store.Queryer, body []byte, kept refusalform.Form) ([]byte, error) {
	details, err := readKeptRefusalDetails(body, kept)
	if err != nil || !waitedIssueNotFound.MatchString(details.reason) {
		return body, err
	}
	viewer, _ := ViewerFrom(ctx)
	misses, err := MissesProject(ctx, q, viewer)
	if err != nil {
		slog.WarnContext(ctx, "dispatch: omit the reason of a kept refusal whose reader is unverified", "route", RouteName(ctx), "error", err)
	} else if !misses {
		return body, nil
	}
	return withoutReason(body, kept)
}

func answersIssue(shape RouteShape) bool {
	switch shape.Response.(type) {
	case model.Issue, ClaimAnswer, IssuePatchAnswer, StatusChangeAnswer:
		return true
	}
	return false
}

func refusesOverIssues(shape RouteShape, status int) bool {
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

type keptIssueSight struct {
	hides, leavesOut func(key string) bool
	kept             refusalform.Form
}

func (sight keptIssueSight) project(body []byte, refused bool) ([]byte, error) {
	var err error
	if refused {
		body, err = sight.refusal(body)
	} else if body, err = sight.issue(body); err == nil {
		body, err = replaceMember(body, "issue", sight.issue)
	}
	if err != nil {
		return nil, err
	}
	return replaceMember(body, "changed", sight.changes)
}

func (sight keptIssueSight) issue(issue []byte) ([]byte, error) {
	issue, err := replaceMember(issue, "parent", sight.key)
	if err != nil {
		return nil, err
	}
	if issue, err = replaceMember(issue, "priority_from", sight.key); err != nil {
		return nil, err
	}
	for _, field := range []string{"unmet_blockers", BlockedByMember, needsMember} {
		if issue, err = replaceMember(issue, field, sight.keys); err != nil {
			return nil, err
		}
	}
	if issue, err = replaceMember(issue, "needs_change", sight.needsChange); err != nil {
		return nil, err
	}
	return replaceMember(issue, "components", func(components []byte) ([]byte, error) {
		return replaceMember(components, "inherited_from", sight.key)
	})
}

func (sight keptIssueSight) needsChange(change []byte) ([]byte, error) {
	change, err := replaceMember(change, "added", sight.keys)
	if err != nil {
		return nil, err
	}
	return replaceMember(change, "removed", sight.keys)
}

func (sight keptIssueSight) key(value []byte) ([]byte, error) {
	var key string
	if json.Unmarshal(value, &key) != nil || key == "" || !sight.hides(key) {
		return value, nil
	}
	return []byte("null"), nil
}

func (sight keptIssueSight) keys(value []byte) ([]byte, error) {
	var keys []string
	if json.Unmarshal(value, &keys) != nil {
		return value, nil
	}
	held := len(keys)
	keys = slices.DeleteFunc(keys, sight.hides)
	if len(keys) == held {
		return value, nil
	}
	return json.Marshal(keys)
}

func (sight keptIssueSight) changes(value []byte) ([]byte, error) {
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
		if sight.leavesOut(change.Key) {
			continue
		}
		projected, err := replaceMember(entry, "parent", sight.key)
		if err != nil {
			return nil, err
		}
		if projected, err = replaceMember(projected, "issue", sight.issue); err != nil {
			return nil, err
		}
		seen = append(seen, projected)
	}
	return slices.Concat([]byte("["), bytes.Join(seen, []byte(",")), []byte("]")), nil
}

func (sight keptIssueSight) refusal(body []byte) ([]byte, error) {
	details, err := readKeptRefusalDetails(body, sight.kept)
	if err != nil {
		return nil, err
	}
	if details.code == apicode.PossibleDuplicate.Name() || details.saysOneNamedIssueIsNotFound() ||
		!slices.ContainsFunc(details.named, sight.hides) {
		return body, nil
	}
	if !details.listsIssues() {
		return withoutReason(body, sight.kept)
	}
	issues, reason, err := details.project(sight.hides)
	if err != nil {
		return nil, err
	}
	if issues != nil {
		if body, err = replaceMember(body, "issues", func([]byte) ([]byte, error) { return issues, nil }); err != nil {
			return nil, err
		}
	}
	if body, err = replaceMember(body, "error", func([]byte) ([]byte, error) { return reason, nil }); err != nil {
		return nil, err
	}
	return apirefusal.RestatedProblem(body)
}

func replaceMember(object []byte, name string, rewrite func(member []byte) ([]byte, error)) ([]byte, error) {
	start, end, found := TopLevelMember(object, name)
	if !found {
		return object, nil
	}
	member, err := rewrite(object[start:end])
	if err != nil {
		return nil, err
	}
	return slices.Concat(object[:start], member, object[end:]), nil
}

func withoutReason(body []byte, kept refusalform.Form) ([]byte, error) {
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
	refusal.Error = keptRefusalText
	if kept == refusalform.V2Problem {
		refusal.Steps = nil
		if refusal.Detail != nil {
			refusal.Detail = json.RawMessage(`"` + keptRefusalText + `"`)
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

type keptRefusalDetails struct {
	code, reason string
	issues       []keptRefusalIssue
	named        []string
}

func (details keptRefusalDetails) saysOneNamedIssueIsNotFound() bool {
	return len(details.named) == 1 && slices.ContainsFunc(
		[]string{ParentNotFoundText, foldTargetNotFoundText, AdvancesIssueNotFoundText},
		func(text string) bool { return details.reason == fmt.Sprintf(text, details.named[0]) })
}

func (details keptRefusalDetails) listsIssues() bool {
	return details.code == apicode.ParentStatusConflict.Name() || details.code == apicode.ForeignChildOpen.Name()
}

func readKeptRefusalDetails(body []byte, kept refusalform.Form) (keptRefusalDetails, error) {
	var wire struct {
		Code, Error string
		Issues      []json.RawMessage
	}
	if err := json.Unmarshal(body, &wire); err != nil {
		return keptRefusalDetails{}, fmt.Errorf("decode a kept issue refusal: %w", err)
	}
	named, err := issueKeysIn(body, "changed", refusalform.InvocationStepsMember(kept))
	if err != nil {
		return keptRefusalDetails{}, fmt.Errorf("decode the members of a kept issue refusal: %w", err)
	}
	details := keptRefusalDetails{
		code: wire.Code, reason: wire.Error, issues: make([]keptRefusalIssue, 0, len(wire.Issues)), named: named,
	}
	for _, record := range wire.Issues {
		issue := keptRefusalIssue{record: record}
		if err := json.Unmarshal(record, &issue); err != nil {
			return keptRefusalDetails{}, fmt.Errorf("decode an issue in a kept refusal: %w", err)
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

func (details keptRefusalDetails) hidesIssue(hides func(string) bool) bool {
	return slices.ContainsFunc(details.issues, func(issue keptRefusalIssue) bool { return hides(issue.Key) })
}

func (details keptRefusalDetails) project(hides func(string) bool) (issues, reason []byte, err error) {
	opening, rule := "this change would leave a parent's status out of line with its children's.", " A closed issue has no open issue below it."
	if details.code == apicode.ForeignChildOpen.Name() {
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
