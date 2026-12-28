package api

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
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

func projectKeptIssueKeys(ctx context.Context, q store.Queryer, status int, body []byte) ([]byte, bool, error) {
	route, mounted := mountedRoute(ctx)
	if !mounted || !viewerHidesRows(ctx) {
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
	type member struct {
		start, end int
		key        string
	}
	var edits []edit
	var changed []member
	var changedStart, changedEnd int
	var answered string
	var keys []string
	nullable := func(object []byte, offset int, field string) {
		start, end, found := topLevelMember(object, field)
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
		nullable(object, offset, "parent")
		nullable(object, offset, "priority_from")
	}
	issueMember := func(object []byte, offset int) {
		if start, end, found := topLevelMember(object, "issue"); found {
			issue(object[start:end], offset+start)
		}
	}
	if root {
		issue(body, 0)
	}
	if statusChange {
		issueMember(body, 0)
		if start, end, found := topLevelMember(body, "issue"); found {
			var named struct{ Key string }
			if err := json.Unmarshal(body[start:end], &named); err != nil {
				return nil, false, err
			}
			answered = named.Key
		}
		if start, end, found := topLevelMember(body, "changed"); found {
			changedStart, changedEnd = start, end
			decoder := json.NewDecoder(bytes.NewReader(body[start:end]))
			if open, err := decoder.Token(); err == nil && open == json.Delim('[') {
				for decoder.More() {
					var entry json.RawMessage
					if err := decoder.Decode(&entry); err != nil {
						return nil, false, err
					}
					offset := start + int(decoder.InputOffset()) - len(entry)
					var named struct{ Key string }
					if err := json.Unmarshal(entry, &named); err != nil {
						return nil, false, err
					}
					changed = append(changed, member{start: offset, end: offset + len(entry), key: named.Key})
					keys = append(keys, named.Key)
					nullable(entry, offset, "parent")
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
	hidden, err := hiddenIssueKeys(ctx, q, keys)
	if err != nil {
		slog.WarnContext(ctx, "dispatch: omit unverified issue details from a kept reply", "route", routeName(ctx), "error", err)
	} else if len(hidden) == 0 {
		return body, false, nil
	}
	hides := func(key string) bool { return err != nil || hidden[key] }
	if details.hidesIssue(hides) || slices.ContainsFunc(details.reasonKeys, hides) {
		issueText, reason, err := details.project(hides)
		if err != nil {
			return nil, false, err
		}
		if issueText != nil {
			if start, end, found := topLevelMember(body, "issues"); found {
				edits = append(edits, edit{start: start, end: end, replacement: issueText})
			}
		}
		if start, end, found := topLevelMember(body, "error"); found {
			edits = append(edits, edit{start: start, end: end, replacement: reason})
		}
	}
	splice := func(start, end int) []byte {
		slices.SortFunc(edits, func(a, b edit) int { return cmp.Compare(a.start, b.start) })
		projected := make([]byte, 0, end-start)
		offset := start
		for _, edit := range edits {
			if edit.start < start || edit.end > end || edit.replacement == nil && !hides(edit.key) {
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
		return append(projected, body[offset:end]...)
	}
	leavesOut := func(entry member) bool { return entry.key != answered && hides(entry.key) }
	if slices.ContainsFunc(changed, leavesOut) {
		var seen [][]byte
		for _, entry := range changed {
			if !leavesOut(entry) {
				seen = append(seen, splice(entry.start, entry.end))
			}
		}
		edits = slices.DeleteFunc(edits, func(edit edit) bool { return edit.start >= changedStart && edit.end <= changedEnd })
		edits = append(edits, edit{start: changedStart, end: changedEnd, replacement: slices.Concat([]byte("["), bytes.Join(seen, []byte(",")), []byte("]"))})
	}
	return splice(0, len(body)), true, nil
}

func keptIssueAnswerShapes(shape routeShape, status int) (root, statusChange, conflict bool) {
	consider := func(body any) {
		switch body.(type) {
		case model.Issue, claimAnswer, issuePatchAnswer:
			root = true
		case statusChangeAnswer, statusChangeRefusal:
			statusChange = true
		case statusChangeConflict:
			statusChange, conflict = true, true
		case parentStatusConflictBody, foreignChildOpenError:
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
	case "PARENT_STATUS_CONFLICT", "FOREIGN_CHILD_OPEN":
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
	case "PARENT_STATUS_CONFLICT":
		text.WriteString("this change would leave a parent's status out of line with its children's.")
	case "FOREIGN_CHILD_OPEN":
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
	if details.code == "PARENT_STATUS_CONFLICT" {
		text.WriteString(" A closed issue has no open issue below it.")
	} else {
		text.WriteString(" It is accepted or closed only once each child is done or in icebox.")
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
