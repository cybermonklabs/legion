package api

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"slices"

	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

func visibleIssueKeyColumn(key, viewerParam string) string {
	return "case when not " + issueKeyHiddenSQL(key, viewerParam) + " then " + key + " end"
}

// Project relationships after either listing has selected its page, without changing its order or total.
func projectIssueSummaries(ctx context.Context, q store.Queryer, issues []displaymodel.IssueSummary) error {
	if !viewerHidesRows(ctx) {
		return nil
	}
	var keys []string
	for i := range issues {
		issue := &issues[i]
		if issue.Parent != nil {
			keys = append(keys, *issue.Parent)
		}
		if issue.PriorityFrom != nil {
			keys = append(keys, *issue.PriorityFrom)
		}
	}
	if len(keys) == 0 {
		return nil
	}
	hidden, err := hiddenIssueKeys(ctx, q, keys)
	if err != nil || len(hidden) == 0 {
		return err
	}
	for i := range issues {
		issue := &issues[i]
		if issue.Parent != nil && hidden[*issue.Parent] {
			issue.Parent = nil
		}
		if issue.PriorityFrom != nil && hidden[*issue.PriorityFrom] {
			issue.PriorityFrom = nil
		}
	}
	return nil
}

// Project the response, not the issue used to build a stored event or recovery point.
func projectWrittenIssue(ctx context.Context, q store.Queryer, issue *model.Issue) error {
	return projectIssueKeyFields(ctx, q, &issue.Parent, &issue.PriorityFrom)
}

func projectIssueKeyFields(ctx context.Context, q store.Queryer, fields ...**string) error {
	if !viewerHidesRows(ctx) {
		return nil
	}
	var keys []string
	for _, field := range fields {
		if *field != nil {
			keys = append(keys, **field)
		}
	}
	if len(keys) == 0 {
		return nil
	}
	hidden, err := hiddenIssueKeys(ctx, q, keys)
	if err != nil {
		return err
	}
	for _, field := range fields {
		if *field != nil && hidden[**field] {
			*field = nil
		}
	}
	return nil
}

// A replay keeps its original answer apart from these two issue addresses, which must still
// be visible to the current caller. Neither the kept bytes nor the recorded write changes.
func projectKeptIssueKeys(ctx context.Context, q store.Queryer, status int, body []byte) ([]byte, bool, error) {
	route, mounted := mountedRoute(ctx)
	if !mounted || !viewerHidesRows(ctx) {
		return body, false, nil
	}
	root, statusChange := keptIssueAnswerShapes(route.Shape, status)
	if !root && !statusChange {
		return body, false, nil
	}

	type address struct {
		start, end int
		key        string
	}
	var addresses []address
	var keys []string
	member := func(object []byte, offset int, field string) {
		start, end, found := topLevelMember(object, field)
		if !found || object[start] != '"' {
			return
		}
		var key string
		if json.Unmarshal(object[start:end], &key) == nil && key != "" {
			addresses = append(addresses, address{offset + start, offset + end, key})
			keys = append(keys, key)
		}
	}
	issue := func(object []byte, offset int) {
		member(object, offset, "parent")
		member(object, offset, "priority_from")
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
		if start, end, found := topLevelMember(body, "changed"); found {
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
	if len(keys) == 0 {
		return body, false, nil
	}
	hidden, err := hiddenIssueKeys(ctx, q, keys)
	if err != nil {
		return nil, false, err
	}
	if len(hidden) == 0 {
		return body, false, nil
	}
	slices.SortFunc(addresses, func(a, b address) int { return cmp.Compare(a.start, b.start) })
	projected := make([]byte, 0, len(body))
	offset := 0
	for _, address := range addresses {
		if hidden[address.key] {
			projected = append(projected, body[offset:address.start]...)
			projected = append(projected, "null"...)
			offset = address.end
		}
	}
	return append(projected, body[offset:]...), true, nil
}

func keptIssueAnswerShapes(shape routeShape, status int) (root, statusChange bool) {
	consider := func(body any) {
		switch body.(type) {
		case model.Issue, claimAnswer, issuePatchAnswer:
			root = true
		case statusChangeAnswer, statusChangeRefusal, statusChangeConflict:
			statusChange = true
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
	return root, statusChange
}
