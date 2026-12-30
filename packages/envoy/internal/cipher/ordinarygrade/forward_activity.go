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
	if cursor != "" && slices.Contains(s.Cursors, cursor) {
		return false
	}
	seen := make(map[string]bool, len(s.Activity)+len(rows))
	for _, row := range s.Activity {
		seen[row.ID] = true
	}
	last := f.scope.Cutoff
	if len(s.Activity) > 0 {
		last = s.Activity[len(s.Activity)-1].At
	}
	for _, row := range rows {
		if seen[row.ID] || row.At.After(last) {
			return false
		}
		seen[row.ID], last = true, row.At
	}
	s.Activity = append(s.Activity, rows...)
	s.Pages++
	s.Next = cursor
	if cursor != "" {
		s.Cursors = append(s.Cursors, cursor)
	}
	if cursor != "" && !last.Before(f.scope.Boundary.At) {
		return s.Pages < forwardMaxPages
	}
	boundary := slices.IndexFunc(s.Activity, func(push ForwardPush) bool { return sameForwardPush(push, f.scope.Boundary) })
	if boundary < 0 {
		return false
	}
	for i := range boundary {
		if s.Activity[i].Before != s.Activity[i+1].After {
			return false
		}
	}
	if !orderedForwardTimes(s.Activity, f.scope.Boundary.At) ||
		(f.scope.TargetActivityID != "" && !slices.ContainsFunc(s.Activity[:boundary+1], func(p ForwardPush) bool { return p.ID == f.scope.TargetActivityID })) {
		return false
	}
	s.Covered = true
	return true
}

func sameForwardPush(a, b ForwardPush) bool {
	return a.ID == b.ID && a.Before == b.Before && a.After == b.After && a.Type == b.Type && a.At.Equal(b.At)
}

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

func (f *Forward) earlierActivity(s *forwardState, window []ForwardPush) []ForwardPush {
	if len(window) == 0 || f.scope.BoundaryPosition <= 2 {
		return nil
	}
	end := len(window)
	before := f.scope.Boundary.Before
	for end < len(s.Activity) && int64(end-len(window)) < f.scope.BoundaryPosition-2 {
		older := s.Activity[end]
		if older.After != before {
			break
		}
		before = older.Before
		end++
	}
	return s.Activity[len(window):end]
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

// MatchClosedSupersessions finds requested revisions replaced before a later observation's boundary.
func (f *Forward) MatchClosedSupersessions(envelope []byte, before time.Time, wanted map[string]bool) (ForwardContinuation, []string, error) {
	s, err := f.open(envelope)
	if err != nil {
		return ForwardContinuation{}, nil, err
	}
	closed, err := f.closedContinuation(&s)
	if err != nil {
		return ForwardContinuation{}, nil, err
	}
	window := f.scopedActivity(&s)
	older := f.earlierActivity(&s, window)
	if f.scope.BoundaryPosition == 1 {
		window = window[:len(window)-1]
	}
	var matched []string
	for _, rows := range [][]ForwardPush{window, older} {
		for _, push := range rows {
			if push.Before != forwardZero && push.Before != push.After && wanted[push.Before] &&
				push.At.Before(before) && !slices.Contains(matched, push.Before) {
				matched = append(matched, push.Before)
			}
		}
	}
	return closed, matched, nil
}

func (f *Forward) targetActivity(s *forwardState) string {
	if f.scope.TargetActivityID != "" {
		return f.scope.TargetActivityID
	}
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

func (f *Forward) placeRun(s *forwardState, head string, created time.Time) (activity string, superseded, ambiguous bool) {
	if created.After(f.scope.Cutoff) {
		return "", false, false
	}
	boundary := f.scope.Boundary
	superseded = f.scope.BoundaryPosition > 1 && head == boundary.Before && created.After(boundary.At)
	end := f.scope.Cutoff
	window := f.scopedActivity(s)
	for _, push := range window {
		if head == push.After {
			switch {
			case created.After(end):
				superseded = true
			case !created.Before(push.At):
				if activity != "" {
					return "", false, true
				}
				activity = push.ID
			}
		}
		end = push.At
	}
	if activity == "" && head == boundary.Before && created.Equal(boundary.At) {
		return "", false, true
	}
	if activity == "" && !superseded && !created.Before(boundary.At) {
		superseded = slices.ContainsFunc(f.earlierActivity(s, window), func(push ForwardPush) bool {
			return push.Before == head && push.Before != push.After && push.At.Before(boundary.At)
		})
	}
	return activity, activity == "" && superseded, false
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
