package core

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"slices"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/prioritystore"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

const AdvancesIssueNotFoundText = "advances issue %s not found"

// PriorityRefusals are the refusals of an issue write whose words can name a strategic priority or the revision of an issue's priorities.
var PriorityRefusals = []apicode.Code{apicode.AdvancesInput, apicode.AdvancesRevision}

var unreadPriorities = map[string]json.RawMessage{"advances": json.RawMessage(`[]`), "advances_revision": json.RawMessage(`0`)}

func hidePriorities(kind string, payload map[string]json.RawMessage) (changed bool) {
	if !contracts.IsDispatchIssueEvent(kind) {
		return false
	}
	for member, none := range unreadPriorities {
		if held, named := payload[member]; named && !bytes.Equal(held, none) {
			payload[member], changed = none, true
		}
	}
	return changed
}

func AdvancesTerms(live string) string {
	return prioritystore.AdvancesTermsJoining(advancesWalk(""), live)
}

// AdvancesTermsSeen is AdvancesTerms for the viewer that viewerParam binds: an issue inherits nothing from or through an issue that
// the viewer may not read.
func AdvancesTermsSeen(live, viewerParam string) string {
	return prioritystore.AdvancesTermsJoining(
		advancesWalk(` and `+access.ProjectClause(access.KeyProjectSQL(`p.parent_key`), viewerParam)), live)
}

func advancesWalk(parentSeen string) string {
	return `advances_chain as (
		select s.key as start, s.key as issue_key, 0 as depth
		from subjects s
		union all
		select c.start, p.parent_key, c.depth + 1
		from advances_chain c join issues p on p.key = c.issue_key
		where p.parent_key is not null and c.depth < ` + ParentDepthCapSQL + parentSeen + `
	)`
}

type inheritedAdvances map[string][]string

func (seen inheritedAdvances) of(key string, advances []model.IssueAdvance) []model.IssueAdvance {
	return slices.DeleteFunc(slices.Clone(advances), func(entry model.IssueAdvance) bool {
		return entry.Inherited && !slices.Contains(seen[key], entry.ID)
	})
}

var seenInheritedAdvances = `with recursive subjects as (select unnest($1::text[]) as key),
	` + AdvancesTermsSeen(prioritystore.AdvancesLiveJoin, "$2") + `
	select issue_key, inherited from advances`

func readInheritedAdvances(ctx context.Context, q store.Queryer, keys []string) inheritedAdvances {
	viewer, _ := ViewerFrom(ctx)
	seen := inheritedAdvances{}
	rows, err := q.Query(ctx, seenInheritedAdvances, keys, access.VisibilityArgument(viewer))
	if err == nil {
		var key string
		var inherited []string
		_, err = pgx.ForEachRow(rows, []any{&key, &inherited}, func() error {
			seen[key] = inherited
			return nil
		})
	}
	if err != nil {
		slog.WarnContext(ctx, "dispatch: omit unverified inherited priorities from a write reply", "route", RouteName(ctx), "error", err)
		return nil
	}
	return seen
}

func inheritsAdvances(advances []model.IssueAdvance) bool {
	return slices.ContainsFunc(advances, func(entry model.IssueAdvance) bool { return entry.Inherited })
}

// WithholdHiddenAdvances takes out of a write's answer each strategic priority that an issue inherits only through an issue the
// request's viewer may not read.
func WithholdHiddenAdvances(ctx context.Context, q store.Queryer, issues ...*model.Issue) {
	if !ViewerHidesRows(ctx) {
		return
	}
	var keys []string
	for _, issue := range issues {
		if inheritsAdvances(issue.Advances) {
			keys = append(keys, issue.Key)
		}
	}
	if len(keys) == 0 {
		return
	}
	seen := readInheritedAdvances(ctx, q, keys)
	for _, issue := range issues {
		issue.Advances = seen.of(issue.Key, issue.Advances)
	}
}

func withoutKeptHiddenAdvances(ctx context.Context, q store.Queryer, status int, body []byte) ([]byte, error) {
	route, mounted := MountedRoute(ctx)
	if !mounted || !ViewerHidesRows(ctx) || !answersIssue(route.Shape) && !refusesOverIssues(route.Shape, status) {
		return body, nil
	}
	var keys []string
	if _, err := rewriteKeptAdvances(body, func(key string, advances []model.IssueAdvance) []model.IssueAdvance {
		keys = append(keys, key)
		return advances
	}); err != nil || len(keys) == 0 {
		return body, err
	}
	return rewriteKeptAdvances(body, readInheritedAdvances(ctx, q, keys).of)
}

func rewriteKeptAdvances(body []byte, rewrite func(key string, advances []model.IssueAdvance) []model.IssueAdvance) ([]byte, error) {
	return rewriteKeptIssues(body, func(stored []byte) ([]byte, error) {
		if !bytes.HasPrefix(bytes.TrimSpace(stored), []byte("{")) {
			return stored, nil
		}
		var issue struct {
			Key      string               `json:"key"`
			Advances []model.IssueAdvance `json:"advances"`
		}
		if err := json.Unmarshal(stored, &issue); err != nil {
			return nil, fmt.Errorf("decode the priorities of a kept issue answer: %w", err)
		}
		if !inheritsAdvances(issue.Advances) {
			return stored, nil
		}
		return replaceMember(stored, "advances", func([]byte) ([]byte, error) { return json.Marshal(rewrite(issue.Key, issue.Advances)) })
	})
}
