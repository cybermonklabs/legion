package core

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"slices"
	"strings"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/apirefusal"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

func ProjectAdmissionLinks(ctx context.Context, q store.Queryer, reply []byte) ([]byte, error) {
	if !ViewerHidesRows(ctx) {
		return reply, nil
	}
	var issue model.Issue
	if err := json.Unmarshal(reply, &issue); err != nil {
		return nil, fmt.Errorf("read the admission receipt's issue: %w", err)
	}
	keys := slices.Concat(issue.BlockedBy, issue.Needs)
	hidden, err := HiddenIssueKeys(ctx, q, keys)
	if err != nil {
		return nil, err
	}
	if len(hidden) == 0 {
		return reply, nil
	}
	fields := []struct {
		name string
		keys []string
	}{{"blocked_by", issue.BlockedBy}, {"needs", issue.Needs}}
	for _, field := range fields {
		start, end, found := TopLevelMember(reply, field.name)
		if !found || !slices.ContainsFunc(field.keys, func(key string) bool { return hidden[key] }) {
			continue
		}
		visible := slices.DeleteFunc(field.keys, func(key string) bool { return hidden[key] })
		encoded, err := json.Marshal(visible)
		if err != nil {
			return nil, err
		}
		reply = slices.Concat(reply[:start], encoded, reply[end:])
	}
	return reply, nil
}

func ProjectKeptIssueAnswer(ctx context.Context, q store.Queryer, status int, body []byte) ([]byte, bool, error) {
	kept, err := withoutKeptIssueEligibility(ctx, status, body)
	if err != nil {
		return nil, false, err
	}
	projected, changed, err := ProjectKeptIssueKeys(ctx, q, status, kept)
	return projected, changed || len(kept) != len(body), err
}

func withoutKeptIssueEligibility(ctx context.Context, status int, body []byte) ([]byte, error) {
	route, mounted := MountedRoute(ctx)
	if !mounted || route.Version != ApiV1 {
		return body, nil
	}
	root, statusChange, _ := keptIssueAnswerShapes(route.Shape, status)
	switch {
	case root:
		return withoutIssueEligibility(body)
	case statusChange:
		kept, err := rewriteTopLevelMember(body, "issue", withoutIssueEligibility)
		if err != nil {
			return nil, err
		}
		return rewriteTopLevelMember(kept, "changed", withoutChangedIssuesEligibility)
	}
	return body, nil
}

