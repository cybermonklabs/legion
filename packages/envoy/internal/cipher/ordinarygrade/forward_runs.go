package ordinarygrade

import (
	"cmp"
	"encoding/json"
	"fmt"
	"net/url"
	"slices"
	"strings"
	"time"
)

type forwardRepository struct {
	ID   int64  `json:"id"`
	Name string `json:"full_name"`
}

type forwardRunRow struct {
	ID             int64             `json:"id"`
	Number         int64             `json:"run_number"`
	Attempt        int64             `json:"run_attempt"`
	WorkflowID     int64             `json:"workflow_id"`
	Path           string            `json:"path"`
	Head           string            `json:"head_sha"`
	Branch         string            `json:"head_branch"`
	Event          string            `json:"event"`
	Created        string            `json:"created_at"`
	Started        string            `json:"run_started_at"`
	Status         string            `json:"status"`
	Conclusion     json.RawMessage   `json:"conclusion"`
	Repository     forwardRepository `json:"repository"`
	HeadRepository forwardRepository `json:"head_repository"`
	Referenced     []struct {
		Path string `json:"path"`
		Ref  string `json:"ref"`
		SHA  string `json:"sha"`
	} `json:"referenced_workflows"`
}

type forwardRunEvidence struct {
	ID, Number, Attempt                int64
	Head, Status, Conclusion, Activity string
	CreatedAt, StartedAt               time.Time
	WorkflowSHA                        string
}

// RunHintLookup verifies the requested interval against the covered activity
// and returns the target activity ID, or "" when no activity can hold a run.
func (f *Forward) RunHintLookup(envelope []byte, start, end time.Time) (string, error) {
	s, err := f.open(envelope)
	if err != nil || !s.Covered || !start.Equal(f.scope.Boundary.At) || !end.Equal(f.scope.Cutoff) {
		return "", ErrForwardDenied
	}
	if s.FeedUnavailable {
		return "", ErrForwardUnknown
	}
	if s.FeedClosed || (s.FeedSet && !s.ActivityClosed && f.discoveryQuery(&s) == nil) {
		return "", ErrForwardDenied
	}
	target := f.targetActivity(&s)
	if _, _, ok := f.activityWindow(&s, target); !ok {
		target = ""
	}
	return target, nil
}

// RecordMissingRun records the broker's runs feed after activity coverage. The broker has no
// independent runs feed, so exact GitHub discovery finds the runs: activityID names the target
// activity whose runs DiscoveryTarget then asks for, and "" records that no activity can hold a
// run. Once the activity closes, a second call with the same activity closes the feed. An activity
// that is not the covered target yields ErrForwardUnknown; persist the returned successor even on
// that error. A client-supplied activity ID must never enter this method.
func (f *Forward) RecordMissingRun(envelope []byte, activityID string) ([]byte, error) {
	s, err := f.open(envelope)
	if err != nil || !s.Covered || s.FeedUnavailable || (s.FeedSet && !s.ActivityClosed) || s.FeedClosed {
		return nil, ErrForwardDenied
	}
	if err := f.recordMissingRun(&s, activityID); err != nil {
		s.FeedUnavailable = true
		data, _ := f.save(envelope, s)
		return data, err
	}
	return f.save(envelope, s)
}

func (f *Forward) recordMissingRun(s *forwardState, activityID string) error {
	if activityID != "" {
		if _, _, ok := f.activityWindow(s, activityID); !ok || activityID != f.targetActivity(s) {
			return ErrForwardUnknown
		}
	}
	if s.FeedSet {
		if s.Missing != activityID {
			return ErrForwardUnknown
		}
		s.FeedClosed = true
		return nil
	}
	s.Missing, s.FeedSet = activityID, true
	return nil
}

// hintActivity places a discovered run in the scoped activity. runIdentity has already checked
// the run's repository, ref, workflow, path, revision and creation time.
func (f *Forward) hintActivity(s *forwardState, hint ForwardRunHint) string {
	return f.placeRun(s, hint.Revision, hint.CreatedAt)
}

func (s *forwardState) hint(id int64) ForwardRunHint { return s.Discovered[id] }

