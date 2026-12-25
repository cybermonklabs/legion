package main

import (
	"cmp"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"strconv"
	"strings"
	"time"
)

// githubPageLimit bounds a list walk, so a server that always claims a next page ends the read.
const githubPageLimit = 200

// githubResultLimit is GitHub's cap on a search and on a run list: a total at the cap means the
// list GitHub serves is not the whole list.
const githubResultLimit = 1000

// A listRead names one GitHub list: key is the envelope's list key, empty for a bare array; limit
// is the API's result cap, 0 for none.
type listRead struct {
	source, key string
	limit       int
	maxPages    int
}

// listPages is a list read as GitHub gave it. The rows stay raw, so a record holds what the read
// saw and the strict decode happens where the verdict is made, not before it is recorded.
type listPages struct {
	Source     string            `json:"source"`
	Key        string            `json:"key,omitempty"`
	Rows       []json.RawMessage `json:"rows"`
	Total      *int              `json:"total_count"`
	Incomplete *bool             `json:"incomplete_results,omitempty"`
	Pages      int               `json:"pages"`
	Limit      int               `json:"limit,omitempty"`
}

type listEnvelope struct {
	Total      *int  `json:"total_count,omitempty"`
	Incomplete *bool `json:"incomplete_results,omitempty"`
}

func (c *apiClient) readListPages(ctx context.Context, spec listRead, path string) (listPages, error) {
	return c.readListPagesUntil(ctx, spec, path, nil)
}

func (c *apiClient) readListPagesUntil(ctx context.Context, spec listRead, path string, stop func([]json.RawMessage) (bool, error)) (listPages, error) {
	out := listPages{Source: cmp.Or(spec.source, path), Key: spec.key, Rows: []json.RawMessage{}, Limit: spec.limit}
	maxPages := cmp.Or(spec.maxPages, githubPageLimit)
	first, err := c.newRequest(ctx, http.MethodGet, path, nil)
	if err != nil {
		return out, fmt.Errorf("GitHub %s: the list URL is invalid", out.Source)
	}
	query := first.URL.Query()
	query.Set("per_page", "100")
	if stop == nil {
		query.Set("page", "1")
	}
	first.URL.RawQuery = query.Encode()
	next := first.URL.String()
	seen := make(map[string]bool)
	for page := 1; ; page++ {
		if seen[next] {
			return out, fmt.Errorf("GitHub %s: the list repeats a next page link", out.Source)
		}
		seen[next] = true
		body, headers, err := c.request(ctx, http.MethodGet, next, nil)
		if err != nil {
			return out, err
		}
		rows, envelope, err := listPageRows(out.Source, spec.key, body)
		if err != nil {
			return out, err
		}
		if page == 1 {
			out.Total = envelope.Total
		} else if (out.Total == nil) != (envelope.Total == nil) || out.Total != nil && *out.Total != *envelope.Total {
			return out, fmt.Errorf("GitHub %s: total_count changed while the list was read", out.Source)
		}
		if out.Incomplete == nil || envelope.Incomplete != nil && *envelope.Incomplete {
			out.Incomplete = envelope.Incomplete
		}
		out.Rows = append(out.Rows, rows...)
		out.Pages = page
		if stop != nil {
			done, err := stop(rows)
			if err != nil || done {
				return out, err
			}
		}
		next, err = nextLink(strings.Join(headers.Values("Link"), ","), c.github)
		if err != nil || next == "" {
			return out, err
		}
		if len(rows) == 0 {
			return out, fmt.Errorf("GitHub %s: an empty page claims a next page", out.Source)
		}
		if page >= maxPages {
			return out, fmt.Errorf("GitHub %s: the list claims more than %d pages", out.Source, maxPages)
		}
	}
}

func listPageRows(source, key string, body []byte) ([]json.RawMessage, listEnvelope, error) {
	if key == "" {
		rows, g := decodeStrict[[]json.RawMessage](source, body, false)
		if len(g) > 0 {
			return nil, listEnvelope{}, fmt.Errorf("GitHub %s: %s %s", source, g[0].path, g[0].reason)
		}
		return rows, listEnvelope{}, nil
	}
	envelope, g := decodeStrict[listEnvelope](source, body, false)
	if len(g) > 0 {
		return nil, listEnvelope{}, fmt.Errorf("GitHub %s: %s %s", source, g[0].path, g[0].reason)
	}
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(body, &fields); err != nil || fields == nil {
		return nil, envelope, fmt.Errorf("GitHub %s: invalid page", source)
	}
	raw, listed := fields[key]
	if !listed {
		return nil, envelope, fmt.Errorf("GitHub %s: missing %s", source, key)
	}
	var rows []json.RawMessage
	if err := json.Unmarshal(raw, &rows); err != nil || rows == nil {
		return nil, envelope, fmt.Errorf("GitHub %s: invalid page", source)
	}
	return rows, envelope, nil
}

// complete reports the gaps between the rows read and the list GitHub says it holds. An enveloped
// list without total_count may be partial, and a short page counts as no list at all.
func (p listPages) complete() gaps {
	var g gaps
	if p.Limit > 0 && p.Total != nil && *p.Total >= p.Limit {
		g.at("total_count", "is %d, at GitHub's %d-result limit, so GitHub serves less than the whole list", *p.Total, p.Limit)
		return g.from(p.Source)
	}
	switch {
	case p.Key != "" && p.Total == nil:
		g.at("total_count", "is absent, so the list may be partial")
	case p.Total != nil && *p.Total != len(p.Rows):
		g.at("total_count", "says %d where the read enumerated %d", *p.Total, len(p.Rows))
	}
	if p.Incomplete != nil && *p.Incomplete {
		g.at("incomplete_results", "is true, so GitHub served part of the list")
	}
	if p.Rows == nil {
		g.at("", "enumerated nothing")
	}
	return g.from(p.Source)
}

