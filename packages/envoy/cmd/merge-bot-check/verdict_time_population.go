package main

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"os"
	"slices"
	"strconv"
	"strings"
	"time"
)

type verdictManifestEvent struct {
	Source   string    `json:"source"`
	Kind     string    `json:"kind"`
	SourceID string    `json:"source_id"`
	Number   int       `json:"number"`
	Head     string    `json:"head"`
	At       time.Time `json:"at"`
}

type verdictSourceManifest struct {
	Repo   string                 `json:"repo"`
	Day    string                 `json:"day"`
	Events []verdictManifestEvent `json:"events"`
}

func readVerdictSourceManifest(path, repo, day string) ([]verdictManifestEvent, string, error) {
	if path == "" {
		return nil, "", errors.New("an independent source manifest is required for a live verdict; use --source-manifest")
	}
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, "", fmt.Errorf("read independent source manifest: %w", err)
	}
	var manifest verdictSourceManifest
	if err := json.Unmarshal(data, &manifest); err != nil {
		return nil, "", fmt.Errorf("decode independent source manifest: %w", err)
	}
	if !strings.EqualFold(manifest.Repo, repo) || manifest.Day != day {
		return nil, "", fmt.Errorf("independent source manifest is for repository %q on %q, want %s on %q", manifest.Repo, manifest.Day, repo, day)
	}
	if len(manifest.Events) == 0 {
		return nil, "", errors.New("independent source manifest holds no events")
	}
	return manifest.Events, fmt.Sprintf("%x", sha256.Sum256(data)), nil
}

func (r *verdictTimeRecord) checkManifest(events []sourceEvent, day, end time.Time, out *result) {
	if r.SourceManifest == nil {
		return
	}
	if len(r.SourceManifest) == 0 {
		out.unread("source manifest holds no events")
		return
	}
	type key struct {
		source, kind, id, head string
		number                 int
		at                     int64
	}
	observed := make(map[key]int, len(events))
	for _, e := range events {
		observed[key{e.source, e.kind, e.sourceID, e.head, e.number, e.at.UnixNano()}]++
	}
	unmatched := len(events)
	for _, e := range r.SourceManifest {
		mainPush := e.Source == "github" && e.Kind == "main_push"
		if (mainPush && e.Number != 0 || !mainPush && e.Number <= 0) ||
			(e.Source != "github" && e.Source != "dispatch") || e.Kind == "" || e.Head == "" || !within(e.At, day, end) {
			out.unread("source manifest contains an incomplete or out-of-day event for #%d", e.Number)
			continue
		}
		k := key{e.Source, e.Kind, e.SourceID, e.Head, e.Number, e.At.UnixNano()}
		if observed[k] == 0 {
			out.fail("source manifest %s %s of #%d at %s is missing from the timing inputs", e.Source, e.Kind, e.Number, e.At.Format(time.RFC3339Nano))
			continue
		}
		observed[k]--
		unmatched--
	}
	if unmatched == 0 {
		return
	}
	for _, e := range events {
		k := key{e.source, e.kind, e.sourceID, e.head, e.number, e.at.UnixNano()}
		if observed[k] > 0 {
			out.unread("independent source manifest is missing %s", e)
			break
		}
	}
}

func (c *apiClient) intervalPullNumbers(ctx context.Context, repo string, day, end time.Time) ([]int, error) {
	seen := map[int]bool{}
	var numbers []int
	newer := errors.New("listing reached pull requests created after the interval")
	var previous time.Time
	path := "/repos/" + repo + "/pulls?state=all&sort=created&direction=asc"
	err := c.pages(ctx, path, "", func(raw json.RawMessage) error {
		var p struct {
			Number    int        `json:"number"`
			State     string     `json:"state"`
			CreatedAt time.Time  `json:"created_at"`
			ClosedAt  *time.Time `json:"closed_at"`
		}
		if json.Unmarshal(raw, &p) != nil || p.Number <= 0 || p.CreatedAt.IsZero() ||
			(p.State != "open" && p.State != "closed") || (p.State == "closed") != (p.ClosedAt != nil) {
			return fmt.Errorf("GitHub %s: an incomplete pull request listing entry", path)
		}
		if p.CreatedAt.Before(previous) {
			return fmt.Errorf("GitHub %s: pull requests are not ordered by creation time", path)
		}
		if !p.CreatedAt.Before(end) {
			return newer
		}
		previous = p.CreatedAt
		if seen[p.Number] {
			return fmt.Errorf("GitHub %s: pull request #%d repeated while paging", path, p.Number)
		}
		seen[p.Number] = true
		if p.ClosedAt == nil || !p.ClosedAt.Before(day) {
			numbers = append(numbers, p.Number)
		}
		return nil
	})
	if err != nil && !errors.Is(err, newer) {
		return nil, err
	}
	slices.Sort(numbers)
	return numbers, nil
}

