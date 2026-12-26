package activityoverview

import (
	"context"
	"fmt"
	"maps"
	"slices"
	"strings"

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

const creditMovedGap = "A merge counts under the issue it belongs to now, even if it belonged to another issue when it merged."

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
				Title:      pullTitle(pull.Title),
				Href:       fmt.Sprintf("https://github.com/%s/pull/%d", pull.Repo, pull.Number),
				MergedAt:   at,
			})
			total++
		}
	}
	return byIssue, total, nil
}

func pullTitle(title string) *string {
	title = strings.TrimSpace(title)
	if title == "" {
		return nil
	}
	return &title
}

// Merged is the merge count of the period and one row for each issue that merged something,
// newest merge first within a row.
func (m *Merges) Merged(ctx context.Context, selection Selection) (int, []IssueRow, error) {
	byIssue, total, err := m.mergedRows(ctx, selection)
	if err != nil {
		return 0, nil, err
	}
	titles, err := m.Tables.issueTitles(ctx, slices.Collect(maps.Keys(byIssue)))
	if err != nil {
		return 0, nil, fmt.Errorf("read the titles of issues with merges: %w", err)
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
			Title:       titles[key],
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

func (t *Tables) issueTitles(ctx context.Context, keys []string) (map[string]*string, error) {
	titles := make(map[string]*string, len(keys))
	if len(keys) == 0 {
		return titles, nil
	}
	ctx, cancel := context.WithTimeout(ctx, passTimeout)
	defer cancel()
	rows, err := t.queryer().Query(ctx, `select key, title from issues where key = any($1)`, keys)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var key, title string
		if err := rows.Scan(&key, &title); err != nil {
			return nil, err
		}
		titles[key] = &title
	}
	return titles, rows.Err()
}
