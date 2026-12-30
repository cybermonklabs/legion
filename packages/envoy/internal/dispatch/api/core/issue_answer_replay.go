package core

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"net/http"
	"slices"
	"strings"
	"unicode"

	"github.com/sjawhar/envoy/internal/contracts"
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
	if kept, err = hideKeptClaimHolders(ctx, q, status, kept); err != nil {
		return nil, false, err
	}
	projected, changed, err := ProjectKeptIssueKeys(ctx, q, status, kept)
	return projected, changed || !bytes.Equal(kept, body), err
}

func withoutKeptIssueEligibility(ctx context.Context, status int, body []byte) ([]byte, error) {
	route, mounted := mountedRoute(ctx)
	if !mounted || route.Version != ApiV1 {
		return body, nil
	}
	return rewriteKeptIssues(route.Shape, status, body, withoutIssueEligibility)
}

func hideKeptClaimHolders(ctx context.Context, q store.Queryer, status int, body []byte) ([]byte, error) {
	route, mounted := mountedRoute(ctx)
	if !mounted || !ViewerHidesRows(ctx) {
		return body, nil
	}
	eachClaim := func(rewrite func(stored []byte) ([]byte, error)) ([]byte, error) {
		return rewriteKeptIssues(route.Shape, status, body, func(issue []byte) ([]byte, error) {
			return rewriteTopLevelMember(issue, "claim", rewrite)
		})
	}
	var kept []*model.IssueClaim
	if _, err := eachClaim(func(stored []byte) ([]byte, error) {
		var claim *model.IssueClaim
		err := json.Unmarshal(stored, &claim)
		kept = append(kept, claim)
		return stored, err
	}); err != nil {
		return nil, err
	}
	shown, held := slices.Clone(kept), make([]HeldClaim, len(kept))
	for index := range shown {
		held[index].Claim = &shown[index]
	}
	HideWrittenClaimHolders(ctx, q, held...)
	index := -1
	return eachClaim(func(stored []byte) ([]byte, error) {
		index++
		if shown[index] == kept[index] {
			return stored, nil
		}
		return json.Marshal(shown[index])
	})
}

func rewriteKeptIssues(shape RouteShape, status int, body []byte, rewrite func(issue []byte) ([]byte, error)) ([]byte, error) {
	root, statusChange, _ := keptIssueAnswerShapes(shape, status)
	switch {
	case root:
		return rewrite(body)
	case statusChange:
		kept, err := rewriteTopLevelMember(body, "issue", rewrite)
		if err != nil {
			return nil, err
		}
		return rewriteTopLevelMember(kept, "changed", func(changed []byte) ([]byte, error) { return rewriteChangedIssues(changed, rewrite) })
	}
	return body, nil
}

func rewriteChangedIssues(changed []byte, rewrite func(issue []byte) ([]byte, error)) ([]byte, error) {
	var entries []json.RawMessage
	if err := json.Unmarshal(changed, &entries); err != nil {
		return nil, err
	}
	modified := false
	for index, entry := range entries {
		kept, err := rewriteTopLevelMember(entry, "issue", rewrite)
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
	route, mounted := mountedRoute(ctx)
	if !mounted || !ViewerHidesRows(ctx) {
		return body, false, nil
	}
	root, statusChange, refusal := keptIssueAnswerShapes(route.Shape, status)
	if !root && !statusChange && !refusal {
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
	type keyList struct {
		start, end int
		keys       []string
	}
	var edits []edit
	var lists []keyList
	var changed []member
	var changedStart, changedEnd int
	var answered string
	var keys []string
	nullable := func(object []byte, offset int, field string) {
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
		nullable(object, offset, "parent")
		nullable(object, offset, "priority_from")
		start, end, found := TopLevelMember(object, "unmet_blockers")
		if !found {
			return
		}
		var blockers []string
		if json.Unmarshal(object[start:end], &blockers) == nil && len(blockers) > 0 {
			lists = append(lists, keyList{start: offset + start, end: offset + end, keys: blockers})
			keys = append(keys, blockers...)
		}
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
		if start, end, found := TopLevelMember(body, "issue"); found {
			var named struct{ Key string }
			if err := json.Unmarshal(body[start:end], &named); err != nil {
				return nil, false, err
			}
			answered = named.Key
		}
		if start, end, found := TopLevelMember(body, "changed"); found {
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
	var details keptRefusalDetails
	if refusal {
		var err error
		details, err = readKeptRefusalDetails(body)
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
	hides := func(key string) bool { return err != nil || hidden[key] }
	for _, list := range lists {
		if !slices.ContainsFunc(list.keys, hides) {
			continue
		}
		seen, err := json.Marshal(slices.DeleteFunc(list.keys, hides))
		if err != nil {
			return nil, false, err
		}
		edits = append(edits, edit{start: list.start, end: list.end, replacement: seen})
	}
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

func keptIssueAnswerShapes(shape RouteShape, status int) (root, statusChange, refusal bool) {
	consider := func(body any) {
		switch body.(type) {
		case model.Issue, ClaimAnswer, IssuePatchAnswer:
			root = true
		case StatusChangeAnswer, StatusChangeRefusal:
			statusChange = true
		case StatusChangeConflict:
			statusChange, refusal = true, true
		case ParentStatusConflictBody, ForeignChildOpenError:
			refusal = true
		}
	}
	if status >= http.StatusBadRequest {
		switch shape.Response.(type) {
		case model.Issue, IssuePatchAnswer, StatusChangeAnswer:
			refusal = true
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
	return root, statusChange, refusal
}

type keptRefusalIssue struct {
	Key, Status string
	record      json.RawMessage
}

type keptRefusalDetails struct {
	code       string
	issues     []keptRefusalIssue
	reasonKeys []string
}

func readKeptRefusalDetails(body []byte) (keptRefusalDetails, error) {
	var wire struct {
		Code   string
		Error  string
		Issues []json.RawMessage
	}
	if err := json.Unmarshal(body, &wire); err != nil {
		return keptRefusalDetails{}, fmt.Errorf("decode a kept issue refusal: %w", err)
	}
	details := keptRefusalDetails{
		code: wire.Code, issues: make([]keptRefusalIssue, 0, len(wire.Issues)), reasonKeys: issueKeysIn(wire.Error),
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

func issueKeysIn(text string) []string {
	var keys []string
	outsideKey := func(char rune) bool { return char != '-' && !unicode.IsLetter(char) && !unicode.IsDigit(char) }
	for word := range strings.FieldsFuncSeq(text, outsideKey) {
		if _, ok := contracts.IssueProject(word); ok {
			keys = append(keys, word)
		}
	}
	return keys
}

func (details keptRefusalDetails) hidesIssue(hides func(string) bool) bool {
	return slices.ContainsFunc(details.issues, func(issue keptRefusalIssue) bool { return hides(issue.Key) })
}

func (details keptRefusalDetails) project(hides func(string) bool) (issues, reason []byte, err error) {
	var text strings.Builder
	switch details.code {
	case "PARENT_STATUS_CONFLICT":
		text.WriteString("this change would leave a parent's status out of line with its children's.")
	case "FOREIGN_CHILD_OPEN":
		text.WriteString("this issue has an open child of another project.")
	default:
		text.WriteString("this request was refused because of an issue that you may not see.")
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
	switch details.code {
	case "PARENT_STATUS_CONFLICT":
		text.WriteString(" A closed issue has no open issue below it.")
	case "FOREIGN_CHILD_OPEN":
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
