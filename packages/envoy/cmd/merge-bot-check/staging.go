package main

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/sjawhar/envoy/cievidence"
)

var stagingRef = regexp.MustCompile(`^automation/merge-bot/[0-9a-f]{8}-[0-9a-f]{4}-7[0-9a-f]{3}-[89ab][0-9a-f]{3}-[0-9a-f]{12}/[1-9][0-9]*$`)

const cacheReadLine = "setup-bazel: remote cache bazel-remote"

var matrixJob = regexp.MustCompile(`^test-[A-Za-z0-9_-]+ \([1-9][0-9]*\)$`)

func legJob(job, leg string) string {
	return job + " (" + leg + ")"
}

func checkRunID(j job) string {
	id := j.CheckRunURL[strings.LastIndex(j.CheckRunURL, "/")+1:]
	n, err := strconv.ParseInt(id, 10, 64)
	if err != nil || n <= 0 || strconv.FormatInt(n, 10) != id {
		return ""
	}
	return id
}

func collectStaging(ctx context.Context, c *apiClient, o options, r *stagingRecord) error {
	r.Repo = o.repo
	r.ExpectedSHA = o.sha
	if err := c.get(ctx, fmt.Sprintf("/repos/%s/actions/runs/%d/attempts/1", o.repo, o.run), &r.Run); err != nil {
		return err
	}
	if r.ExpectedSHA == "" {
		if r.Run.CreatedAt.IsZero() {
			return fmt.Errorf("run %d has no created_at for the staging lookup", o.run)
		}
		// A run may begin on the day after the staging started.
		for _, day := range []time.Time{r.Run.CreatedAt.Add(-24 * time.Hour), r.Run.CreatedAt} {
			var rows stagingDay
			if err := c.dispatchGet(ctx, "staging", o.repo, day.UTC().Format(time.DateOnly), &rows); err != nil {
				return err
			}
			for _, s := range rows.Stagings {
				for _, push := range s.Pushes {
					if push.Run == o.run {
						if r.ExpectedSHA != "" && r.ExpectedSHA != s.SHA {
							return fmt.Errorf("run %d maps to several staging SHAs", o.run)
						}
						r.ExpectedSHA = s.SHA
					}
				}
			}
		}
		if r.ExpectedSHA == "" {
			return fmt.Errorf("staging whose pushes name run %d was not found", o.run)
		}
	}
	var err error
	r.Jobs, err = c.jobs(ctx, o.repo, o.run)
	if err != nil {
		return err
	}
	if len(r.Jobs) == 0 {
		return fmt.Errorf("run %d enumerated no attempt-1 jobs", o.run)
	}
	artifacts, err := c.artifacts(ctx, o.repo, o.run)
	if err != nil {
		return err
	}
	var selectionArtifact *artifact
	for i := range artifacts {
		if artifacts[i].Name == "ci-targets" {
			if selectionArtifact != nil {
				return fmt.Errorf("run %d has multiple ci-targets artifacts", o.run)
			}
			selectionArtifact = &artifacts[i]
		}
	}
	if selectionArtifact == nil {
		return fmt.Errorf("run %d has no ci-targets artifact", o.run)
	}
	b, err := c.artifactFile(ctx, o.repo, *selectionArtifact, "selection.json")
	if err != nil {
		return err
	}
	if err := json.Unmarshal(b, &r.Selection); err != nil {
		return fmt.Errorf("selection.json: invalid JSON")
	}
	r.JobLogs = map[string]string{}
	r.LegAttempts = map[string]legAttempt{}
	r.JobInvocations = map[string][]cacheInvocation{}
	jobs := make(map[string]job, len(r.Jobs))
	for _, j := range r.Jobs {
		jobs[j.Name] = j
	}
	for name, legs := range r.Selection.Legs {
		for leg, selection := range legs {
			if len(selection.Labels) == 0 {
				continue
			}
			j, ok := jobs[legJob(name, leg)]
			if !ok {
				continue
			}
			log, _, err := c.request(ctx, http.MethodGet, fmt.Sprintf("/repos/%s/actions/jobs/%d/logs", o.repo, j.ID), nil)
			if err != nil {
				return err
			}
			id := strconv.FormatInt(j.ID, 10)
			r.JobLogs[id] = string(log)
			key := name + "-" + leg
			attempt, invocations, err := c.legCacheEvidence(ctx, o.repo, key, artifacts)
			if err != nil {
				return err
			}
			r.LegAttempts[key] = attempt
			r.JobInvocations[id] = invocations
		}
	}
	return nil
}