func (c *apiClient) verdictIssuePulls(ctx context.Context, issue string) ([]issuePull, error) {
	const limit = 200
	path := "issues/" + url.PathEscape(issue) + "/pull-requests"
	pulls := []issuePull{}
	seen := map[string]bool{}
	total := -1
	var revision string
	for offset := 0; ; {
		var page struct {
			Items                []issuePull `json:"items"`
			Revision             string      `json:"revision"`
			Total, Limit, Offset *int
		}
		q := url.Values{"limit": {strconv.Itoa(limit)}, "offset": {strconv.Itoa(offset)}}
		if err := c.dispatchRead(ctx, path, q, &page); err != nil {
			return nil, err
		}
		if page.Total == nil || *page.Total < 0 || page.Offset == nil || *page.Offset != offset || page.Limit == nil || *page.Limit != limit ||
			page.Items == nil || len(page.Items) != min(limit, *page.Total-offset) || total >= 0 && *page.Total != total {
			//nolint:staticcheck // Dispatch is the service's proper name.
			return nil, fmt.Errorf("Dispatch %s: incomplete or moving association list at offset %d", path, offset)
		}
		if strings.TrimSpace(page.Revision) == "" || revision != "" && page.Revision != revision {
			return nil, fmt.Errorf("missing or changed list revision in Dispatch %s at offset %d", path, offset)
		}
		revision = page.Revision
		total = *page.Total
		for _, p := range page.Items {
			key := strings.ToLower(p.Repo) + "#" + strconv.Itoa(p.Number)
			if p.Repo == "" || p.Number <= 0 || seen[key] {
				//nolint:staticcheck // Dispatch is the service's proper name.
				return nil, fmt.Errorf("Dispatch %s: incomplete or repeated pull request %s", path, key)
			}
			seen[key] = true
			pulls = append(pulls, p)
		}
		offset += len(page.Items)
		if offset >= total {
			return pulls, nil
		}
	}
}

func (r *verdictTimeRecord) associationMoves() []dispatchEvent {
	var moves []dispatchEvent
	for _, e := range r.Events {
		if e.Type == attributionEvent && strings.EqualFold(e.Payload.Repo, r.Repo) {
			moves = append(moves, e)
		}
	}
	slices.SortFunc(moves, func(a, b dispatchEvent) int {
		if at := b.CreatedAt.Compare(a.CreatedAt); at != 0 {
			return at
		}
		switch {
		case a.ID < b.ID:
			return 1
		case a.ID > b.ID:
			return -1
		default:
			return 0
		}
	})
	return slices.CompactFunc(moves, func(a, b dispatchEvent) bool {
		return a.IssueKey != nil && b.IssueKey != nil && !strings.EqualFold(*a.IssueKey, *b.IssueKey) &&
			a.CreatedAt.Equal(b.CreatedAt) && a.Payload.Number == b.Payload.Number &&
			bytes.Equal(a.Payload.From, b.Payload.From) && bytes.Equal(a.Payload.To, b.Payload.To)
	})
}

func (r *verdictTimeRecord) issuesAt(moves []dispatchEvent, at time.Time, issues []string) ([]int, bool) {
	if r.IssueAssociations == nil {
		var numbers []int
		for _, issue := range issues {
			if p := r.IssuePulls[issue]; p != nil && strings.EqualFold(p.Repo, r.Repo) {
				numbers = append(numbers, p.Number)
			}
		}
		return numbers, true
	}
	var numbers []int
	for _, issue := range issues {
		pulls, read := r.IssueAssociations[issue]
		if !read || pulls == nil {
			return nil, false
		}
		associated := map[int]bool{}
		for _, p := range pulls {
			if strings.EqualFold(p.Repo, r.Repo) {
				associated[p.Number] = true
			}
		}
		for _, e := range moves {
			if !e.CreatedAt.After(at) || e.Type != attributionEvent || !strings.EqualFold(e.Payload.Repo, r.Repo) {
				continue
			}
			if len(e.Payload.From) == 0 || len(e.Payload.To) == 0 || e.Payload.Number <= 0 {
				return nil, false
			}
			var from, to string
			if json.Unmarshal(e.Payload.From, &from) != nil || json.Unmarshal(e.Payload.To, &to) != nil {
				return nil, false
			}
			was, now := strings.EqualFold(from, issue), strings.EqualFold(to, issue)
			if was == now {
				continue
			}
			if associated[e.Payload.Number] != now {
				return nil, false
			}
			associated[e.Payload.Number] = was
		}
		for number, yes := range associated {
			if yes {
				numbers = append(numbers, number)
			}
		}
	}
	return numbers, true
}
