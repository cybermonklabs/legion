package api

import (
	"context"
	"encoding/json"
	"regexp"
	"slices"
	"strings"

	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/goingplan"
	"github.com/sjawhar/envoy/internal/dispatch/text"
)

const (
	goingRowRefusedWords   = "Dispatch refused this change."
	goingRowUnwrittenWords = "Dispatch failed while it wrote this change, and did not make it."
)

var (
	goingWordsKey     = regexp.MustCompile(text.IssueKeyShape)
	goingWordsProject = regexp.MustCompile(`\b[A-Z][A-Z0-9]{1,9}\b`)
)

func (b *planBackend) readableReply(ctx context.Context, reply, words string) (string, error) {
	typed := strings.ToUpper(words)
	typedIssues, typedProjects := goingWordsKey.FindAllString(typed, -1), goingWordsProject.FindAllString(typed, -1)
	issues := slices.DeleteFunc(goingWordsKey.FindAllString(reply, -1), func(key string) bool { return slices.Contains(typedIssues, key) })
	projects := slices.DeleteFunc(goingWordsProject.FindAllString(goingWordsKey.ReplaceAllString(reply, " "), -1),
		func(key string) bool { return slices.Contains(typedProjects, key) })
	titles, err := b.visibleTitles(ctx, issues)
	if err != nil {
		return "", err
	}
	for _, key := range issues {
		if _, visible := titles[key]; !visible {
			return "", nil
		}
	}
	if len(projects) == 0 {
		return reply, nil
	}
	var hidden bool
	if err := b.q.QueryRow(ctx, `select exists (select from projects p where p.key = any($1::text[]) and not `+
		access.ProjectClause("p.key", "$2")+`)`, projects, b.visibility).Scan(&hidden); err != nil || hidden {
		return "", err
	}
	return reply, nil
}

func (b *planBackend) tell(ctx context.Context, plan *goingplan.Plan) error {
	landings, err := goingplan.Landings(ctx, b.q, plan.Run)
	if err != nil {
		return err
	}
	var keys []string
	name := func(value any) {
		if key, ok := value.(string); ok && text.IsIssueKey(key) {
			keys = append(keys, key)
		}
	}
	for _, row := range plan.Rows {
		name(row.Issue)
		for _, written := range []json.RawMessage{row.Arguments, row.Before, row.After} {
			var fields map[string]any
			if json.Unmarshal(written, &fields) != nil {
				continue
			}
			for _, field := range []string{"parent", "before", "after", "blocked_by"} {
				name(fields[field])
				if several, ok := fields[field].([]any); ok {
					for _, one := range several {
						name(one)
					}
				}
			}
		}
	}
	reasons := make(map[int]string)
	for _, landing := range landings {
		if landing.Plan != plan.Number {
			continue
		}
		if landing.Effect != nil {
			name(landing.Effect.Item)
			continue
		}
		var told struct{ Message string }
		if json.Unmarshal(landing.Answer.Body, &told) != nil || told.Message == "" {
			told.Message = goingRowRefusedWords
		}
		reasons[landing.Row] = told.Message
		for _, key := range goingWordsKey.FindAllString(told.Message, -1) {
			name(key)
		}
	}
	plan.Titles, err = b.visibleTitles(ctx, keys)
	if err != nil {
		return err
	}
	for i := range plan.Rows {
		if reason, refused := reasons[plan.Rows[i].Number]; refused && plan.Rows[i].State != "done" {
			plan.Rows[i].Reason = reason
			for _, key := range goingWordsKey.FindAllString(reason, -1) {
				if _, visible := plan.Titles[key]; !visible {
					plan.Rows[i].Reason = goingRowRefusedWords
				}
			}
		}
	}
	for _, landing := range landings {
		if landing.Plan != plan.Number || landing.Effect == nil || landing.Effect.Kind != "create" || landing.Row >= len(plan.Rows) {
			continue
		}
		if _, visible := plan.Titles[landing.Effect.Item]; visible {
			plan.Rows[landing.Row].Created = landing.Effect.Item
		}
	}
	return nil
}

func (b *planBackend) visibleTitles(ctx context.Context, keys []string) (map[string]string, error) {
	if len(keys) == 0 {
		return nil, nil
	}
	rows, err := b.q.Query(ctx, `select i.key, i.title from issues i where i.key = any($1::text[]) and `+
		access.IssueProjectClause("i.key", "$2"), keys, b.visibility)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	titles := make(map[string]string, len(keys))
	for rows.Next() {
		var key, title string
		if err := rows.Scan(&key, &title); err != nil {
			return nil, err
		}
		titles[key] = title
	}
	return titles, rows.Err()
}
