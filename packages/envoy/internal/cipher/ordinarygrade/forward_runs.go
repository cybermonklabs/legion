package ordinarygrade

import (
	"cmp"
	"encoding/json"
	"errors"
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
// and returns the target activity ID and a row limit that detects overflow.
func (f *Forward) RunHintLookup(envelope []byte, start, end time.Time) (string, int, error) {
	s, err := f.open(envelope)
	if err != nil || !s.Covered || !start.Equal(f.scope.Boundary.At) || !end.Equal(f.scope.Cutoff) {
		return "", 0, ErrForwardDenied
	}
	if s.FeedUnavailable {
		return "", 0, ErrForwardUnknown
	}
	if s.FeedClosed || (s.FeedSet && !s.ActivityClosed && f.discoveryQuery(&s) == nil) {
		return "", 0, ErrForwardDenied
	}
	target := f.targetActivity(&s)
	if _, _, ok := f.activityWindow(&s, target); !ok {
		target = ""
	}
	return target, forwardMaxRuns + 1, nil
}

// RecordRunHints records the trusted exact runs feed read by the broker after
// activity coverage. An absent or unusable feed yields ErrForwardUnknown. Persist
// any returned successor even on that error. An explicit empty slice is a valid feed.
// Client-supplied IDs, times and missing-ID claims must never enter this method.
func (f *Forward) RecordRunHints(envelope []byte, hints []ForwardRunHint, missing *ForwardMissingRun) ([]byte, error) {
	return f.RecordRunHintsWithHistory(envelope, hints, missing, nil)
}

// RecordRunHintsWithHistory may look up unresolved valid heads in the broker's
// closed observations. The lookup may only identify revisions superseded before
// this observation's boundary. A match removes a hint without authorizing any read.
func (f *Forward) RecordRunHintsWithHistory(envelope []byte, hints []ForwardRunHint, missing *ForwardMissingRun, lookup func(map[string]bool) (map[string]bool, error)) ([]byte, error) {
	s, err := f.open(envelope)
	if err != nil || !s.Covered || s.FeedUnavailable || (s.FeedSet && !s.ActivityClosed) || s.FeedClosed {
		return nil, ErrForwardDenied
	}
	if err := f.recordRunHints(&s, hints, missing, lookup); err != nil {
		if !errors.Is(err, ErrForwardUnknown) {
			return nil, err
		}
		s.FeedUnavailable = true
		data, _ := f.save(envelope, s)
		return data, ErrForwardUnknown
	}
	return f.save(envelope, s)
}

func (f *Forward) recordRunHints(s *forwardState, hints []ForwardRunHint, missing *ForwardMissingRun, lookup func(map[string]bool) (map[string]bool, error)) error {
	if len(hints) > forwardMaxRuns || (hints == nil && missing == nil) {
		return ErrForwardUnknown
	}
	found := make(map[int64]ForwardRunHint, len(hints))
	missingID := ""
	if missing != nil {
		missingID = missing.ActivityID
		if missingID == "" || missingID != f.targetActivity(s) {
			return ErrForwardUnknown
		}
		if _, _, ok := f.activityWindow(s, missingID); !ok {
			return ErrForwardUnknown
		}
	}
	for _, hint := range hints {
		hint.CreatedAt = hint.CreatedAt.UTC()
		if prior, ok := found[hint.RunID]; ok {
			a, b := prior, hint
			a.Attempt, b.Attempt = 0, 0
			if a != b {
				return ErrForwardUnknown
			}
			if prior.Attempt > hint.Attempt {
				continue
			}
		}
		found[hint.RunID] = hint
	}
	var unresolved []ForwardRunHint
	for id, hint := range found {
		if !f.validRunHint(hint) {
			return ErrForwardUnknown
		}
		if f.predecessorRun(s, hint) {
			if slices.ContainsFunc(f.scopedActivity(s), func(push ForwardPush) bool {
				return push.After == hint.Revision && !push.At.After(hint.CreatedAt)
			}) {
				return ErrForwardUnknown
			}
			delete(found, id)
			continue
		}
		activity, superseded, ambiguous := f.placeRun(s, hint.Revision, hint.CreatedAt)
		if superseded {
			delete(found, id)
			continue
		}
		if ambiguous || (missingID != "" && activity == missingID) {
			return ErrForwardUnknown
		}
		if activity == "" {
			if lookup == nil || hint.CreatedAt.Before(f.scope.Boundary.At) || hint.CreatedAt.After(f.scope.Cutoff) {
				return ErrForwardUnknown
			}
			unresolved = append(unresolved, hint)
		}
	}
	if len(unresolved) > 0 {
		wanted := make(map[string]bool, len(unresolved))
		for _, hint := range unresolved {
			wanted[hint.Revision] = true
		}
		matched, err := lookup(wanted)
		if err != nil {
			return err
		}
		for _, hint := range unresolved {
			if !matched[hint.Revision] {
				return ErrForwardUnknown
			}
			delete(found, hint.RunID)
		}
	}
	if s.FeedSet {
		if s.Missing != missingID || len(s.Hints) != len(found) {
			return ErrForwardUnknown
		}
		for id, hint := range found {
			if s.Hints[id] != hint {
				return ErrForwardUnknown
			}
		}
		s.FeedClosed = true
		return nil
	}
	s.Hints, s.Missing, s.FeedSet = found, missingID, true
	return nil
}

func (f *Forward) hintActivity(s *forwardState, hint ForwardRunHint) string {
	if !f.validRunHint(hint) {
		return ""
	}
	activity, _, _ := f.placeRun(s, hint.Revision, hint.CreatedAt)
	return activity
}

func (f *Forward) validRunHint(hint ForwardRunHint) bool {
	return hint.RunID > 0 && hint.Attempt > 0 && hint.RepositoryID == f.scope.RepositoryID && hint.Ref == f.scope.Ref &&
		hint.WorkflowID == f.scope.WorkflowID && hint.Path == f.scope.CallerPath && forwardCommit(hint.Revision) && forwardTime(hint.CreatedAt)
}

func (f *Forward) predecessorRun(s *forwardState, hint ForwardRunHint) bool {
	boundary := f.scope.Boundary
	if f.scope.BoundaryPosition == 1 || !hint.CreatedAt.Equal(boundary.At) || hint.Revision != boundary.Before {
		return false
	}
	rows := f.scopedActivity(s)
	return len(s.Activity) > len(rows) && s.Activity[len(rows)].After == boundary.Before
}

func (s *forwardState) hint(id int64) ForwardRunHint {
	if hint, ok := s.Hints[id]; ok {
		return hint
	}
	return s.Discovered[id]
}

func (s *forwardState) hasHint(id int64) bool { return s.hint(id).RunID == id }

func (f *Forward) selectedRun(s *forwardState) int64 {
	if len(s.Runs) != len(s.Hints)+len(s.Discovered) || (s.Missing != "" && len(s.Discovered) == 0) {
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

// RunHints returns the scoped hint rows to include in the broker's runs feed.
// They still need exact run GETs, including for candidates found by discovery.
func (f *Forward) RunHints(envelope []byte) ([]ForwardRunHint, error) {
	s, err := f.open(envelope)
	if err != nil {
		return nil, err
	}
	if s.FeedUnavailable || !s.FeedSet || (s.Missing != "" && s.Discovered == nil) {
		return nil, ErrForwardUnknown
	}
	hints := make([]ForwardRunHint, 0, len(s.Hints)+len(s.Discovered))
	for _, hint := range s.Hints {
		hints = append(hints, hint)
	}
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
		list.Runs == nil || *list.Count != len(list.Runs) || len(s.Hints)+len(list.Runs) > forwardMaxRuns {
		return false
	}
	found := make(map[int64]ForwardRunHint, len(list.Runs))
	ordinals := make(map[int64]int64, len(list.Runs))
	numbers := make(map[int64]bool, len(list.Runs))
	for _, row := range list.Runs {
		hint, _, ok := f.runIdentity(row)
		if !ok || s.hasHint(hint.RunID) || found[hint.RunID].RunID != 0 || numbers[row.Number] || f.hintActivity(s, hint) != s.Missing {
			return false
		}
		found[hint.RunID], numbers[row.Number] = hint, true
		ordinals[hint.RunID] = row.Number
	}
	s.Discovered, s.DiscoveryOrdinals = found, ordinals
	return true
}