func (s *forwardState) hasHint(id int64) bool { return s.hint(id).RunID == id }

func (f *Forward) selectedRun(s *forwardState) int64 {
	if len(s.Runs) != len(s.Discovered) {
		return 0
	}
	var selected forwardRunEvidence
	activity := f.targetActivity(s)
	for _, run := range s.Runs {
		if run.Activity == activity && run.Number > selected.Number {
			selected = run
		}
	}
	return selected.ID
}

func (f *Forward) runIdentity(row forwardRunRow) (ForwardRunHint, string, bool) {
	created := readForwardTime(row.Created)
	if row.Number <= 0 || row.ID <= 0 || row.Attempt <= 0 || !forwardCommit(row.Head) || !forwardTime(created) ||
		created.After(f.scope.Cutoff) || row.Repository.ID != f.scope.RepositoryID || row.HeadRepository.ID != f.scope.RepositoryID ||
		!sameForwardRepo(row.Repository.Name, f.scope.Repository) || !sameForwardRepo(row.HeadRepository.Name, f.scope.Repository) ||
		row.WorkflowID != f.scope.WorkflowID || row.Path != f.scope.CallerPath || row.Branch != f.branch || row.Event != "push" {
		return ForwardRunHint{}, "", false
	}
	var conclusion string
	switch row.Status {
	case "completed":
		if json.Unmarshal(row.Conclusion, &conclusion) != nil || conclusion == "" {
			return ForwardRunHint{}, "", false
		}
	case "queued", "requested", "waiting", "pending", "in_progress", "action_required":
		if string(row.Conclusion) != "null" {
			return ForwardRunHint{}, "", false
		}
	default:
		return ForwardRunHint{}, "", false
	}
	return ForwardRunHint{RunID: row.ID, Attempt: row.Attempt, RepositoryID: f.scope.RepositoryID, Ref: f.scope.Ref,
		Revision: row.Head, WorkflowID: row.WorkflowID, Path: row.Path, CreatedAt: created}, conclusion, true
}

func (f *Forward) resolvedWorkflowSHA(row forwardRunRow) string {
	var sha string
	for _, workflow := range row.Referenced {
		path, ref, hasRef := strings.Cut(workflow.Path, "@")
		if path != f.scope.ProtectedWorkflow {
			continue
		}
		fullTag := f.scope.ProtectedWorkflowRef
		shortTag := strings.TrimPrefix(fullTag, "refs/tags/")
		approvedTag := ref == fullTag || (ref == shortTag && !forwardSHA.MatchString(ref))
		if sha != "" || !hasRef || !approvedTag || workflow.Ref != fullTag || !forwardCommit(workflow.SHA) {
			return ""
		}
		sha = workflow.SHA
	}
	return sha
}

func (f *Forward) observeRun(s *forwardState, p ForwardPermit, body []byte) bool {
	var row forwardRunRow
	if !decodeForwardJSON(body, &row, false) {
		return false
	}
	hint, conclusion, ok := f.runIdentity(row)
	expected := s.hint(p.id)
	if !ok || hint.RunID != p.id || hint.Revision != expected.Revision {
		return false
	}
	activity := f.hintActivity(s, expected)
	if activity == "" {
		return false
	}
	run := forwardRunEvidence{ID: row.ID, Number: row.Number, Attempt: row.Attempt, Head: row.Head,
		Status: row.Status, Conclusion: conclusion, Activity: activity, CreatedAt: hint.CreatedAt,
		StartedAt: readForwardTime(row.Started), WorkflowSHA: f.resolvedWorkflowSHA(row)}
	if forwardTime(run.StartedAt) && run.StartedAt.After(f.scope.Cutoff) {
		return false
	}
	if p.kind == forwardOrigin {
		current := s.Runs[p.id]
		if run.Attempt != p.attempt || run.Number != current.Number || run.Status != "completed" || run.WorkflowSHA == "" ||
			(s.Publication != nil && run.Attempt == s.Publication.Attempt && run.WorkflowSHA != s.Publication.WorkflowSHA) ||
			(p.attempt == 1 && !hint.CreatedAt.Equal(expected.CreatedAt)) || hint.CreatedAt.Before(expected.CreatedAt) {
			return false
		}
		s.Origin = &run
		s.OriginJobs = forwardPageEvidence[forwardJob]{}
		return true
	}
	if hint.Attempt < expected.Attempt || !hint.CreatedAt.Equal(expected.CreatedAt) {
		return false
	}
	if ordinal := s.DiscoveryOrdinals[p.id]; ordinal != 0 && ordinal != run.Number {
		return false
	}
	if prior, ok := s.Runs[p.id]; ok {
		if prior != run {
			return false
		}
		if s.ClosedRuns == nil {
			s.ClosedRuns = make(map[int64]bool)
		}
		s.ClosedRuns[p.id] = true
		return true
	}
	for _, prior := range s.Runs {
		if prior.Number == run.Number {
			return false
		}
	}
	if s.Runs == nil {
		s.Runs = make(map[int64]forwardRunEvidence)
	}
	s.Runs[p.id] = run
	return true
}

