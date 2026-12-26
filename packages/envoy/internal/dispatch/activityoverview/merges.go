package activityoverview

import (
	"context"
	"fmt"

	"github.com/sjawhar/envoy/internal/dispatch/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// MergeSource is the owner's read of the merged pull requests of one issue. It is
// delivery.(*Attributor).MergeOfIssue in the server, and a stub in a test: this module reads
// delivery's rows through delivery's own API and never queries its tables.
type MergeSource interface {
	MergeOfIssue(ctx context.Context, q store.Queryer, issueKey string, answers delivery.HeadAnswers) ([]delivery.MergedPullRequest, error)
}

// Merges answers the merged pull requests of a selection from Dispatch's own rows. It needs no
// event store: Dispatch records the pull requests it attributes to its issues itself.
//
// Its reads run on the answer's own snapshot, not on a connection of their own. A request holds
// one connection of the pool, and the pool refuses a second one under the same caller because a
// second would deadlock it: taking one here answered every /overview request 200 with both pull
// request figures Unknown, carrying the refusal's words. Reading on the snapshot also makes the
// merges part of the one coherent read, so they are as of its start rather than of their own
// moment.
type Merges struct {
	Pool   *store.Pool
	Source MergeSource
	Tables *Tables
}

// creditMovedGap is the one gap this figure states. delivery.MergedPullRequest carries the
// attribution the row holds now, and pull_request_heads.issue_key is the issue the pull request
// is attributed to today, not the one it was credited to when it merged.
//
// The credit at merge is carried by the attribution events, issue.pull_request_attribution_changed
// (delivery.AttributionEventType), which delivery appends on each issue of a move. Those are rows
// of Dispatch's event log, not of delivery, and no read of them is exported. The one table that
// names moves, pull_request_attribution_moves, is not a history and cannot stand in: its key is
// one row per pull request, a second move before its events replaces the row's to_key rather than
// adding to it, and no writer fills it yet - a reader built on it would answer "no move recorded"
// for every pull request, which reads as a credit that never moved.
const creditMovedGap = "A merge is counted under the issue it is attributed to now, not the issue it was " +
	"credited to when it merged: the credit at merge is carried by the attribution events " +
	"(issue.pull_request_attribution_changed) and no read of them is exported, so a merge whose credit moved " +
	"since it merged is under its new issue here."

// mergedRows are the merges of the selection's issues in (checkpoint, cut], newest merge first,
// with the issue each is attributed to. The merge time is the row's own merged_at, which is when
// GitHub says it merged; it is never an edit time, and delivery's NewestMergeFirst orders by it
// for the same reason, because an edit of an older pull request would otherwise sort past a
// later merge.
func (m *Merges) mergedRows(ctx context.Context, selection Selection) (map[string][]MergedPull, int, error) {
	keys, err := m.Tables.issueKeys(ctx, selection)
	if err != nil {
		return nil, 0, err
	}
	byIssue := make(map[string][]MergedPull, len(keys))
	total := 0
	for _, key := range keys {
		merged, err := m.Source.MergeOfIssue(ctx, m.Tables.queryer(), key, delivery.HeadAnswers{})
		if err != nil {
			return nil, 0, fmt.Errorf("read the merges of %s: %w", key, err)
		}
		for _, pull := range merged {
			// A row whose merge time no write has carried yet cannot be placed in the period, so
			// it is left out rather than counted at either edge.
			if pull.MergedAt == nil {
				continue
			}
			at := pull.MergedAt.UTC()
			if !at.After(selection.Checkpoint) || at.After(selection.To) {
				continue
			}
			byIssue[key] = append(byIssue[key], MergedPull{
				Repository: pull.Repo,
				Number:     pull.Number,
				Href:       fmt.Sprintf("https://github.com/%s/pull/%d", pull.Repo, pull.Number),
				MergedAt:   at,
			})
			total++
		}
	}
	return byIssue, total, nil
}

// Merged is the merge count of the period and one row for each issue that merged something,
// newest merge first within a row.
func (m *Merges) Merged(ctx context.Context, selection Selection) (int, []IssueRow, error) {
	byIssue, total, err := m.mergedRows(ctx, selection)
	if err != nil {
		return 0, nil, err
	}
	rows := make([]IssueRow, 0, len(byIssue))
	for key, pulls := range byIssue {
		merges := len(pulls)
		newest := pulls[0].MergedAt
		for _, pull := range pulls {
			if pull.MergedAt.After(newest) {
				newest = pull.MergedAt
			}
		}
		rows = append(rows, IssueRow{
			Key:         key,
			Href:        issueHref(key),
			Merges:      &merges,
			NewestMerge: &newest,
			Pulls:       pulls,
		})
	}
	sortRowsByNewestMerge(rows)
	return total, rows, nil
}

// issueHref is one issue's page on this Dispatch.
func issueHref(key string) string { return "/issues/" + key }

// sortRowsByNewestMerge puts the newest merge first, then the most merges, then the key, so the
// order does not depend on the map's.
func sortRowsByNewestMerge(rows []IssueRow) {
	for i := 1; i < len(rows); i++ {
		for j := i; j > 0 && rowBefore(rows[j], rows[j-1]); j-- {
			rows[j], rows[j-1] = rows[j-1], rows[j]
		}
	}
}

func rowBefore(a, b IssueRow) bool {
	switch {
	case a.NewestMerge != nil && b.NewestMerge != nil && !a.NewestMerge.Equal(*b.NewestMerge):
		return a.NewestMerge.After(*b.NewestMerge)
	case a.Merges != nil && b.Merges != nil && *a.Merges != *b.Merges:
		return *a.Merges > *b.Merges
	default:
		return a.Key < b.Key
	}
}

// issueKeys are the issues of the selection, from this module's own rows.
func (t *Tables) issueKeys(ctx context.Context, selection Selection) ([]string, error) {
	ctx, cancel := context.WithTimeout(ctx, passTimeout)
	defer cancel()
	all, sees := selection.sees()
	rows, err := t.queryer().Query(ctx, `select issue_key from activity_overview_issue
		where project_key = $1 and filed_at < $2
			-- the caller's access, inside the selection: these keys name issues
			and ($3::boolean or project_key = any($4::text[]))
		order by issue_key`, selection.Project, selection.To, all, sees)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var keys []string
	for rows.Next() {
		var key string
		if err := rows.Scan(&key); err != nil {
			return nil, err
		}
		keys = append(keys, key)
	}
	return keys, rows.Err()
}

// MergedGap is the limit of this source, which the merge figure states: the credit at merge is
// not read here, so the figure is partial rather than silent about it.
func (m *Merges) MergedGap() string { return creditMovedGap }