func checkStaging(r *stagingRecord, o options) result {
	var out result
	if len(r.Jobs) == 0 {
		out.unread("run %d enumerated no attempt-1 jobs", r.Run.ID)
		return out
	}
	expected := r.ExpectedSHA
	if o.sha != "" {
		expected = o.sha
	}
	if expected == "" {
		out.unread("expected staging SHA is unreadable")
	}
	if r.Run.Attempt != 1 {
		out.unread("run %d is not attempt 1", r.Run.ID)
	}
	if r.Run.Status != "completed" || r.Run.Conclusion == "" {
		out.unread("run %d is not completed with a conclusion", r.Run.ID)
	} else if cievidence.Conclusion(r.Run.Conclusion).Class() != cievidence.ClassPass {
		out.fail("run %d completed with %s, not success", r.Run.ID, r.Run.Conclusion)
	}
	if r.Run.Event != "push" {
		out.fail("run %d event is %q, not push", r.Run.ID, r.Run.Event)
	}
	if !stagingRef.MatchString(r.Run.HeadBranch) {
		out.fail("head_branch %q is not a two-level staging ref", r.Run.HeadBranch)
	}
	if r.Run.HeadSHA == "" {
		out.unread("run %d head_sha is unreadable", r.Run.ID)
	} else if expected != "" && r.Run.HeadSHA != expected {
		out.fail("run head_sha %s differs from staging %s", r.Run.HeadSHA, expected)
	}
	selection := r.Selection
	if !selection.Complete {
		out.unread("selection is incomplete")
	}
	if selection.RunAttempt != "1" {
		out.unread("selection is of run attempt %q, not attempt 1", selection.RunAttempt)
	}
	if selection.RunID == "" || r.Run.ID == 0 {
		out.unread("selection or run ID is unreadable")
	} else if selection.RunID != strconv.FormatInt(r.Run.ID, 10) {
		out.fail("selection run_id %s differs from run %d", selection.RunID, r.Run.ID)
	}
	if selection.HeadSHA == "" {
		out.unread("selection head_sha is unreadable")
	} else if r.Run.HeadSHA != "" && selection.HeadSHA != r.Run.HeadSHA {
		out.fail("selection head_sha %s differs from run head %s", selection.HeadSHA, r.Run.HeadSHA)
	}
	if selection.Route == "" {
		out.unread("selection route is unreadable")
	} else if selection.Route != "group" {
		out.fail("selection route %q is not group", selection.Route)
	}
	if len(selection.Legs) == 0 {
		out.unread("selection enumerated no legs")
	}
	present := make(map[string]job, len(r.Jobs))
	for _, j := range r.Jobs {
		if _, duplicate := present[j.Name]; duplicate {
			out.unread("run has duplicate job %s", j.Name)
		}
		present[j.Name] = j
		switch j.Name {
		case "ci-ok", "pr-title", "private-names":
			out.fail("job %s is not a staging job", j.Name)
		}
	}
	required := map[string]bool{
		"targets": true, "pr-title (staging)": true,
		"private-names (staging)": true, "ci-ok (staging)": true,
	}
	for i := 1; i <= 5; i++ {
		required[fmt.Sprintf("envoy-go-legs / envoy-go (leg %d)", i)] = true
	}
	for i := 1; i <= 3; i++ {
		required[fmt.Sprintf("envoy-go-race-docs / envoy-go-race-docs (leg %d)", i)] = true
	}
	selected := map[string]bool{}
	for name, legs := range selection.Legs {
		for leg := range legs {
			jobName := legJob(name, leg)
			selected[jobName] = true
			required[jobName] = true
		}
	}
	for _, j := range r.Jobs {
		if matrixJob.MatchString(j.Name) && !selected[j.Name] {
			out.fail("job %s has no selection leg", j.Name)
		}
	}
	for name := range required {
		j, ok := present[name]
		if !ok {
			out.fail("missing job %s", name)
			continue
		}
		if j.Status != "completed" || j.Conclusion == "" {
			out.unread("required job %s (%d) is not completed with a conclusion", j.Name, j.ID)
		} else if cievidence.Conclusion(j.Conclusion).Class() != cievidence.ClassPass {
			out.fail("required job %s (%d) completed with %s, not success", j.Name, j.ID, j.Conclusion)
		}
	}
	for name, legs := range selection.Legs {
		for leg, selectedLeg := range legs {
			if selectedLeg.Labels == nil {
				out.unread("leg %s labels are unreadable", legJob(name, leg))
				continue
			}
			if len(selectedLeg.Labels) == 0 {
				continue
			}
			j, ok := present[legJob(name, leg)]
			if !ok {
				continue
			}
			id := strconv.FormatInt(j.ID, 10)
			log, ok := r.JobLogs[id]
			if !ok {
				out.unread("job %s (%d) log is unreadable", j.Name, j.ID)
			} else if !strings.Contains(log, cacheReadLine) {
				out.fail("job %s log has no cache read: %s", j.Name, cacheReadLine)
			}
			key := name + "-" + leg
			attempt, ok := r.LegAttempts[key]
			checkID := checkRunID(j)
			if !ok || checkID == "" || attempt.RunID != strconv.FormatInt(r.Run.ID, 10) ||
				attempt.RunAttempt != "1" || attempt.Job != name || attempt.Leg != leg ||
				attempt.CheckRunID != checkID || attempt.HeadSHA != r.Run.HeadSHA || r.Run.HeadSHA == "" {
				out.unread("leg %s attempt identity is missing or replaced", key)
			}
			checkNativeCache(j, r.JobInvocations[id], &out)
		}
	}
	return out
}
