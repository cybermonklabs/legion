package ordinarygrade

import (
	"encoding/json"
	"fmt"
	"regexp"
	"slices"
	"strings"
	"unicode/utf8"
)

var forwardLogPrefix = regexp.MustCompile(`^[0-9.-]+T[0-9:.]+Z[ \t]+`)

type forwardBinding struct {
	RepositoryID int64  `json:"repository_id"`
	Ref          string `json:"ref"`
	Revision     string `json:"revision"`
	WorkflowPath string `json:"workflow_path"`
	WorkflowSHA  string `json:"workflow_sha"`
	CheckRunID   int64  `json:"check_run_id"`
	RunID        int64  `json:"run_id"`
	Attempt      int64  `json:"producer_attempt"`
	GradingImage string `json:"grading_image"`
	ImageDigest  string `json:"grading_image_digest"`
	ArtifactID   int64  `json:"artifact_id"`
	ZIPDigest    string `json:"artifact_zip_sha256"`
	TarDigest    string `json:"result_tar_sha256"`
}

type forwardPublication struct {
	Mode         string          `json:"mode"`
	Attempt      int64           `json:"publication_attempt"`
	ExperimentID string          `json:"experiment_id"`
	Producer     json.RawMessage `json:"producer"`
	Bucket       string          `json:"bucket"`
	Object       string          `json:"object"`
	Generation   int64           `json:"generation"`
	ResultDigest string          `json:"result_sha256"`
}

func forwardLogRecord(body []byte, marker string) []byte {
	if !utf8.Valid(body) {
		return nil
	}
	var result []byte
	for line := range strings.SplitSeq(string(body), "\n") {
		line = forwardLogPrefix.ReplaceAllString(line, "")
		if record, found := strings.CutPrefix(line, marker+"="); found {
			if result != nil {
				return nil
			}
			result = []byte(record)
		}
	}
	return result
}

func decodeForwardRecord(data []byte, dest any, keys ...string) bool {
	var raw map[string]json.RawMessage
	if !decodeForwardJSON(data, &raw, false) || len(raw) != len(keys) {
		return false
	}
	for _, key := range keys {
		if value, found := raw[key]; !found || string(value) == "null" {
			return false
		}
	}
	return json.Unmarshal(data, dest) == nil
}

func (f *Forward) readBinding(raw []byte, run forwardRunEvidence) (forwardBinding, bool) {
	var binding forwardBinding
	ok := decodeForwardRecord(raw, &binding, "repository_id", "ref", "revision", "workflow_path", "workflow_sha",
		"check_run_id", "run_id", "producer_attempt", "grading_image", "grading_image_digest", "artifact_id",
		"artifact_zip_sha256", "result_tar_sha256")
	_, digest, imageOK := strings.Cut(binding.GradingImage, "@")
	return binding, ok && binding.RepositoryID == f.scope.RepositoryID && binding.Ref == f.scope.Ref &&
		binding.Revision == run.Head && binding.WorkflowPath == f.protectedPath && forwardCommit(binding.WorkflowSHA) &&
		binding.RunID == run.ID && binding.Attempt > 0 && binding.ArtifactID > 0 && binding.CheckRunID > 0 &&
		forwardDigest.MatchString(binding.ZIPDigest) && forwardDigest.MatchString(binding.TarDigest) && imageOK &&
		digest == binding.ImageDigest && slices.Contains(f.scope.GradingImages, binding.GradingImage)
}

func (f *Forward) observeBinding(s *forwardState, p ForwardPermit, body []byte) bool {
	run := s.Runs[f.selectedRun(s)]
	if p.kind == forwardPublisher {
		return f.observePublication(s, p, run, body)
	}
	if s.Publication != nil {
		if s.Origin == nil {
			return false
		}
		run = *s.Origin
	}
	var jobs []forwardJob
	if s.OriginJobs.complete() {
		jobs = s.OriginJobs.Rows
	} else {
		jobs = s.Jobs.Rows
	}
	job := retainedMerge(jobs, p.attempt)
	if job == nil || job.ID != p.id {
		return false
	}
	binding, ok := f.readBinding(forwardLogRecord(body, "ordinary_grade.producer"), run)
	step, artifact, digest := forwardEvaluatedUpload(*job)
	if !ok || binding.Attempt != p.attempt || run.Attempt != p.attempt || binding.WorkflowSHA != run.WorkflowSHA ||
		p.step != step || binding.CheckRunID != f.checkID(job.CheckURL) ||
		binding.ArtifactID != artifact || binding.ZIPDigest != digest || (s.Publication != nil && binding != *s.Publication) {
		return false
	}
	s.Producer = &binding
	return true
}

func (f *Forward) observePublication(s *forwardState, p ForwardPermit, run forwardRunEvidence, body []byte) bool {
	var publication forwardPublication
	raw := forwardLogRecord(body, "ordinary_grade.publication")
	if !decodeForwardRecord(raw, &publication, "mode", "publication_attempt", "experiment_id", "producer", "bucket", "object",
		"generation", "result_sha256") || publication.Mode != "recover" || publication.Attempt != p.attempt ||
		publication.ExperimentID != f.scope.ExperimentID || publication.Bucket != f.scope.CopyBucket ||
		publication.Generation <= 0 || !forwardDigest.MatchString(publication.ResultDigest) {
		return false
	}
	binding, ok := f.readBinding(publication.Producer, run)
	object := fmt.Sprintf("results/%s/%s/%d/%s/%s/run-%d-%d.json", strings.ToLower(f.scope.Repository),
		f.scope.CopyLayout, f.scope.RepositoryID, f.scope.ExperimentID, run.Head, run.ID, binding.Attempt)
	if !ok || binding.Attempt >= run.Attempt || publication.Object != object {
		return false
	}
	for _, job := range s.Jobs.Rows {
		if job.Name == forwardMergeJob && job.conclusion() != "skipped" && job.Attempt > binding.Attempt && job.Attempt < run.Attempt {
			return false
		}
	}
	if retained := retainedMerge(s.Jobs.Rows, binding.Attempt); retained != nil && f.producerStep(*retained, &binding).kind == 0 {
		return false
	}
	s.Publication = &binding
	return true
}
