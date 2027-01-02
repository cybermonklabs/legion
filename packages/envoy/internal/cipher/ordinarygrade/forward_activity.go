package ordinarygrade

import (
	"encoding/json"
	"math"
	"net/url"
	"regexp"
	"slices"
	"strings"
	"time"
)

var forwardActivityID = regexp.MustCompile(`^[A-Za-z0-9_.:-]{1,128}$`)

type forwardActivityRow struct {
	ID           json.RawMessage `json:"id"`
	RepositoryID json.RawMessage `json:"repository_id,omitempty"`
	Ref          string          `json:"ref"`
	Before       string          `json:"before"`
	After        string          `json:"after"`
	Type         string          `json:"activity_type"`
	Timestamp    string          `json:"timestamp"`
}

func validForwardActivityID(id string) bool { return forwardActivityID.MatchString(id) }

func validForwardPush(push ForwardPush) bool {
	switch push.Type {
	case "push", "force_push", "pr_merge", "merge_queue_merge", "branch_creation", "branch_deletion":
	default:
		return false
	}
	return validForwardActivityID(push.ID) && forwardTime(push.At) && forwardSHA.MatchString(push.Before) &&
		forwardSHA.MatchString(push.After) && (push.Before == forwardZero) == (push.Type == "branch_creation") &&
		(push.After == forwardZero) == (push.Type == "branch_deletion")
}

func (f *Forward) activityQuery(cursor string) url.Values {
	query := url.Values{"ref": {f.scope.Ref}, "per_page": {"100"}}
	if cursor != "" {
		query.Set("after", cursor)
	}
	return query
}

func (f *Forward) activityTarget(cursor string) string {
	target := "/activity?ref=" + f.scope.Ref + "&per_page=100"
	if cursor != "" {
		target += "&after=" + url.QueryEscape(cursor)
	}
	return target
}

func (f *Forward) activityRoute(s *forwardState, query url.Values) ForwardPermit {
	var cursor string
	switch {
	case s.Pages == 0 || (s.LiveRefSHA != "" && !s.ActivityClosed):
	case !s.Covered && s.Next != "" && s.Pages < forwardMaxPages:
		cursor = s.Next
	default:
		return ForwardPermit{}
	}
	if !equalForwardQuery(query, f.activityQuery(cursor)) {
		return ForwardPermit{}
	}
	return ForwardPermit{kind: forwardActivity, target: f.activityTarget(cursor)}
}

func (f *Forward) activityPage(response ForwardResponse) ([]ForwardPush, []forwardActivityRow, string, bool) {
	var rows []forwardActivityRow
	if !decodeForwardJSON(response.Body, &rows, false) || len(rows) == 0 || len(rows) > forwardPageSize {
		return nil, nil, "", false
	}
	pushes := make([]ForwardPush, 0, len(rows))
	for _, row := range rows {
		var id string
		if json.Unmarshal(row.ID, &id) != nil {
			if forwardID(string(row.ID)) == 0 {
				return nil, nil, "", false
			}
			id = string(row.ID)
		}
		push := ForwardPush{ID: id, Before: row.Before, After: row.After, Type: row.Type, At: readForwardTime(row.Timestamp)}
		if row.Ref != f.scope.Ref || (row.RepositoryID != nil && forwardID(string(row.RepositoryID)) != f.scope.RepositoryID) ||
			!validForwardPush(push) || push.At.After(f.scope.Cutoff) {
			return nil, nil, "", false
		}
		pushes = append(pushes, push)
	}
	link, ok := nextForwardLink(response.Header)
	if !ok || link == "" {
		return pushes, rows, "", ok
	}
	query, ok := f.linkQuery(link, "/activity")
	cursor := query.Get("after")
	return pushes, rows, cursor, ok && cursor != "" && len(f.activityTarget(cursor)) <= 4096 &&
		equalForwardQuery(query, f.activityQuery(cursor))
}

func (f *Forward) observeActivity(s *forwardState, response ForwardResponse, safe *ForwardResponse) (string, bool) {
	pushes, rows, cursor, ok := f.activityPage(response)
	if !ok || !f.advanceActivity(s, pushes, cursor) {
		return "", false
	}
	if i := slices.IndexFunc(pushes, func(push ForwardPush) bool { return push.At.Before(f.scope.Boundary.At) }); i >= 0 {
		rows, cursor = rows[:i], ""
	}
	var err error
	safe.Body, err = json.Marshal(rows)
	if err != nil {
		return "", false
	}
	if cursor != "" {
		return forwardNextLink(f.root + f.activityTarget(cursor)), true
	}
	return "", true
}

