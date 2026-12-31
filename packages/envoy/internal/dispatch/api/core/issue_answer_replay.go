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
	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/apirefusal"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/text"
)

const keptRefusalText = "this request was refused when it was first sent: send it under a new Idempotency-Key to read why"

func ProjectAdmissionLinks(ctx context.Context, q store.Queryer, reply []byte) ([]byte, error) {
	if !ViewerHidesRows(ctx) {
		return reply, nil
	}
	links := func(reply []byte, hides func(string) bool) ([]byte, error) {
		sight := keptIssueSight{hides: hides}
		reply, err := replaceMember(reply, "blocked_by", sight.keys)
		if err != nil {
			return nil, err
		}
		return replaceMember(reply, "needs", sight.keys)
	}
	var keys []string
	if _, err := links(reply, func(key string) bool { keys = append(keys, key); return false }); err != nil {
		return nil, err
	}
	hidden, err := HiddenIssueKeys(ctx, q, keys)
	if err != nil || len(hidden) == 0 {
		return reply, err
	}
	return links(reply, func(key string) bool { return hidden[key] })
}

func ProjectKeptIssueAnswer(ctx context.Context, q store.Queryer, named string, status int, body []byte, kept apirefusal.Form) ([]byte, error) {
	body, err := withoutKeptIssueEligibility(ctx, body)
	if err != nil {
		return nil, err
	}
	return ProjectKeptIssueKeys(ctx, q, named, status, body, kept)
}

func withoutKeptIssueEligibility(ctx context.Context, body []byte) ([]byte, error) {
	route, mounted := MountedRoute(ctx)
	if !mounted || route.Version != ApiV1 || !answersIssue(route.Shape) {
		return body, nil
	}
	kept, err := withoutIssueEligibility(body)
	if err != nil {
		return nil, err
	}
	if kept, err = replaceMember(kept, "issue", withoutIssueEligibility); err != nil {
		return nil, err
	}
	return replaceMember(kept, "changed", withoutChangedIssuesEligibility)
}

