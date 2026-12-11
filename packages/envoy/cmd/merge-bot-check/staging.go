package main

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"time"
)

var stagingRef = regexp.MustCompile(`^automation/merge-bot/[0-9a-f]{8}-[0-9a-f]{4}-7[0-9a-f]{3}-[89ab][0-9a-f]{3}-[0-9a-f]{12}/[1-9][0-9]*$`)

const cacheReadLine = "setup-bazel: remote cache bazel-remote"
const stagingScopeLine = "a staging run of automation/merge-bot/"

type planJob struct {
	kind    string
	entries []planEntry
}

func planJobs(p shardPlan) [3]planJob {
	return [3]planJob{{"shard", p.Shard}, {"browser", p.Browser}, {"lint", p.Lint}}
}
func entryJob(kind string, e planEntry) string {
	if kind == "lint" {
		return "lint"
	}
	return kind + " (" + e.Entry + ")"
}
func bazelJob(name string) bool {
	return name == "changes" || name == "browser-report" || name == "lint" || strings.HasPrefix(name, "shard (") || strings.HasPrefix(name, "browser (")
}

func collectStaging(ctx context.Context, c *apiClient, o options, data any) error {
	r := data.(*stagingRecord)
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
	found := false
	for _, a := range artifacts {
		if a.Name == "shard-plan" {
			if found {
				return fmt.Errorf("run %d has multiple shard-plan artifacts", o.run)
			}
			b, err := c.artifactFile(ctx, o.repo, a, "shard-plan.json")
			if err != nil {
				return err
			}
			if err := json.Unmarshal(b, &r.Plan); err != nil {
				return fmt.Errorf("shard-plan: invalid JSON")
			}
			found = true
		}
	}
	if !found {
		return fmt.Errorf("run %d has no shard-plan artifact", o.run)
	}
	var contents struct {
		Encoding string `json:"encoding"`
		Content  string `json:"content"`
	}
	if err := c.get(ctx, "/repos/"+o.repo+"/contents/.github/ci/configurations.json?ref="+url.QueryEscape(r.Run.HeadSHA), &contents); err != nil {
		return err
	}
	if contents.Encoding != "base64" {
		return fmt.Errorf("configurations.json: unsupported contents encoding")
	}
	b, err := base64.StdEncoding.DecodeString(strings.ReplaceAll(contents.Content, "\n", ""))
	if err != nil {
		return fmt.Errorf("configurations.json: invalid base64")
	}
	if err := json.Unmarshal(b, &r.Configurations); err != nil {
		return fmt.Errorf("configurations.json: invalid JSON")
	}
	r.JobLogs = map[string]string{}
	r.JobInvocations = map[string][]cacheInvocation{}
	for _, j := range r.Jobs {
		if bazelJob(j.Name) {
			log, _, err := c.request(ctx, http.MethodGet, fmt.Sprintf("/repos/%s/actions/jobs/%d/logs", o.repo, j.ID), nil)
			if err != nil {
				return err
			}
			r.JobLogs[strconv.FormatInt(j.ID, 10)] = string(log)
			invocations, err := c.jobCacheInvocations(ctx, o.repo, j, artifacts)
			if err != nil {
				return err
			}
			r.JobInvocations[strconv.FormatInt(j.ID, 10)] = invocations
		}
	}
	var uploadRuns []workflowRun
	if err := c.pages(ctx, "/repos/"+o.repo+"/actions/workflows/cache-upload.yaml/runs?head_sha="+url.QueryEscape(r.Run.HeadSHA), "workflow_runs", func(raw json.RawMessage) error {
		var run workflowRun
		if err := json.Unmarshal(raw, &run); err != nil {
			return err
		}
		uploadRuns = append(uploadRuns, run)
		return nil
	}); err != nil {
		return err
	}
	want := fmt.Sprintf("cache upload of run %d attempt 1", o.run)
	for _, run := range uploadRuns {
		if run.DisplayTitle == want {
			if r.Upload.Run.ID != 0 {
				return fmt.Errorf("multiple cache uploads name run %d attempt 1", o.run)
			}
			r.Upload.Run = run
		}
	}
	if r.Upload.Run.ID == 0 {
		return fmt.Errorf("no cache-upload.yaml run named %q", want)
	}
	jobs, err := c.jobs(ctx, o.repo, r.Upload.Run.ID)
	if err != nil {
		return err
	}
	if len(jobs) == 0 {
		return fmt.Errorf("cache upload %d enumerated no jobs", r.Upload.Run.ID)
	}
	for _, j := range jobs {
		b, _, err := c.request(ctx, http.MethodGet, fmt.Sprintf("/repos/%s/actions/jobs/%d/logs", o.repo, j.ID), nil)
		if err != nil {
			return err
		}
		r.Upload.Log += string(b) + "\n"
	}
	return nil
}

