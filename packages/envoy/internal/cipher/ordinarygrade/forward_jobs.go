package ordinarygrade

import (
	"encoding/json"
	"regexp"
	"slices"
	"strconv"
	"strings"
)

const (
	forwardMergeJob    = "grade / merge"
	forwardPublishJob  = "grade / publish"
	forwardInputsJob   = "check-inputs"
	forwardUploadStep  = "Upload the grading result"
	forwardBindingStep = "Bind the uploaded grading result"
	forwardPublishStep = "Record retained grade publication"
)

var forwardUploadOutputs = regexp.MustCompile(`^Bind the uploaded grading result ([1-9][0-9]{0,18}) (?:sha256:)?([0-9a-f]{64})$`)

type forwardPageEvidence[T any] struct {
	Pages, Count int
	Rows         []T
}

func (e forwardPageEvidence[T]) next() int {
	if e.Pages == 0 || (e.Pages < forwardMaxPages && len(e.Rows) < e.Count) {
		return e.Pages + 1
	}
	return 0
}

func (e forwardPageEvidence[T]) complete() bool { return e.Count > 0 && len(e.Rows) == e.Count }

type forwardStep struct {
	Number     int64  `json:"number"`
	Name       string `json:"name"`
	Status     string `json:"status"`
	Conclusion string `json:"conclusion"`
}

type forwardJob struct {
	ID          int64           `json:"id"`
	RunID       int64           `json:"run_id"`
	Attempt     int64           `json:"run_attempt"`
	Head        string          `json:"head_sha"`
	Name        string          `json:"name"`
	Status      string          `json:"status"`
	Conclusion  json.RawMessage `json:"conclusion"`
	Steps       []forwardStep   `json:"steps"`
	CheckURL    string          `json:"check_run_url"`
	CompletedAt string          `json:"completed_at"`
}

type forwardArtifact struct {
	ID          int64           `json:"id"`
	Digest      string          `json:"digest"`
	Expired     *bool           `json:"expired"`
	WorkflowRun json.RawMessage `json:"workflow_run,omitempty"`
}

func readForwardPage[T any](f *Forward, p ForwardPermit, response ForwardResponse, field string, progress *forwardPageEvidence[T], idOf func(T) int64) ([]T, int, string, bool) {
	var doc map[string]json.RawMessage
	var count int
	var rows []T
	if !decodeForwardJSON(response.Body, &doc, false) || json.Unmarshal(doc["total_count"], &count) != nil ||
		json.Unmarshal(doc[field], &rows) != nil || rows == nil || count <= 0 || count > forwardMaxPages*forwardPageSize ||
		(progress.Pages > 0 && count != progress.Count) || len(rows) != min(forwardPageSize, count-len(progress.Rows)) {
		return nil, 0, "", false
	}
	seen := make(map[int64]bool, len(progress.Rows)+len(rows))
	for _, row := range progress.Rows {
		seen[idOf(row)] = true
	}
	for _, row := range rows {
		id := idOf(row)
		if id <= 0 || seen[id] {
			return nil, 0, "", false
		}
		seen[id] = true
	}
	link, ok := nextForwardLink(response.Header)
	more := len(seen) < count
	if !ok || more != (link != "") {
		return nil, 0, "", false
	}
	if more {
		path, _, _ := strings.Cut(p.target, "?")
		query, ok := f.linkQuery(link, strings.TrimPrefix(path, f.root))
		if !ok || p.page >= forwardMaxPages || !equalForwardQuery(query, forwardPageQuery(p.page+1)) {
			return nil, 0, "", false
		}
		link = forwardNextLink(path + "?per_page=100&page=" + strconv.Itoa(p.page+1))
	}
	return rows, count, link, true
}

