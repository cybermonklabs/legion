package main

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"slices"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/commitid"
)

type writerPullEvent struct {
	ID        int64     `json:"id"`
	Event     string    `json:"event"`
	CreatedAt time.Time `json:"created_at"`
}

type writerPullHistory struct {
	Timeline  []writerPullEvent `json:"timeline"`
	Activity  []repoActivity    `json:"activity,omitempty"`
	ReadError string            `json:"read_error,omitempty"`
}

var errWriterTimelineUnread = errors.New("the close and reopen timeline was not read")

func (r *writerRecord) endpointPulls(yield func(writerPull, bool) bool) {
	for _, pull := range r.OpenPulls {
		if !yield(pull, false) {
			return
		}
	}
	for _, pull := range r.ClosedPulls {
		if !yield(pull, true) {
			return
		}
	}
}

func writerClosingEvent(event string) bool { return event == "closed" || event == "merged" }

func (p writerPull) openAt(end time.Time, closed bool, events []writerPullEvent) (bool, error) {
	if p.Number <= 0 || p.CreatedAt == nil || p.CreatedAt.IsZero() {
		return false, errors.New("its number or created_at was not read")
	}
	if !p.CreatedAt.Before(end) {
		return false, nil
	}
	if closed {
		if p.ClosedAt == nil || p.ClosedAt.Before(*p.CreatedAt) {
			return false, errors.New("its closed_at was not read or precedes created_at")
		}
		if p.ClosedAt.Before(end) {
			return false, nil
		}
	}
	if p.UpdatedAt == nil || p.UpdatedAt.Before(*p.CreatedAt) || closed && p.UpdatedAt.Before(*p.ClosedAt) {
		return false, errors.New("its updated_at was not read or disagrees with its dates")
	}
	if p.UpdatedAt.Before(end) {
		return !closed, nil
	}
	if events == nil {
		return false, errWriterTimelineUnread
	}
	ordered := slices.Clone(events)
	slices.SortFunc(ordered, func(a, b writerPullEvent) int {
		return cmp.Or(a.CreatedAt.Compare(b.CreatedAt), cmp.Compare(a.ID, b.ID))
	})
	seen := map[int64]bool{}
	open, atEnd := true, true
	var lastClose time.Time
	for _, event := range ordered {
		if event.ID <= 0 || seen[event.ID] || event.CreatedAt.Before(*p.CreatedAt) || event.CreatedAt.After(*p.UpdatedAt) {
			return false, errors.New("its close and reopen timeline has an unreadable or repeated event")
		}
		seen[event.ID] = true
		switch {
		case writerClosingEvent(event.Event) && (open || event.CreatedAt.Equal(lastClose)):
			open, lastClose = false, event.CreatedAt
		case event.Event == "reopened" && !open:
			open = true
		default:
			return false, errors.New("its close and reopen timeline does not form a sequence")
		}
		if event.CreatedAt.Before(end) {
			atEnd = open
		}
	}
	if open == closed || closed && !lastClose.Equal(*p.ClosedAt) {
		return false, errors.New("its close and reopen timeline disagrees with the current pull request")
	}
	return atEnd, nil
}

func (h writerPullHistory) headAt(p writerPull, end time.Time, closed bool) (string, error) {
	if h.ReadError != "" {
		return "", errors.New(h.ReadError)
	}
	open, err := p.openAt(end, closed, h.Timeline)
	if err != nil || !open {
		return "", err
	}
	if p.Head.SHA == "" {
		return "", errors.New("its current head was not read")
	}
	if p.UpdatedAt.Before(end) {
		return p.Head.SHA, nil
	}
	return p.headFromActivity(end, closed, h.Activity)
}

func (p writerPull) headFromActivity(end time.Time, closed bool, activity []repoActivity) (string, error) {
	ref := "refs/heads/" + p.Head.Ref
	current := p.Head.SHA
	seen := map[int64]bool{}
	var newer time.Time
	for _, change := range activity {
		if change.ID <= 0 || seen[change.ID] || change.Ref != ref || change.Timestamp.IsZero() || !newer.IsZero() && change.Timestamp.After(newer) {
			return "", errors.New("its head ref activity is unreadable or out of order")
		}
		seen[change.ID], newer = true, change.Timestamp
		if closed && change.Timestamp.After(*p.ClosedAt) {
			continue
		}
		if change.After != current || !commitid.Valid(change.Before) || !commitid.Valid(change.After) {
			return "", errors.New("its head ref activity does not link its current head to that time")
		}
		if change.Timestamp.Before(end) && !commitid.Zero(current) {
			return current, nil
		}
		current = change.Before
	}
	return "", errors.New("its head ref activity does not establish a head at that time")
}

func (c *apiClient) writerPullTimeline(ctx context.Context, repo string, number int) ([]writerPullEvent, error) {
	path := fmt.Sprintf("/repos/%s/issues/%d/timeline", repo, number)
	events := []writerPullEvent{}
	err := c.pages(ctx, path, "", func(raw json.RawMessage) error {
		var kind struct {
			Event string `json:"event"`
		}
		if err := json.Unmarshal(raw, &kind); err != nil || kind.Event == "" {
			return fmt.Errorf("GitHub %s: an unreadable event", path)
		}
		if !writerClosingEvent(kind.Event) && kind.Event != "reopened" {
			return nil
		}
		event, g := decodeStrict[writerPullEvent](path, raw, false)
		if len(g) > 0 {
			return fmt.Errorf("GitHub %s: %s %s", path, g[0].path, g[0].reason)
		}
		events = append(events, event)
		return nil
	})
	return events, err
}

func (c *apiClient) writerHeadActivity(ctx context.Context, p writerPull, end time.Time) ([]repoActivity, error) {
	if p.Head.Ref == "" || p.Head.Repo == nil || !repoName.MatchString(p.Head.Repo.FullName) {
		return nil, errors.New("its head repository or branch was not read")
	}
	query := url.Values{"ref": {"refs/heads/" + p.Head.Ref}}
	path := "/repos/" + p.Head.Repo.FullName + "/activity?" + query.Encode()
	list, err := c.readListPages(ctx, listRead{stopAfterPage: func(page []json.RawMessage) bool {
		if len(page) == 0 {
			return false
		}
		var last repoActivity
		return json.Unmarshal(page[len(page)-1], &last) == nil && !last.Timestamp.IsZero() && last.Timestamp.Before(end)
	}}, path)
	if err != nil {
		return nil, err
	}
	activity, g := listRows[repoActivity](list, false)
	if len(g) > 0 {
		return nil, fmt.Errorf("GitHub %s: %s %s", path, g[0].path, g[0].reason)
	}
	return activity, nil
}

func (c *apiClient) collectWriterPullHeads(ctx context.Context, r *writerRecord) []string {
	r.PullHistory = map[int]writerPullHistory{}
	var heads []string
	for pull, closed := range r.endpointPulls {
		var h writerPullHistory
		open, err := pull.openAt(r.Until, closed, nil)
		if errors.Is(err, errWriterTimelineUnread) {
			h.Timeline, err = c.writerPullTimeline(ctx, r.Repo, pull.Number)
			if err == nil {
				open, err = pull.openAt(r.Until, closed, h.Timeline)
			}
			if err == nil && open {
				h.Activity, err = c.writerHeadActivity(ctx, pull, r.Until)
			}
			if err != nil {
				h.ReadError = err.Error()
			}
			r.PullHistory[pull.Number] = h
		}
		if head, err := h.headAt(pull, r.Until, closed); err == nil && head != "" {
			heads = append(heads, head)
		}
	}
	return heads
}