func checkStaging(data any, o options) result {
	r := data.(*stagingRecord)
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
	} else if r.Run.Conclusion != "success" {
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
	if r.Plan.Head == "" {
		out.unread("shard-plan head is unreadable")
	} else if r.Plan.Head != r.Run.HeadSHA {
		out.fail("shard-plan head %s differs from head_sha %s", r.Plan.Head, r.Run.HeadSHA)
	}
	if len(r.Configurations.Configurations) == 0 {
		out.unread("configurations.json enumerated no configurations")
	}
	present := map[string]bool{}
	for _, j := range r.Jobs {
		present[j.Name] = true
	}
	required := map[string]bool{}
	for _, name := range []string{"changes", "priority-conflicts", "browser-report", "private-names", "ci-ok"} {
		required[name] = true
		if !present[name] {
			out.fail("missing job %s", name)
		}
	}
	placed := map[string]bool{}
	entries := 0
	for _, jobPlan := range planJobs(r.Plan) {
		for _, entry := range jobPlan.entries {
			entries++
			name := entryJob(jobPlan.kind, entry)
			required[name] = true
			if !present[name] {
				out.fail("missing job %s", name)
			}
			for _, group := range entry.Groups {
				if group.Count > 0 {
					placed[jobPlan.kind+"/"+group.Configuration] = true
				}
			}
		}
	}
	for _, j := range r.Jobs {
		if !required[j.Name] {
			continue
		}
		if j.Status != "completed" || j.Conclusion == "" {
			out.unread("required job %s (%d) is not completed with a conclusion", j.Name, j.ID)
		} else if j.Conclusion != "success" {
			out.fail("required job %s (%d) completed with %s, not success", j.Name, j.ID, j.Conclusion)
		}
	}
	if entries == 0 {
		out.unread("shard-plan enumerated no entries")
	}
	for _, config := range r.Configurations.Configurations {
		patterns := false
		for _, set := range config.PatternSets {
			if len(set.Patterns) > 0 {
				patterns = true
			}
		}
		if patterns && !placed[config.Job+"/"+config.Name] {
			out.fail("shard-plan lacks configuration %s (%s)", config.Name, config.Job)
		}
	}
	for _, j := range r.Jobs {
		if bazelJob(j.Name) {
			log, ok := r.JobLogs[strconv.FormatInt(j.ID, 10)]
			if !ok {
				out.unread("job %s (%d) log is unreadable", j.Name, j.ID)
			} else if !strings.Contains(log, cacheReadLine) {
				out.fail("job %s log has no cache read: %s", j.Name, cacheReadLine)
			}
			checkNativeCache(j, r.JobInvocations[strconv.FormatInt(j.ID, 10)], &out)
		}
	}
	if r.Upload.Run.ID == 0 {
		out.unread("cache upload run is unreadable")
	} else if r.Upload.Run.DisplayTitle != fmt.Sprintf("cache upload of run %d attempt 1", r.Run.ID) {
		out.fail("cache upload does not name run %d attempt 1", r.Run.ID)
	}
	if !strings.Contains(r.Upload.Log, stagingScopeLine) {
		out.fail("cache upload log has no staging scope")
	}
	return out
}