func (f *Forward) observeJobs(s *forwardState, p ForwardPermit, response ForwardResponse, safe *ForwardResponse) (string, bool) {
	run, progress := s.Runs[p.id], &s.Jobs
	historical := p.attempt != run.Attempt
	if historical {
		run, progress = *s.Origin, &s.OriginJobs
	} else if p.kind == forwardJobsReplay {
		progress = &s.ReplayJobs
	}
	if run.Attempt > 1 && !forwardTime(run.StartedAt) {
		return "", false
	}
	rows, count, link, ok := readForwardPage(f, p, response, "jobs", progress, func(j forwardJob) int64 { return j.ID })
	if !ok {
		return "", false
	}
	answer, ok := forwardJobsAnswer(response.Body, count, rows)
	if !ok {
		return "", false
	}
	seen := make(map[string]bool)
	for _, job := range progress.Rows {
		if fresh, _ := currentForwardJob(job, run); fresh && protectedForwardJob(job.Name) {
			seen[job.Name] = true
		}
	}
	for i, job := range rows {
		if !validForwardJob(job, run) || (run.Status == "completed" && f.completedAfterCutoff(job)) {
			return "", false
		}
		if historical && slices.ContainsFunc(s.Jobs.Rows, func(current forwardJob) bool {
			return current.ID == job.ID &&
				(current.Attempt != job.Attempt || current.Name != job.Name || current.conclusion() != job.conclusion())
		}) {
			return "", false
		}
		fresh, known := currentForwardJob(job, run)
		if !known {
			return "", false
		}
		if !protectedForwardJob(job.Name) {
			rows[i].Steps, rows[i].CheckURL = nil, ""
		} else if fresh {
			if seen[job.Name] {
				return "", false
			}
			seen[job.Name] = true
		}
	}
	progress.Pages++
	progress.Count = count
	progress.Rows = append(progress.Rows, rows...)
	if p.kind == forwardJobsReplay && progress.complete() {
		opening := readForwardRoster(s.Jobs, run).Publisher
		repeated := readForwardRoster(*progress, run).Publisher
		if opening == nil || repeated == nil || opening.ID != repeated.ID {
			return "", false
		}
	}
	safe.Body = answer
	return link, true
}

// completedAfterCutoff reports a job that GitHub says completed after the observation's cutoff: its
// attempt, once completed, ended after the cutoff, so it is not the run's state at the cutoff.
func (f *Forward) completedAfterCutoff(job forwardJob) bool {
	completed := readForwardTime(job.CompletedAt)
	return forwardTime(completed) && completed.After(f.scope.Cutoff)
}

// forwardJobsAnswer is the jobs page that the caller gets. It holds each job the writer reads a
// grade from whole: the merge job, the publisher, and the caller's input check, whose steps say
// that the graded inputs changed. Every other job keeps its row, so that the count and the pages
// stay GitHub's, with only the identity and state the writer checks a listing with and no steps.
func forwardJobsAnswer(body []byte, count int, rows []forwardJob) ([]byte, bool) {
	var page map[string]json.RawMessage
	var jobs []map[string]json.RawMessage
	if json.Unmarshal(body, &page) != nil || json.Unmarshal(page["jobs"], &jobs) != nil || len(jobs) != len(rows) {
		return nil, false
	}
	for i, job := range jobs {
		if rows[i].Name == forwardMergeJob || rows[i].Name == forwardPublishJob || rows[i].Name == forwardInputsJob {
			continue
		}
		kept := map[string]json.RawMessage{"steps": json.RawMessage("[]")}
		for _, key := range []string{"id", "run_id", "run_attempt", "head_sha", "name", "status", "conclusion", "completed_at"} {
			if value, found := job[key]; found {
				kept[key] = value
			}
		}
		jobs[i] = kept
	}
	data, err := json.Marshal(map[string]any{"total_count": count, "jobs": jobs})
	return data, err == nil
}

func protectedForwardJob(name string) bool {
	return name == forwardMergeJob || name == forwardPublishJob
}

func activeForwardGrading(status string) bool { return status == "queued" || status == "in_progress" }

func (job forwardJob) conclusion() string {
	var conclusion string
	if json.Unmarshal(job.Conclusion, &conclusion) != nil {
		return ""
	}
	return conclusion
}

