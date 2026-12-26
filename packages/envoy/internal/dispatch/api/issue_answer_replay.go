package api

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

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/text"
)

func (s *server) authorizeStoredIssueCreate(w http.ResponseWriter, r *http.Request, status int, body []byte) bool {
	var keys []string
	switch {
	case status >= http.StatusOK && status < http.StatusMultipleChoices:
		var issue struct {
			Key string `json:"key"`
		}
		if err := json.Unmarshal(body, &issue); err != nil {
			s.writeHandlerError(w, r, err)
			return false
		}
		if issue.Key == "" {
			s.writeHandlerError(w, r, fmt.Errorf("read a kept issue create: answer has no issue key"))
			return false
		}
		keys = []string{issue.Key}
	case status == http.StatusConflict:
		var refusal issueDuplicateError
		if err := json.Unmarshal(body, &refusal); err != nil {
			s.writeHandlerError(w, r, err)
			return false
		}
		if refusal.Code != apicode.PossibleDuplicate.Name() {
			return true
		}
		for _, candidate := range refusal.Candidates {
			keys = append(keys, candidate.Key)
		}
	default:
		return true
	}
	viewer, err := s.callerViewer(r)
	if err != nil {
		s.writeHandlerError(w, r, err)
		return false
	}
	slices.Sort(keys)
	keys = slices.Compact(keys)
	var visible int
	if err := s.deps.Store.Pool.QueryRow(r.Context(), `select count(*) from issues i
		where i.key = any($1::text[]) and `+access.ProjectClause("i.project_key", "$2"),
		keys, access.VisibilityArgument(viewer)).Scan(&visible); err != nil {
		s.writeHandlerError(w, r, err)
		return false
	}
	if visible != len(keys) {
		s.writeHandlerError(w, r, pgx.ErrNoRows)
		return false
	}
	return true
}

const (
	hiddenIssueHolder = "an issue of another project"
	hiddenAncestor    = "an ancestor"
)

type keptIssueNames struct {
	within, name *regexp.Regexp
	hidden       string
}

func keptNamePattern(pattern string) *regexp.Regexp {
	return regexp.MustCompile(strings.NewReplacer("KEY", text.IssueKeyShape, "PROJECT", `[A-Z][A-Z0-9]{1,9}`).Replace(pattern))
}

var (
	keptIssueName   = keptNamePattern(`(KEY)`)
	keptParentCycle = keptIssueNames{keptNamePattern(`^would create a cycle: (.*)$`), keptNamePattern(` → (KEY)`), ""}
	keptP0Source    = keptIssueNames{keptNamePattern(` would take priority 0 from (KEY), and so would `), keptIssueName, hiddenAncestor}

	keptIssueNamesByCode = map[string][]keptIssueNames{
		apicode.ExternalProjectMismatch.Name(): {{
			keptNamePattern(`^(?s:.*) is already linked to (KEY of project PROJECT), so it cannot be imported into project PROJECT$`),
			keptNamePattern(`(KEY) of project PROJECT`), hiddenIssueHolder,
		}},
		apicode.ExternalLinkTaken.Name():    {{keptNamePattern(`^(?s:.*) is already linked from (KEY)$`), keptIssueName, hiddenIssueHolder}},
		apicode.AmbiguousIssueRef.Name():    {{keptNamePattern(`^(?s:.*) is linked to multiple Dispatch issues: (.*)$`), keptIssueName, hiddenIssueHolder}},
		apicode.ParentCycle.Name():          {keptParentCycle},
		apicode.ParentCycle.V1Name():        {keptParentCycle},
		apicode.OAuthScopeRequired.Name():   {keptP0Source},
		apicode.GoingPlanReviewInput.Name(): {keptP0Source},
		apicode.StatusWriteNotPermitted.Name(): {
			{keptNamePattern(`^(KEY) stays `), keptIssueName, hiddenIssueHolder},
			{keptNamePattern(` of (KEY\. The daemon must republish KEY)'s role holders `), keptIssueName, hiddenAncestor},
		},
	}
)