func (f *Forward) advanceActivity(s *forwardState, rows []ForwardPush, cursor string) bool {
	if s.LiveRefSHA != "" {
		if !slices.EqualFunc(rows, s.Activity[:s.FirstRows], sameForwardPush) || (cursor != "") != s.FirstHasNext {
			return false
		}
		s.ActivityClosed = true
		return true
	}
	if s.Pages == 0 {
		s.FirstRows, s.FirstHasNext = len(rows), cursor != ""
	}
	if cursor != "" && slices.Contains(s.Cursors, cursor) || !distinctOrderedForwardRows(slices.Concat(s.Activity, rows), f.scope.Cutoff) {
		return false
	}
	s.Activity = append(s.Activity, rows...)
	s.Pages++
	s.Next = cursor
	if cursor != "" {
		s.Cursors = append(s.Cursors, cursor)
	}
	last := f.scope.Cutoff
	if len(s.Activity) > 0 {
		last = s.Activity[len(s.Activity)-1].At
	}
	if cursor != "" && !last.Before(f.scope.Boundary.At) {
		return s.Pages < forwardMaxPages
	}
	boundary := slices.IndexFunc(s.Activity, func(push ForwardPush) bool { return sameForwardPush(push, f.scope.Boundary) })
	if boundary < 0 || !chainedForwardRows(s.Activity[:boundary+1]) || !orderedForwardTimes(s.Activity, f.scope.Boundary.At) {
		return false
	}
	s.Covered = true
	return true
}

// distinctOrderedForwardRows reports whether rows, a ref's activity newest first, name no activity
// ID twice and hold no row newer than the row above it, nor a first row newer than newest.
func distinctOrderedForwardRows(rows []ForwardPush, newest time.Time) bool {
	seen := make(map[string]bool, len(rows))
	for _, row := range rows {
		if seen[row.ID] || row.At.After(newest) {
			return false
		}
		seen[row.ID], newest = true, row.At
	}
	return true
}

// chainedForwardRows reports whether rows, a ref's activity newest first, are one history of the
// ref: each row's before is the after of the row below it.
func chainedForwardRows(rows []ForwardPush) bool {
	for i := 1; i < len(rows); i++ {
		if rows[i-1].Before != rows[i].After {
			return false
		}
	}
	return true
}

func sameForwardPush(a, b ForwardPush) bool {
	return a.ID == b.ID && a.Before == b.Before && a.After == b.After && a.Type == b.Type && a.At.Equal(b.At)
}

// orderedForwardTimes reports whether the rows of each timestamp of rows, a ref's activity newest
// first, down to the oldest timestamp not before floor, chain, are at most 32, and allow no other
// order (uniqueForwardTrail): GitHub gives no order within a timestamp, so the rows must be the only
// order in which those transitions can follow each other.
func orderedForwardTimes(rows []ForwardPush, floor time.Time) bool {
	for start := 0; start < len(rows) && !rows[start].At.Before(floor); {
		end := start + 1
		for end < len(rows) && rows[start].At.Equal(rows[end].At) {
			if rows[end-1].Before != rows[end].After || end-start >= 32 {
				return false
			}
			end++
		}
		if !uniqueForwardTrail(rows[start:end]) {
			return false
		}
		start = end
	}
	return true
}

// uniqueForwardTrail reports whether newestFirst, the chained transitions of one timestamp, can
// follow each other in this order alone: no transition listed above another from the same commit
// could have been taken first.
func uniqueForwardTrail(newestFirst []ForwardPush) bool {
	for oldest := len(newestFirst) - 1; oldest > 0; oldest-- {
		for alternative := range oldest {
			if newestFirst[alternative].Before != newestFirst[oldest].Before {
				continue
			}
			neighbors := make(map[string][]string)
			for i, edge := range newestFirst[:oldest+1] {
				if i == alternative {
					continue
				}
				neighbors[edge.Before] = append(neighbors[edge.Before], edge.After)
				neighbors[edge.After] = append(neighbors[edge.After], edge.Before)
			}
			if forwardVerticesReached(neighbors, newestFirst[alternative].After) == len(neighbors) {
				return false
			}
		}
	}
	return true
}