func withoutChangedIssuesEligibility(changed []byte) ([]byte, error) {
	var entries []json.RawMessage
	if err := json.Unmarshal(changed, &entries); err != nil {
		return nil, err
	}
	modified := false
	for index, entry := range entries {
		kept, err := rewriteTopLevelMember(entry, "issue", withoutIssueEligibility)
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

func rewriteTopLevelMember(object []byte, name string, rewrite func([]byte) ([]byte, error)) ([]byte, error) {
	start, end, found := TopLevelMember(object, name)
	if !found {
		return object, nil
	}
	value, err := rewrite(object[start:end])
	if err != nil {
		return nil, err
	}
	if bytes.Equal(value, object[start:end]) {
		return object, nil
	}
	return slices.Concat(object[:start], value, object[end:]), nil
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

func ProjectKeptIssueKeys(ctx context.Context, q store.Queryer, status int, body []byte) ([]byte, bool, error) {
	route, mounted := MountedRoute(ctx)
	if !mounted || !ViewerHidesRows(ctx) {
		return body, false, nil
	}
	root, statusChange, conflict := keptIssueAnswerShapes(route.Shape, status)
	if !root && !statusChange && !conflict {
		return body, false, nil
	}

	type edit struct {
		start, end  int
		key         string
		replacement []byte
	}
	var edits []edit
	var keys []string
	member := func(object []byte, offset int, field string) {
		start, end, found := TopLevelMember(object, field)
		if !found || object[start] != '"' {
			return
		}
		var key string
		if json.Unmarshal(object[start:end], &key) == nil && key != "" {
			edits = append(edits, edit{start: offset + start, end: offset + end, key: key})
			keys = append(keys, key)
		}
	}
	issue := func(object []byte, offset int) {
		member(object, offset, "parent")
		member(object, offset, "priority_from")
	}
	issueMember := func(object []byte, offset int) {
		if start, end, found := TopLevelMember(object, "issue"); found {
			issue(object[start:end], offset+start)
		}
	}
	if root {
		issue(body, 0)
	}
	if statusChange {
		issueMember(body, 0)
		if start, end, found := TopLevelMember(body, "changed"); found {
			decoder := json.NewDecoder(bytes.NewReader(body[start:end]))
			if open, err := decoder.Token(); err == nil && open == json.Delim('[') {
				for decoder.More() {
					var entry json.RawMessage
					if err := decoder.Decode(&entry); err != nil {
						return nil, false, err
					}
					offset := start + int(decoder.InputOffset()) - len(entry)
					member(entry, offset, "parent")
					issueMember(entry, offset)
				}
			}
		}
	}
	var details keptConflictDetails
	if conflict {
		var err error
		details, err = readKeptConflictDetails(body)
		if err != nil {
			return nil, false, err
		}
		for _, issue := range details.issues {
			keys = append(keys, issue.Key)
		}
		keys = append(keys, details.reasonKeys...)
	}
	if len(keys) == 0 {
		return body, false, nil
	}
	hidden, err := HiddenIssueKeys(ctx, q, keys)
	if err != nil {
		slog.WarnContext(ctx, "dispatch: omit unverified issue details from a kept reply", "route", RouteName(ctx), "error", err)
	} else if len(hidden) == 0 {
		return body, false, nil
	}
	rewrittenError := false
	hides := func(key string) bool { return err != nil || hidden[key] }
	if details.hidesIssue(hides) || slices.ContainsFunc(details.reasonKeys, hides) {
		issueText, reason, err := details.project(hides)
		if err != nil {
			return nil, false, err
		}
		if issueText != nil {
			if start, end, found := TopLevelMember(body, "issues"); found {
				edits = append(edits, edit{start: start, end: end, replacement: issueText})
			}
		}
		if start, end, found := TopLevelMember(body, "error"); found {
			edits = append(edits, edit{start: start, end: end, replacement: reason})
			rewrittenError = true
		}
	}
	slices.SortFunc(edits, func(a, b edit) int { return cmp.Compare(a.start, b.start) })
	projected := make([]byte, 0, len(body))
	offset := 0
	for _, edit := range edits {
		if edit.replacement == nil && !hides(edit.key) {
			continue
		}
		projected = append(projected, body[offset:edit.start]...)
		if edit.replacement == nil {
			projected = append(projected, "null"...)
		} else {
			projected = append(projected, edit.replacement...)
		}
		offset = edit.end
	}
	projected = append(projected, body[offset:]...)
	if rewrittenError {
		var notRestated error
		projected, notRestated = apirefusal.RestatedProblem(projected)
		if notRestated != nil {
			return nil, false, fmt.Errorf("restate the detail of a kept problem: %w", notRestated)
		}
	}
	return projected, true, nil
}

func keptIssueAnswerShapes(shape RouteShape, status int) (root, statusChange, conflict bool) {
	consider := func(body any) {
		switch body.(type) {
		case model.Issue, ClaimAnswer, IssuePatchAnswer:
			root = true
		case StatusChangeAnswer, StatusChangeRefusal:
			statusChange = true
		case StatusChangeConflict:
			statusChange, conflict = true, true
		case ParentStatusConflictBody, ForeignChildOpenError:
			conflict = true
		}
	}
	if status == shape.Status {
		consider(shape.Response)
	}
	for _, answer := range shape.Also {
		if status == answer.Status {
			consider(answer.Body)
		}
	}
	for _, answer := range shape.Refusals {
		if status == answer.Status {
			consider(answer.Body)
		}
	}
	return root, statusChange, conflict
}

type keptConflictIssue struct {
	Key, Status string
	record      json.RawMessage
}

type keptConflictDetails struct {
	code       string
	issues     []keptConflictIssue
	reasonKeys []string
}

func readKeptConflictDetails(body []byte) (keptConflictDetails, error) {
	var wire struct {
		Code   string
		Error  string
		Issues []json.RawMessage
	}
	if err := json.Unmarshal(body, &wire); err != nil {
		return keptConflictDetails{}, fmt.Errorf("decode a kept issue conflict: %w", err)
	}
	switch wire.Code {
	case apicode.ParentStatusConflict.Name(), apicode.ForeignChildOpen.Name():
	default:
		return keptConflictDetails{}, nil
	}
	details := keptConflictDetails{code: wire.Code, issues: make([]keptConflictIssue, 0, len(wire.Issues))}
	for word := range strings.FieldsSeq(wire.Error) {
		key := strings.Trim(word, ".,;:()")
		if _, ok := contracts.IssueProject(key); ok {
			details.reasonKeys = append(details.reasonKeys, key)
		}
	}
	for _, record := range wire.Issues {
		issue := keptConflictIssue{record: record}
		if err := json.Unmarshal(record, &issue); err != nil {
			return keptConflictDetails{}, fmt.Errorf("decode an issue in a kept conflict: %w", err)
		}
		details.issues = append(details.issues, issue)
	}
	return details, nil
}

func (details keptConflictDetails) hidesIssue(hides func(string) bool) bool {
	return slices.ContainsFunc(details.issues, func(issue keptConflictIssue) bool { return hides(issue.Key) })
}

func (details keptConflictDetails) project(hides func(string) bool) (issues, reason []byte, err error) {
	var text strings.Builder
	switch details.code {
	case apicode.ParentStatusConflict.Name():
		text.WriteString("this change would leave a parent's status out of line with its children's.")
	case apicode.ForeignChildOpen.Name():
		text.WriteString("this issue has an open child of another project.")
	}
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
		fmt.Fprintf(&text, " %s (%s).", issue.Key, issue.Status)
	}
	if details.code == apicode.ParentStatusConflict.Name() {
		text.WriteString(" A closed issue has no open issue below it.")
	} else {
		text.WriteString(" It is accepted only once each child is done or in icebox, and closed only once each child is done.")
	}
	if visible != nil {
		issues, err = json.Marshal(visible)
		if err != nil {
			return nil, nil, err
		}
	}
	reason, err = json.Marshal(text.String())
	return issues, reason, err
}