func withoutChangedIssuesEligibility(changed []byte) ([]byte, error) {
	var entries []json.RawMessage
	if err := json.Unmarshal(changed, &entries); err != nil {
		return nil, err
	}
	modified := false
	for index, entry := range entries {
		kept, err := replaceMember(entry, "issue", withoutIssueEligibility)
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
	if !bytes.Contains(stored, []byte(`"eligible"`)) && !bytes.Contains(stored, []byte(`"unmet_blockers"`)) {
		return stored, nil
	}
	if !bytes.HasPrefix(bytes.TrimSpace(stored), []byte("{")) {
		return stored, nil
	}
	var members map[string]json.RawMessage
	if err := json.Unmarshal(stored, &members); err != nil {
		return nil, err
	}
	held := len(members)
	delete(members, "eligible")
	delete(members, "unmet_blockers")
	if len(members) == held {
		return stored, nil
	}
	return contracts.EncodeInStoredOrder(stored, members)
}

func ProjectKeptIssueKeys(ctx context.Context, q store.Queryer, named string, status int, body []byte, kept apirefusal.Form) ([]byte, error) {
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

// projectKeptRefusal takes the reason of a kept refusal, and every other member beside its code, from a caller who
// doesn't see what they name. A 404 and UNKNOWN_CHECK keep their words: they name only what the request itself named.
func (s *Server) projectKeptRefusal(r *http.Request, status int, body []byte) ([]byte, error) {
	ctx := r.Context()
	route, mounted := MountedRoute(ctx)
	if !mounted || status < http.StatusBadRequest || status == http.StatusNotFound || !ViewerHidesRows(ctx) ||
		route.Sight != SightPath && route.Sight != SightProjectSettings ||
		answersIssue(route.Shape) || refusesOverIssues(route.Shape, status) {
		return body, nil
	}
	var refusal struct {
		Code  string `json:"code"`
		Error string `json:"error"`
	}
	if err := json.Unmarshal(body, &refusal); err != nil {
		return nil, fmt.Errorf("decode a kept refusal: %w", err)
	}
	if refusal.Code == apicode.UnknownCheck.Name() {
		return body, nil
	}
	hidden, err := s.keptRefusalNamesHidden(r, body)
	if err != nil {
		slog.WarnContext(ctx, "dispatch: omit the reason of a kept refusal whose reader is unverified", "route", RouteName(ctx), "error", err)
	} else if !hidden {
		return body, nil
	}
	refusal.Error = keptRefusalText
	return json.Marshal(refusal)
}

var (
	projectKeyInText = regexp.MustCompile(`\b[A-Z][A-Z0-9]{1,9}\b`)
	uuidInText       = regexp.MustCompile(`(?i)\b[0-9a-f]{8}(?:-[0-9a-f]{4}){3}-[0-9a-f]{12}\b`)
)

// keptRefusalNamesHidden is whether a kept refusal names an issue or a project that the request's caller doesn't see,
// or an item by an id that isn't the path's own: its words don't say where that item stands.
func (s *Server) keptRefusalNamesHidden(r *http.Request, body []byte) (bool, error) {
	texts, err := textsIn(body, "code")
	if err != nil {
		return false, fmt.Errorf("decode the members of a kept refusal: %w", err)
	}
	ctx, q := r.Context(), s.Deps.Store.Pool
	var issues, projects []string
	for _, words := range texts {
		for _, id := range uuidInText.FindAllString(words, -1) {
			if !strings.EqualFold(id, r.PathValue("id")) {
				return true, nil
			}
		}
		issues = append(issues, issueKeyInText.FindAllString(words, -1)...)
		projects = append(projects, projectKeyInText.FindAllString(words, -1)...)
	}
	hidden, err := HiddenIssueKeys(ctx, q, issues)
	if err != nil || len(hidden) != 0 || len(projects) == 0 {
		return len(hidden) != 0, err
	}
	viewer, _ := ViewerFrom(ctx)
	var named bool
	if err := q.QueryRow(ctx, `select exists (select from unnest($1::text[]) named (key) where `+
		`not `+access.ProjectClause("named.key", "$2")+` and exists (select from projects p where p.key = named.key))`, projects, access.VisibilityArgument(viewer)).Scan(&named); err != nil {
		return false, fmt.Errorf("read whether a kept refusal names a hidden project: %w", err)
	}
	return named, nil
}

var waitedIssueNotFound = regexp.MustCompile("^(?s:" +
	fmt.Sprintf(waitedIssueNotFoundText, "(?:"+blockedByMember+"|"+needsMember+")", ".*") + ")$")

func withoutWaitedIssueNotFound(ctx context.Context, q store.Queryer, body []byte, kept apirefusal.Form) ([]byte, error) {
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
	listsIssues := func(answer RouteAnswer) bool {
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
	kept             apirefusal.Form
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
	return replaceMember(issue, "unmet_blockers", sight.keys)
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

func withoutReason(body []byte, kept apirefusal.Form) ([]byte, error) {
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
	if kept == apirefusal.V2Problem {
		refusal.Steps = nil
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
		[]string{parentNotFoundText, foldTargetNotFoundText, advancesIssueNotFoundText},
		func(text string) bool { return details.reason == fmt.Sprintf(text, details.named[0]) })
}

func (details keptRefusalDetails) listsIssues() bool {
	return details.code == apicode.ParentStatusConflict.Name() || details.code == apicode.ForeignChildOpen.Name()
}

func readKeptRefusalDetails(body []byte, kept apirefusal.Form) (keptRefusalDetails, error) {
	var wire struct {
		Code, Error string
		Issues      []json.RawMessage
	}
	if err := json.Unmarshal(body, &wire); err != nil {
		return keptRefusalDetails{}, fmt.Errorf("decode a kept issue refusal: %w", err)
	}
	named, err := issueKeysIn(body, "changed", apirefusal.InvocationStepsMember(kept))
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

var issueKeyInText = regexp.MustCompile(text.IssueKeyShape)

func issueKeysIn(body []byte, leftOut ...string) ([]string, error) {
	texts, err := textsIn(body, leftOut...)
	var keys []string
	for _, words := range texts {
		keys = append(keys, issueKeyInText.FindAllString(words, -1)...)
	}
	return keys, err
}

func textsIn(body []byte, leftOut ...string) ([]string, error) {
	var texts []string
	decoder := jsontext.NewDecoder(bytes.NewReader(body), jsontext.AllowDuplicateNames(true), jsontext.AllowInvalidUTF8(true))
	for {
		token, err := decoder.ReadToken()
		if errors.Is(err, io.EOF) {
			return texts, nil
		}
		if err != nil {
			return nil, err
		}
		if token.Kind() != '"' {
			continue
		}
		depth := decoder.StackDepth()
		if within, read := decoder.StackIndex(depth); within != '{' || read%2 == 0 {
			texts = append(texts, token.String())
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