// listRows decodes a recorded list strictly: the list must be whole and each row must hold its
// shape. Row shapes are open, so a field GitHub adds is not a gap, but their identity and time
// fields are required. A gap names the row by its place in the record.
func listRows[T any](p listPages, closed bool) ([]T, gaps) {
	g := p.complete()
	out := make([]T, 0, len(p.Rows))
	for i, raw := range p.Rows {
		row, rowGaps := decodeStrict[T](p.Source, raw, closed)
		g = append(g, rowGaps.under(fmt.Sprintf("rows[%d]", i))...)
		out = append(out, row)
	}
	return out, g
}

// listRowsBy reads a list whose rows carry an identity. A repeated identity is a gap scoped to it:
// a list that names one row twice counts it twice in any sum over the list.
func listRowsBy[T any, K comparable](p listPages, closed bool, key func(T) K) (map[K]T, gaps) {
	rows, g := listRows[T](p, closed)
	byKey, repeated := uniqueBy("rows", rows, key)
	return byKey, append(g, repeated.from(p.Source)...)
}

// listDecode decodes the rows of a list without the strict reading of their shape, for a call
// site whose row shape its own checker still owns.
func listDecode[T any](p listPages) ([]T, error) {
	if p.Incomplete != nil && *p.Incomplete {
		return nil, fmt.Errorf("%s: incomplete_results is true, so GitHub served part of the list", p.Source)
	}
	out := make([]T, 0, len(p.Rows))
	for _, raw := range p.Rows {
		var row T
		if err := json.Unmarshal(raw, &row); err != nil {
			return nil, fmt.Errorf("GitHub %s: invalid row", p.Source)
		}
		out = append(out, row)
	}
	return out, nil
}

func (c *apiClient) pages(ctx context.Context, path, key string, visit func(json.RawMessage) error) error {
	return c.pagesOf(ctx, listRead{source: path, key: key}, path, visit)
}

func (c *apiClient) pagesOf(ctx context.Context, spec listRead, path string, visit func(json.RawMessage) error) error {
	read, err := c.readListPages(ctx, spec, path)
	if err != nil {
		return err
	}
	if incomplete := read.complete(); len(incomplete) > 0 {
		return fmt.Errorf("%s: %s %s", incomplete[0].source, incomplete[0].path, incomplete[0].reason)
	}
	for _, row := range read.Rows {
		if err := visit(row); err != nil {
			return err
		}
	}
	return nil
}

func pageList[T any](ctx context.Context, c *apiClient, path, key string) ([]T, error) {
	return pageListOf[T](ctx, c, listRead{source: path, key: key}, path)
}

func pageListOf[T any](ctx context.Context, c *apiClient, spec listRead, path string) ([]T, error) {
	var list []T
	err := c.pagesOf(ctx, spec, path, func(raw json.RawMessage) error {
		var row T
		if err := json.Unmarshal(raw, &row); err != nil {
			return err
		}
		list = append(list, row)
		return nil
	})
	return list, err
}

// A runRow is a workflow run as a verdict reads it: its identity and its times are required, and a
// completed run must carry the conclusion and the time it completed.
type runRow struct {
	openObject
	ID          int64      `json:"id"`
	HeadSHA     string     `json:"head_sha"`
	HeadBranch  string     `json:"head_branch"`
	Event       string     `json:"event"`
	Status      string     `json:"status" enum:"queued|in_progress|completed|waiting|requested|pending"`
	Conclusion  string     `json:"conclusion,omitempty"`
	CreatedAt   time.Time  `json:"created_at"`
	UpdatedAt   time.Time  `json:"updated_at"`
	StartedAt   *time.Time `json:"run_started_at,omitempty"`
	CompletedAt *time.Time `json:"completed_at,omitempty"`
}

// settled reports the gaps that stop a run from standing as a judged run: a completed run with no
// conclusion or no completion time says nothing about what it found.
func (r runRow) settled() gaps {
	var g gaps
	key := strconv.FormatInt(r.ID, 10)
	if r.Status != "completed" {
		return g
	}
	if r.Conclusion == "" {
		g.item("conclusion", key, "is absent on a completed run")
	}
	if r.CompletedAt == nil || r.CompletedAt.IsZero() {
		g.item("completed_at", key, "is absent on a completed run")
	}
	return g
}

// A rulesetVersionRow is one version of a ruleset. The phase a verdict reads comes from the
// version's state, so the state and every field that decides a phase are required.
type rulesetVersionRow struct {
	openObject
	VersionID int64             `json:"version_id"`
	UpdatedAt time.Time         `json:"updated_at"`
	State     *rulesetStateRow  `json:"state"`
	Actor     *json.RawMessage  `json:"actor,omitempty"`
	Metadata  map[string]string `json:"metadata,omitempty"`
}

type rulesetStateRow struct {
	openObject
	Target      string            `json:"target"`
	Enforcement string            `json:"enforcement" enum:"active|evaluate|disabled"`
	Conditions  json.RawMessage   `json:"conditions"`
	Rules       []json.RawMessage `json:"rules"`
}

// phaseKnown reports the gaps that stop a version from deciding a phase.
func (v rulesetVersionRow) phaseKnown() gaps {
	var g gaps
	key := strconv.FormatInt(v.VersionID, 10)
	if v.State == nil {
		g.item("state", key, "is absent, so the version decides no phase")
		return g
	}
	if v.State.Rules == nil {
		g.item("state.rules", key, "is absent, so the version decides no phase")
	}
	if len(v.State.Conditions) == 0 {
		g.item("state.conditions", key, "is absent, so the version decides no phase")
	}
	return g
}