func projectKeptIssueKeys(ctx context.Context, q store.Queryer, status int, body []byte) ([]byte, bool, error) {
	route, mounted := mountedRoute(ctx)
	if !mounted || !viewerHidesRows(ctx) {
		return body, false, nil
	}
	projected, changed, err := projectKeptIssueMembers(ctx, q, route.Shape, status, body)
	if err != nil || status < http.StatusBadRequest {
		return projected, changed, err
	}
	reasoned, hidden, err := projectKeptReason(ctx, q, projected)
	return reasoned, changed || hidden, err
}

func projectKeptReason(ctx context.Context, q store.Queryer, body []byte) ([]byte, bool, error) {
	var refusal errorBody
	if json.Unmarshal(body, &refusal) != nil {
		return body, false, nil
	}
	type place struct {
		start, end  int
		key, hidden string
	}
	var places []place
	var keys []string
	for _, names := range keptIssueNamesByCode[refusal.Code] {
		within := names.within.FindStringSubmatchIndex(refusal.Error)
		if within == nil {
			continue
		}
		start, end := within[2], within[3]
		for _, at := range names.name.FindAllStringSubmatchIndex(refusal.Error[start:end], -1) {
			key := refusal.Error[start+at[2] : start+at[3]]
			places = append(places, place{start: start + at[0], end: start + at[1], key: key, hidden: names.hidden})
			keys = append(keys, key)
		}
	}
	if len(places) == 0 {
		return body, false, nil
	}
	hidden, err := hiddenIssueKeys(ctx, q, keys)
	if err != nil {
		slog.WarnContext(ctx, "dispatch: hide the unverified names of a kept refusal", "route", routeName(ctx), "error", err)
	}
	var reason strings.Builder
	written := 0
	for _, name := range places {
		if err == nil && !hidden[name.key] {
			continue
		}
		reason.WriteString(refusal.Error[written:name.start])
		reason.WriteString(name.hidden)
		written = name.end
	}
	start, end, found := topLevelMember(body, "error")
	if written == 0 || !found {
		return body, false, nil
	}
	reason.WriteString(refusal.Error[written:])
	encoded, err := json.Marshal(reason.String())
	if err != nil {
		return nil, false, err
	}
	return slices.Concat(body[:start], encoded, body[end:]), true, nil
}

func projectKeptIssueMembers(ctx context.Context, q store.Queryer, shape routeShape, status int, body []byte) ([]byte, bool, error) {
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
	array := func(object []byte, offset int, field, keyField string, visit func([]byte, int) error) error {
		start, end, found := topLevelMember(object, field)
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
				keyStart, keyEnd, found := topLevelMember(value, keyField)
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
		if start, end, found := topLevelMember(object, "components"); found {
			member(object[start:end], offset+start, "inherited_from")
		}
		for _, field := range []string{"blocked_by", "needs"} {
			if err := array(object, offset, field, "", nil); err != nil {
				return err
			}
		}
		if start, end, found := topLevelMember(object, "needs_change"); found {
			for _, field := range []string{"added", "removed"} {
				if err := array(object[start:end], offset+start, field, "", nil); err != nil {
					return err
				}
			}
		}
		return nil
	}
	issueMember := func(object []byte, offset int) error {
		if start, end, found := topLevelMember(object, "issue"); found {
			return issue(object[start:end], offset+start)
		}
		return nil
	}
	if root {
		if err := issue(body, 0); err != nil {
			return nil, false, err
		}
	}
	if statusChange {
		if err := issueMember(body, 0); err != nil {
			return nil, false, err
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
	hidden, err := hiddenIssueKeys(ctx, q, keys)
	if err != nil {
		slog.WarnContext(ctx, "dispatch: omit unverified issue details from a kept reply", "route", routeName(ctx), "error", err)
	} else if len(hidden) == 0 {
		return body, false, nil
	}
	hides := func(key string) bool { return err != nil || hidden[key] }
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
			if start, end, found := topLevelMember(body, "issues"); found {
				edits = append(edits, edit{start: start, end: end, replacement: issueText})
			}
		}
		if start, end, found := topLevelMember(body, "error"); found {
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
