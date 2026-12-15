package main

import (
	"context"
	"fmt"
	"regexp"
	"sort"
	"strings"
	"time"

	"github.com/sjawhar/envoy/cievidence"
)

var stagingRef = regexp.MustCompile(`^automation/merge-bot/[0-9a-f]{8}-[0-9a-f]{4}-7[0-9a-f]{3}-[89ab][0-9a-f]{3}-[0-9a-f]{12}/[1-9][0-9]*$`)

// A merge-bot staging dispatch runs ci.yaml by workflow_dispatch on the staging ref with
// merge-bot-staging true and the bot's intent, so ci.yaml's run-name titles it
// `merge-bot check <intent>`, and its verdict jobs carry the `(dispatch)` names.
const stagingWorkflow = ".github/workflows/ci.yaml"

var stagingTitle = regexp.MustCompile(`^merge-bot check [0-9a-fA-F]{8}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{12}$`)

// stagingVerdicts are the jobs a staging dispatch must pass, the verdict jobs ci.yaml runs on it,
// by the names it gives them there (workflow-expressions.test.sh, StagingVerdictNames); pr-title
// skips every dispatch. ci-ok (dispatch) is ci.yaml's own verdict over every job the graph route
// started, so no list of other jobs is kept here.
var stagingVerdicts = []string{"ci-ok (dispatch)", "private-names (dispatch)"}

// cacheArtifact names the artifact each test leg of ci.yaml uploads from its leg directory:
// bazel-bep-<job>-<leg>.
const cacheArtifact = "bazel-bep-"

func collectStaging(ctx context.Context, c *apiClient, o options, r *stagingRecord) error {
	r.Repo = o.repo
	r.ExpectedSHA = o.sha
	if err := c.get(ctx, fmt.Sprintf("/repos/%s/actions/runs/%d/attempts/1", o.repo, o.run), &r.Run); err != nil {
		return err
	}
	var latest workflowRun
	if err := c.get(ctx, fmt.Sprintf("/repos/%s/actions/runs/%d", o.repo, o.run), &latest); err != nil {
		return err
	}
	r.LatestAttempt = latest.Attempt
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
	r.Caches = map[string]stagingCache{}
	for _, a := range artifacts {
		if !strings.HasPrefix(a.Name, cacheArtifact) {
			continue
		}
		if _, duplicate := r.Caches[a.Name]; duplicate {
			return fmt.Errorf("run %d has multiple %s artifacts", o.run, a.Name)
		}
		evidence, err := c.cacheEvidence(ctx, o.repo, a)
		if err != nil {
			return err
		}
		r.Caches[a.Name] = evidence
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
	if r.Run.Event != "workflow_dispatch" {
		out.fail("run %d event is %q, not workflow_dispatch", r.Run.ID, r.Run.Event)
	}
	if r.Run.Path != stagingWorkflow {
		out.fail("run %d is of workflow %q, not %s", r.Run.ID, r.Run.Path, stagingWorkflow)
	}
	if !stagingTitle.MatchString(r.Run.DisplayTitle) {
		out.fail("run %d is titled %q, not a merge-bot staging dispatch (merge-bot check <intent>)", r.Run.ID, r.Run.DisplayTitle)
	}
	if !stagingRef.MatchString(r.Run.HeadBranch) {
		out.fail("head_branch %q is not a two-level staging ref", r.Run.HeadBranch)
	}
	if r.Run.HeadSHA == "" {
		out.unread("run %d head_sha is unreadable", r.Run.ID)
	} else if expected != "" && r.Run.HeadSHA != expected {
		out.fail("run head_sha %s differs from staging %s", r.Run.HeadSHA, expected)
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
	for _, name := range stagingVerdicts {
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
	if len(r.Caches) == 0 {
		out.unread("run %d uploaded no %s<job>-<leg> artifact, so its native cache use is unread", r.Run.ID, cacheArtifact)
	}
	// A re-run overwrites a leg's artifact, so the artifacts are attempt 1's only while no later
	// attempt exists.
	if r.LatestAttempt != 1 {
		out.unread("run %d's latest attempt is %d, so its %s artifacts may be a later attempt's", r.Run.ID, r.LatestAttempt, cacheArtifact)
	}
	names := make([]string, 0, len(r.Caches))
	for name := range r.Caches {
		names = append(names, name)
	}
	sort.Strings(names)
	tested := 0
	for _, name := range names {
		evidence := r.Caches[name]
		identity := evidence.Identity
		if identity.RunID != r.Run.ID || r.Run.HeadSHA == "" || identity.HeadSHA != r.Run.HeadSHA {
			out.unread("artifact %s is not this run's: run %d head %q", name, identity.RunID, identity.HeadSHA)
		}
		if evidence.EmptyPart && len(evidence.Invocations) == 0 {
			continue
		}
		tested++
		checkNativeCache(name, evidence.Invocations, &out)
	}
	if len(r.Caches) > 0 && tested == 0 {
		out.unread("run %d's %s artifacts are all empty legs, so its native cache use is unread", r.Run.ID, cacheArtifact)
	}
	return out
}