func validForwardJob(job forwardJob, run forwardRunEvidence) bool {
	inFlight := activeForwardGrading(run.Status) && job.Attempt == run.Attempt && string(job.Conclusion) == "null" &&
		(activeForwardGrading(job.Status) || job.Status == "waiting" || job.Status == "pending" || job.Status == "requested")
	finished := job.Status == "completed" && job.conclusion() != "" && job.Steps != nil
	if job.ID <= 0 || job.ID >= 1<<62 || job.RunID != run.ID || job.Attempt <= 0 || job.Attempt > run.Attempt ||
		job.Head != run.Head || job.Name == "" || !(finished || inFlight) || len(job.Steps) > 256 {
		return false
	}
	seen := make(map[int64]bool, len(job.Steps))
	for _, step := range job.Steps {
		if step.Number <= 0 || seen[step.Number] || step.Name == "" {
			return false
		}
		seen[step.Number] = true
	}
	return true
}

func currentForwardJob(job forwardJob, run forwardRunEvidence) (fresh, known bool) {
	if job.Attempt != run.Attempt || job.conclusion() == "skipped" {
		return false, true
	}
	if run.Attempt == 1 {
		return true, true
	}
	if !forwardTime(run.StartedAt) {
		return false, false
	}
	if job.Status != "completed" {
		return true, true
	}
	completed := readForwardTime(job.CompletedAt)
	if !forwardTime(completed) || completed.Equal(run.StartedAt) {
		return false, false
	}
	return completed.After(run.StartedAt), true
}

type forwardRoster struct {
	Merge, Publisher *forwardJob
}

// readForwardRoster names the fresh merge job and publisher of a complete jobs listing. A listing
// holds at most one fresh merge job: observeJobs refuses, as unknown evidence, a page that would
// give its listing a second fresh job of either protected name, so two fresh merge jobs never
// reach the roster and no producer is recorded or read for them. A publisher is named only when it
// is the one fresh job.
func readForwardRoster(jobs forwardPageEvidence[forwardJob], run forwardRunEvidence) forwardRoster {
	if !jobs.complete() {
		return forwardRoster{}
	}
	var roster forwardRoster
	freshJobs := 0
	for _, job := range jobs.Rows {
		fresh, known := currentForwardJob(job, run)
		if !known {
			return forwardRoster{}
		}
		if !fresh {
			continue
		}
		freshJobs++
		switch job.Name {
		case forwardMergeJob:
			roster.Merge = &job
		case forwardPublishJob:
			roster.Publisher = &job
		}
	}
	if freshJobs != 1 {
		roster.Publisher = nil
	}
	return roster
}

func forwardSuccessfulStep(job forwardJob, name string) int64 {
	var match *forwardStep
	for _, step := range job.Steps {
		if step.Name == name {
			if match != nil {
				return 0
			}
			match = &step
		}
	}
	if match == nil || match.Status != "completed" || match.Conclusion != "success" {
		return 0
	}
	return match.Number
}

func forwardEvaluatedUpload(job forwardJob) (int64, int64, string) {
	upload := forwardSuccessfulStep(job, forwardUploadStep)
	if job.conclusion() != "success" || upload == 0 {
		return 0, 0, ""
	}
	var name string
	for _, step := range job.Steps {
		if step.Name == forwardBindingStep || strings.HasPrefix(step.Name, forwardBindingStep+" ") {
			if name != "" {
				return 0, 0, ""
			}
			name = step.Name
		}
	}
	matches := forwardUploadOutputs.FindStringSubmatch(name)
	if matches == nil {
		return 0, 0, ""
	}
	step, artifact := forwardSuccessfulStep(job, name), forwardID(matches[1])
	if step == 0 || step-1 != upload || artifact == 0 {
		return 0, 0, ""
	}
	return step, artifact, matches[2]
}

func (f *Forward) allowedStep(s *forwardState) ForwardPermit {
	run := s.Runs[f.selectedRun(s)]
	if run.WorkflowSHA == "" || len(f.scope.GradingImages) == 0 ||
		f.scope.VerifiedCallerRevisions[run.Head] != f.scope.CallerBlob || s.Producer != nil {
		return ForwardPermit{}
	}
	roster := readForwardRoster(s.Jobs, run)
	if roster.Merge != nil && run.Status == "completed" {
		return f.producerStep(*roster.Merge, nil)
	}
	if roster.Publisher == nil || run.Attempt <= 1 {
		return ForwardPermit{}
	}
	if s.Origin != nil {
		origin := readForwardRoster(s.OriginJobs, *s.Origin)
		if origin.Merge != nil {
			return f.producerStep(*origin.Merge, s.Publication)
		}
		return ForwardPermit{}
	}
	if run.Status == "completed" && s.Publication == nil && f.scope.CopyBucket != "" {
		if step := forwardSuccessfulStep(*roster.Publisher, forwardPublishStep); step > 0 {
			return ForwardPermit{kind: forwardPublisher, id: roster.Publisher.ID, attempt: run.Attempt, step: step}
		}
	}
	return ForwardPermit{}
}

