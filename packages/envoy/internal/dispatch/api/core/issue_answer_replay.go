package core

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"net/http"
	"regexp"
	"slices"
	"strings"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/text"
)

const (
	hiddenIssueHolder = "an issue of another project"
	hiddenAncestor    = "an ancestor"

	keptRefusalWithheld = "this saved refusal cannot be shown because an issue key in it is not readable now; " +
		"send the request under a new Idempotency-Key"
)

var issueKeyShaped = regexp.MustCompile(text.IssueKeyShape)

type withheldRefusal struct {
	Code    string          `json:"code"`
	Error   string          `json:"error"`
	Changed json.RawMessage `json:"changed,omitempty"`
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
	route, mounted := mountedRoute(ctx)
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
	route, mounted := mountedRoute(ctx)
	if !mounted || !ViewerHidesRows(ctx) {
		return body, false, nil
	}
	projected, changed, err := projectKeptIssueMembers(ctx, q, route.Shape, status, body)
	if err != nil || status < http.StatusBadRequest {
		return projected, changed, err
	}
	withheld := withheldRefusal{Code: KeptRefusalCode(body), Error: keptRefusalWithheld}
	judged := projected
	if _, statusChange, _ := keptIssueAnswerShapes(route.Shape, status); statusChange {
		if start, end, found := TopLevelMember(projected, "changed"); found {
			judged = slices.Concat(projected[:start], projected[end:])
			withheld.Changed = projected[start:end]
		}
	}
	viewer := ViewerFrom(ctx)
	readable, err := ReadsEveryIssue(ctx, q, viewer, issueKeyShaped.FindAllString(string(judged), -1))
	if err != nil {
		slog.WarnContext(ctx, "dispatch: withhold an unverified kept refusal", "route", RouteName(ctx), "error", err)
	} else if readable {
		return projected, changed, nil
	}
	answer, err := json.Marshal(withheld)
	return answer, true, err
}

// ProjectIssueAnswer is answer, which the mounted route gives at status, without each issue that its reader may not see.
func (s *Server) ProjectIssueAnswer(ctx context.Context, status int, answer any) (any, error) {
	route, mounted := mountedRoute(ctx)
	if !mounted || s.Deps.Store == nil || !ViewerHidesRows(ctx) {
		return answer, nil
	}
	body, err := json.Marshal(answer)
	if err != nil {
		return nil, err
	}
	projected, changed, err := projectKeptIssueMembers(ctx, s.Deps.Store.Pool, route.Shape, status, body)
	if err != nil {
		return nil, err
	}
	if !changed {
		return answer, nil
	}
	return json.RawMessage(projected), nil
}

func ReadsEveryIssue(ctx context.Context, q store.Queryer, viewer model.Viewer, keys []string) (bool, error) {
	if len(keys) == 0 {
		return true, nil
	}
	slices.Sort(keys)
	keys = slices.Compact(keys)
	var readable int
	err := q.QueryRow(ctx, `select count(*) from issues i
		where i.key = any($1::text[]) and `+access.ProjectClause("i.project_key", "$2"),
		keys, access.VisibilityArgument(viewer)).Scan(&readable)
	return readable == len(keys), err
}

func projectKeptIssueMembers(ctx context.Context, q store.Queryer, shape RouteShape, status int, body []byte) ([]byte, bool, error) {
	root, statusChange, conflict := keptIssueAnswerShapes(shape, status)
	if !root && !statusChange && !conflict {
		return body, false, nil
	}

	type edit struct {
		start, end  int
		key         string
		replacement []byte
	}
	type arrayEntry struct {
		start, end int
		key        string
	}
	var edits []edit
	var arrays [][]arrayEntry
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
	array := func(object []byte, offset int, field, keyField string, visit func([]byte, int) error) error {
		start, end, found := TopLevelMember(object, field)
		if !found || object[start] != '[' {
			return nil
		}
		decoder := json.NewDecoder(bytes.NewReader(object[start:end]))
		if _, err := decoder.Token(); err != nil {
			return err
		}
		var entries []arrayEntry
		var record json.RawMessage
		for decoder.More() {
			if err := decoder.Decode(&record); err != nil {
				return err
			}
			last := start + int(decoder.InputOffset())
			first := last - len(record)
			value := object[first:last]
			keyText := value
			if keyField != "" {
				keyStart, keyEnd, found := TopLevelMember(value, keyField)
				if !found {
					return fmt.Errorf("read %s in a kept issue reply: entry has no %s", field, keyField)
				}
				keyText = value[keyStart:keyEnd]
			}
			var key string
			if err := json.Unmarshal(keyText, &key); err != nil {
				return err
			}
			entries = append(entries, arrayEntry{start: offset + first, end: offset + last, key: key})
			keys = append(keys, key)
			if visit != nil {
				if err := visit(value, offset+first); err != nil {
					return err
				}
			}
		}
		arrays = append(arrays, entries)
		return nil
	}
	issue := func(object []byte, offset int) error {
		member(object, offset, "parent")
		member(object, offset, "priority_from")
		if start, end, found := TopLevelMember(object, "components"); found {
			member(object[start:end], offset+start, "inherited_from")
		}
		for _, field := range []string{"blocked_by", "needs", "unmet_blockers"} {
			if err := array(object, offset, field, "", nil); err != nil {
				return err
			}
		}
		if start, end, found := TopLevelMember(object, "needs_change"); found {
			for _, field := range []string{"added", "removed"} {
				if err := array(object[start:end], offset+start, field, "", nil); err != nil {
					return err
				}
			}
		}
		return nil
	}
	issueMember := func(object []byte, offset int) error {
		if start, end, found := TopLevelMember(object, "issue"); found {
			return issue(object[start:end], offset+start)
		}
		return nil
	}
	if root {
		if err := issue(body, 0); err != nil {
			return nil, false, err
		}
	}
	var answered string
	if statusChange {
		if err := issueMember(body, 0); err != nil {
			return nil, false, err
		}
		if start, end, found := TopLevelMember(body, "issue"); found {
			var named struct{ Key string }
			if err := json.Unmarshal(body[start:end], &named); err != nil {
				return nil, false, err
			}
			answered = named.Key
		}
		if err := array(body, 0, "changed", "key", func(entry []byte, offset int) error {
			member(entry, offset, "parent")
			return issueMember(entry, offset)
		}); err != nil {
			return nil, false, err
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
	withheld := WithheldIssueKeys(ctx, q, keys)
	hides := func(key string) bool { return key != answered && withheld(key) }
	if !slices.ContainsFunc(keys, hides) {
		return body, false, nil
	}
	for _, entries := range arrays {
		for i := 0; i < len(entries); {
			if !hides(entries[i].key) {
				i++
				continue
			}
			first := i
			for i < len(entries) && hides(entries[i].key) {
				i++
			}
			start, end := entries[first].start, entries[i-1].end
			if i < len(entries) {
				end = entries[i].start
			} else if first > 0 {
				start = entries[first-1].end
			}
			edits = append(edits, edit{start: start, end: end, replacement: []byte{}})
		}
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
	slices.SortFunc(edits, func(a, b edit) int {
		if order := cmp.Compare(a.start, b.start); order != 0 {
			return order
		}
		return cmp.Compare(b.end, a.end)
	})
	projected := make([]byte, 0, len(body))
	offset := 0
	for _, edit := range edits {
		if edit.start < offset || edit.replacement == nil && !hides(edit.key) {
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
	return append(projected, body[offset:]...), true, nil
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
		if _, changes := answer.Body.(StatusChangeRefusal); changes && status >= http.StatusBadRequest {
			statusChange = true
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