func forwardVerticesReached(neighbors map[string][]string, start string) int {
	visited := make(map[string]bool, len(neighbors))
	remaining := []string{start}
	for len(remaining) > 0 {
		vertex := remaining[len(remaining)-1]
		remaining = remaining[:len(remaining)-1]
		if !visited[vertex] && len(neighbors[vertex]) != 0 {
			visited[vertex] = true
			remaining = append(remaining, neighbors[vertex]...)
		}
	}
	return len(visited)
}

func (f *Forward) scopedActivity(s *forwardState) []ForwardPush {
	if !s.Covered {
		return nil
	}
	end := slices.IndexFunc(s.Activity, func(push ForwardPush) bool { return sameForwardPush(push, f.scope.Boundary) })
	return s.Activity[:end+1]
}

// Continuation returns the oldest transition at the newest observed timestamp
// once the live ref and the closing activity page agree with the scoped activity.
// Replaying from this position preserves every transition at that timestamp.
func (f *Forward) Continuation(envelope []byte) (ForwardContinuation, error) {
	s, err := f.open(envelope)
	if err != nil {
		return ForwardContinuation{}, err
	}
	return f.closedContinuation(&s)
}

func (f *Forward) closedContinuation(s *forwardState) (ForwardContinuation, error) {
	activity := f.scopedActivity(s)
	if !s.ActivityClosed || len(activity) == 0 || s.LiveRefSHA == "" || s.LiveRefSHA != activity[0].After {
		return ForwardContinuation{}, ErrForwardUnknown
	}
	transitions := int64(len(activity) - 1)
	if transitions > math.MaxInt64-f.scope.BoundaryPosition {
		return ForwardContinuation{}, ErrForwardUnknown
	}
	oldest := 0
	for i := 1; i < len(activity) && activity[i].At.Equal(activity[0].At); i++ {
		oldest = i
	}
	return ForwardContinuation{
		RepositoryID: f.scope.RepositoryID,
		Ref:          f.scope.Ref,
		From:         f.scope.Boundary,
		FromPosition: f.scope.BoundaryPosition,
		Push:         activity[oldest],
		Position:     f.scope.BoundaryPosition + transitions - int64(oldest),
		Tip:          s.LiveRefSHA,
		Cutoff:       f.scope.Cutoff,
	}, nil
}

func (f *Forward) targetActivity(s *forwardState) string {
	if activity := f.scopedActivity(s); len(activity) > 0 {
		return activity[0].ID
	}
	return ""
}

func (f *Forward) activityWindow(s *forwardState, activityID string) (ForwardPush, time.Time, bool) {
	rows := f.scopedActivity(s)
	for i, push := range rows {
		if push.ID == activityID && push.After != forwardZero {
			if i == 0 {
				return push, f.scope.Cutoff, true
			}
			return push, rows[i-1].At, true
		}
	}
	return ForwardPush{}, time.Time{}, false
}

// placeRun names the one scoped push that a run on head, created at created, belongs to
// (placeForwardRun), with the cutoff as the end of the newest push's window.
func (f *Forward) placeRun(s *forwardState, head string, created time.Time) string {
	return placeForwardRun(f.scopedActivity(s), head, created, f.scope.Cutoff)
}

// placeForwardRun names the one push of rows, a ref's activity newest first, that a run on head,
// created at created, belongs to: the push produced head, and the run was created no earlier than
// the push and no later than the push above it, or than end for the newest. It answers "" when no
// push or more than one push fits.
func placeForwardRun(rows []ForwardPush, head string, created, end time.Time) string {
	activity := ""
	for _, push := range rows {
		if head == push.After && !created.After(end) && !created.Before(push.At) {
			if activity != "" {
				return ""
			}
			activity = push.ID
		}
		end = push.At
	}
	return activity
}

func (f *Forward) observeRef(s *forwardState, body []byte) bool {
	var row struct {
		Ref    string `json:"ref"`
		Object struct {
			Type string `json:"type"`
			SHA  string `json:"sha"`
		} `json:"object"`
	}
	if !decodeForwardJSON(body, &row, false) || row.Ref != f.scope.Ref || row.Object.Type != "commit" ||
		!forwardCommit(row.Object.SHA) || row.Object.SHA != s.Activity[0].After {
		return false
	}
	s.LiveRefSHA = row.Object.SHA
	return true
}

func sameForwardRepo(a, b string) bool { return strings.EqualFold(a, b) }