// DiscoveryTarget returns the exact query for the current missing-run request.
// A broker composing the runs feed can send it through Authorize and Observe.
func (f *Forward) DiscoveryTarget(envelope []byte) (string, error) {
	s, err := f.open(envelope)
	if err != nil {
		return "", err
	}
	query := f.discoveryQuery(&s)
	if query == nil {
		return "", ErrForwardDenied
	}
	return fmt.Sprintf("%s/actions/workflows/%d/runs?%s", f.root, f.scope.WorkflowID, query.Encode()), nil
}

// RunHints returns the runs that exact GitHub discovery found for the target activity, for the
// broker's runs answer. Each still needs its exact run GET.
func (f *Forward) RunHints(envelope []byte) ([]ForwardRunHint, error) {
	s, err := f.open(envelope)
	if err != nil {
		return nil, err
	}
	if s.FeedUnavailable || !s.FeedSet || (s.Missing != "" && s.Discovered == nil) {
		return nil, ErrForwardUnknown
	}
	hints := make([]ForwardRunHint, 0, len(s.Discovered))
	for _, hint := range s.Discovered {
		hints = append(hints, hint)
	}
	slices.SortFunc(hints, func(a, b ForwardRunHint) int { return cmp.Compare(a.RunID, b.RunID) })
	return hints, nil
}

func (f *Forward) discoveryQuery(s *forwardState) url.Values {
	if s.FeedUnavailable || !s.FeedSet || s.Missing == "" || s.LiveRefSHA != "" || s.Discovered != nil {
		return nil
	}
	push, end, ok := f.activityWindow(s, s.Missing)
	if !ok {
		return nil
	}
	query := forwardPageQuery(1)
	query.Set("branch", f.branch)
	query.Set("event", "push")
	query.Set("head_sha", push.After)
	query.Set("created", fmt.Sprintf("%s..%s", push.At.Format(time.RFC3339Nano), end.Format(time.RFC3339Nano)))
	return query
}

func (f *Forward) observeDiscovery(s *forwardState, response ForwardResponse) bool {
	var list struct {
		Count *int            `json:"total_count"`
		Runs  []forwardRunRow `json:"workflow_runs"`
	}
	link, validLink := nextForwardLink(response.Header)
	if !validLink || link != "" || !decodeForwardJSON(response.Body, &list, false) || list.Count == nil ||
		list.Runs == nil || *list.Count != len(list.Runs) || len(list.Runs) > forwardMaxRuns {
		return false
	}
	found := make(map[int64]ForwardRunHint, len(list.Runs))
	ordinals := make(map[int64]int64, len(list.Runs))
	numbers := make(map[int64]bool, len(list.Runs))
	for _, row := range list.Runs {
		hint, _, ok := f.runIdentity(row)
		if !ok || found[hint.RunID].RunID != 0 || numbers[row.Number] || f.hintActivity(s, hint) != s.Missing {
			return false
		}
		found[hint.RunID], numbers[row.Number] = hint, true
		ordinals[hint.RunID] = row.Number
	}
	s.Discovered, s.DiscoveryOrdinals = found, ordinals
	return true
}