func (f *Forward) nextOriginAttempt(s *forwardState, run forwardRunEvidence) int64 {
	if run.Attempt <= 1 || s.Producer != nil || readForwardRoster(s.Jobs, run).Publisher == nil {
		return 0
	}
	next := run.Attempt - 1
	if s.Origin != nil {
		if readForwardRoster(s.OriginJobs, *s.Origin).Publisher == nil {
			return 0
		}
		next = s.Origin.Attempt - 1
	}
	if s.Publication != nil && next < s.Publication.Attempt {
		return 0
	}
	return next
}

func (f *Forward) producerStep(job forwardJob, previous *forwardBinding) ForwardPermit {
	step, artifact, digest := forwardEvaluatedUpload(job)
	check := f.checkID(job.CheckURL)
	if step == 0 || check == 0 || (previous != nil &&
		(job.Attempt != previous.Attempt || check != previous.CheckRunID || artifact != previous.ArtifactID || digest != previous.ZIPDigest)) {
		return ForwardPermit{}
	}
	return ForwardPermit{kind: forwardProducer, id: job.ID, attempt: job.Attempt, step: step}
}

func (f *Forward) checkID(check string) int64 {
	for _, repository := range []string{f.root, "/repositories/" + strconv.FormatInt(f.scope.RepositoryID, 10)} {
		if id, ok := strings.CutPrefix(check, githubAPI+repository+"/check-runs/"); ok {
			return forwardID(id)
		}
	}
	return 0
}

func (f *Forward) observeInventory(s *forwardState, p ForwardPermit, response ForwardResponse) (string, bool) {
	rows, count, link, ok := readForwardPage(f, p, response, "artifacts", &s.Inventory, func(a forwardArtifact) int64 { return a.ID })
	if !ok {
		return "", false
	}
	for i, row := range rows {
		if row.ID == s.Producer.ArtifactID && (row.Expired == nil || row.Digest != "sha256:"+s.Producer.ZIPDigest ||
			!f.inventoryRun(row.WorkflowRun, *s.Producer)) {
			return "", false
		}
		rows[i].WorkflowRun = nil
	}
	s.Inventory.Pages++
	s.Inventory.Count = count
	s.Inventory.Rows = append(s.Inventory.Rows, rows...)
	if s.Inventory.complete() && !slices.ContainsFunc(s.Inventory.Rows, func(a forwardArtifact) bool { return a.ID == s.Producer.ArtifactID }) {
		return "", false
	}
	return link, true
}

func (f *Forward) inventoryRun(raw json.RawMessage, binding forwardBinding) bool {
	if raw == nil {
		return true
	}
	var origin map[string]json.RawMessage
	if json.Unmarshal(raw, &origin) != nil || forwardID(string(origin["id"])) != binding.RunID {
		return false
	}
	for _, key := range []string{"repository_id", "head_repository_id"} {
		if id, ok := origin[key]; ok && forwardID(string(id)) != f.scope.RepositoryID {
			return false
		}
	}
	for key, expected := range map[string]string{"head_branch": f.branch, "head_sha": binding.Revision} {
		if raw, ok := origin[key]; ok {
			var value string
			if json.Unmarshal(raw, &value) != nil || value != expected {
				return false
			}
		}
	}
	return true
}

func (s *forwardState) downloadable(id int64) bool {
	return !s.ZIPRead && s.Producer != nil && s.Producer.ArtifactID == id && s.Inventory.complete() &&
		slices.ContainsFunc(s.Inventory.Rows, func(artifact forwardArtifact) bool {
			return artifact.ID == id && artifact.Expired != nil && !*artifact.Expired && artifact.Digest == "sha256:"+s.Producer.ZIPDigest
		})
}
