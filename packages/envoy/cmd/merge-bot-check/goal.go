package main

import (
	"context"
	"encoding/json"
	"fmt"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/mergebot"
	"github.com/sjawhar/envoy/internal/dispatch/mergebot/mergebotgithub"
)

func collectGoal(ctx context.Context, c *apiClient, o options, data any) error {
	r := data.(*goalRecord)
	r.Repo = o.repo
	r.From, _ = time.Parse(time.DateOnly, o.from)
	r.Days = o.days
	end := r.From.AddDate(0, 0, o.days)
	prs, err := c.searchPRs(ctx, o.repo, "is:merged merged:>="+o.from+" merged:<"+end.Format(time.DateOnly))
	if err != nil {
		return err
	}
	start := r.From
	for _, found := range prs {
		pr, err := c.pullRequest(ctx, o.repo, found.Number)
		if err != nil {
			return err
		}
		r.PullRequests = append(r.PullRequests, pr)
		if pr.CreatedAt.Before(start) {
			start = pr.CreatedAt
		}
	}
	if len(r.PullRequests) == 0 {
		return fmt.Errorf("window enumerated no merged pull requests")
	}
	// Include the preceding day: without a group before creation, readiness
	// coverage cannot be proved and the check reports UNKNOWN.
	start = time.Date(start.Year(), start.Month(), start.Day(), 0, 0, 0, 0, time.UTC).AddDate(0, 0, -1)
	var checks []treeCheck
	for day := start; day.Before(end); day = day.AddDate(0, 0, 1) {
		var groups struct {
			Groups []groupRecord `json:"groups"`
		}
		if err := c.dispatchGet(ctx, "groups", o.repo, day.Format(time.DateOnly), &groups); err != nil {
			return err
		}
		r.Groups = append(r.Groups, groups.Groups...)
		for _, g := range groups.Groups {
			if !g.PassAt.IsZero() && (r.FirstGroupAt.IsZero() || g.PassAt.Before(r.FirstGroupAt)) {
				r.FirstGroupAt = g.PassAt
			}
		}
		var staging stagingDay
		if err := c.dispatchGet(ctx, "staging", o.repo, day.Format(time.DateOnly), &staging); err != nil {
			return err
		}
		r.Stagings = append(r.Stagings, staging.Stagings...)
		var treeChecks struct {
			Checks []treeCheck `json:"tree_checks"`
		}
		if err := c.dispatchGet(ctx, "tree-checks", o.repo, day.Format(time.DateOnly), &treeChecks); err != nil {
			return err
		}
		checks = append(checks, treeChecks.Checks...)
	}
	query := "created=" + url.QueryEscape(o.from+".."+end.Add(-time.Second).Format(time.RFC3339))
	if err := c.pages(ctx, "/repos/"+o.repo+"/actions/workflows/ci.yaml/runs?"+query, "workflow_runs", func(raw json.RawMessage) error {
		var run workflowRun
		if err := json.Unmarshal(raw, &run); err != nil {
			return err
		}
		if run.Event == "merge_group" || (run.Event == "push" && stagingRef.MatchString(run.HeadBranch)) {
			r.Runs = append(r.Runs, run)
		}
		return nil
	}); err != nil {
		return err
	}
	publications, err := c.recordPublications(ctx, o.repo)
	if err != nil {
		return err
	}
	seen := map[string]bool{}
	recordBytes := map[int64][]byte{}
	for _, pr := range r.PullRequests {
		var matching []treeCheck
		for _, check := range checks {
			if check.Kind != "merge_group" || (check.Verdict != "tested_tree" && check.Verdict != "runs_ci") {
				continue
			}
			for _, member := range check.Members {
				if member.Number == pr.Number && member.Head == pr.Head {
					matching = append(matching, check)
					break
				}
			}
		}
		if len(matching) != 1 {
			return fmt.Errorf("#%d maps to %d final tree checks", pr.Number, len(matching))
		}
		check := matching[0]
		if seen[check.HeadSHA] {
			continue
		}
		seen[check.HeadSHA] = true
		land := landedRecord{Commit: check.HeadSHA, Check: check}
		for _, member := range check.Members {
			for _, p := range r.PullRequests {
				if p.Number == member.Number && p.MergeCommitSHA == check.HeadSHA && p.MergedAt != nil {
					land.MergedAt = *p.MergedAt
				}
			}
		}
		if land.MergedAt.IsZero() {
			return fmt.Errorf("final group %s has no last member's merge time", check.HeadSHA)
		}
		land.Tree, err = c.tree(ctx, o.repo, land.Commit)
		if err != nil {
			return err
		}
		run, err := evidenceRun(check, r.Stagings)
		if err != nil {
			return err
		}
		land.Evidence, err = c.evidence(ctx, o.repo, run)
		if err != nil {
			return err
		}
		land.EvidenceTree, err = c.tree(ctx, o.repo, land.Evidence.Run.HeadSHA)
		if err != nil {
			return err
		}
		land.Publications = make([]recordPublication, len(publications))
		copy(land.Publications, publications)
		_, err = selectRecordedMain(ctx, o.repo, land.MergedAt, land.Publications, func(ctx context.Context, p mergebotgithub.RecordPublication) ([]byte, error) {
			b, ok := recordBytes[p.ID]
			var err error
			if !ok {
				b, err = c.artifactFile(ctx, o.repo, artifact{ID: p.ID, Name: "main-record", Expired: p.Expired}, "main-record.json")
				if err == nil {
					recordBytes[p.ID] = b
				}
			}
			if err == nil {
				for i := range land.Publications {
					if land.Publications[i].Publication.ID == p.ID {
						land.Publications[i].Data = json.RawMessage(b)
					}
				}
			}
			return b, err
		})
		if err != nil {
			return fmt.Errorf("landed commit %s record: %w", land.Commit, err)
		}
		r.Landed = append(r.Landed, land)
	}
	return nil
}

func (c *apiClient) pullRequest(ctx context.Context, repo string, number int) (pullRequest, error) {
	var raw struct {
		Number         int        `json:"number"`
		NodeID         string     `json:"node_id"`
		CreatedAt      time.Time  `json:"created_at"`
		MergedAt       *time.Time `json:"merged_at"`
		MergeCommitSHA string     `json:"merge_commit_sha"`
		Head           struct {
			SHA string `json:"sha"`
		} `json:"head"`
	}
	err := c.get(ctx, fmt.Sprintf("/repos/%s/pulls/%d", repo, number), &raw)
	return pullRequest{Number: raw.Number, NodeID: raw.NodeID, Head: raw.Head.SHA, CreatedAt: raw.CreatedAt, MergedAt: raw.MergedAt, MergeCommitSHA: raw.MergeCommitSHA}, err
}

func (c *apiClient) recordPublications(ctx context.Context, repo string) ([]recordPublication, error) {
	var publications []recordPublication
	err := c.pages(ctx, "/repos/"+repo+"/actions/artifacts?name=main-record", "artifacts", func(raw json.RawMessage) error {
		var a struct {
			ID          int64     `json:"id"`
			Name        string    `json:"name"`
			Expired     bool      `json:"expired"`
			CreatedAt   time.Time `json:"created_at"`
			WorkflowRun struct {
				ID int64 `json:"id"`
			} `json:"workflow_run"`
		}
		if err := json.Unmarshal(raw, &a); err != nil {
			return err
		}
		if a.Name != "main-record" {
			return nil
		}
		var run workflowRun
		if err := c.get(ctx, fmt.Sprintf("/repos/%s/actions/runs/%d", repo, a.WorkflowRun.ID), &run); err != nil {
			return err
		}
		publications = append(publications, recordPublication{Publication: mergebotgithub.RecordPublication{ID: a.ID, CreatedAt: a.CreatedAt, Workflow: run.Path, Branch: run.HeadBranch, HeadRepository: run.HeadRepository.FullName, Conclusion: run.Conclusion, Expired: a.Expired}})
		return nil
	})
	return publications, err
}

func (c *apiClient) evidence(ctx context.Context, repo string, run int64) (runEvidence, error) {
	var e runEvidence
	if err := c.get(ctx, fmt.Sprintf("/repos/%s/actions/runs/%d/attempts/1", repo, run), &e.Run); err != nil {
		return e, err
	}
	var err error
	e.Jobs, err = c.jobs(ctx, repo, run)
	if err != nil {
		return e, err
	}
	if len(e.Jobs) == 0 {
		return e, fmt.Errorf("evidence run %d enumerated no jobs", run)
	}
	e.FailedTargets = map[string]*mergebot.FailedTargetsFile{}
	var artifacts []artifact
	for _, j := range e.Jobs {
		if j.Conclusion == "success" || j.Conclusion == "neutral" || j.Conclusion == "skipped" || j.Name == "ci-ok" {
			continue
		}
		if artifacts == nil {
			artifacts, err = c.artifacts(ctx, repo, run)
			if err != nil {
				return e, err
			}
			if artifacts == nil {
				artifacts = []artifact{}
			}
		}
		checkID := j.CheckRunURL[strings.LastIndex(j.CheckRunURL, "/")+1:]
		name := mergebot.FailedTargetsArtifactPrefix + checkID
		for _, a := range artifacts {
			if a.Name == name {
				b, err := c.artifactFile(ctx, repo, a, mergebot.FailedTargetsName)
				if err != nil {
					return e, fmt.Errorf("evidence run %d job %s: %w", run, j.Name, err)
				}
				var file mergebot.FailedTargetsFile
				if err := json.Unmarshal(b, &file); err != nil {
					return e, fmt.Errorf("evidence run %d: invalid failed-target file", run)
				}
				e.FailedTargets[strconv.FormatInt(j.ID, 10)] = &file
			}
		}
	}
	return e, nil
}

func evidenceRun(check treeCheck, stagings []stagingRead) (int64, error) {
	if check.Verdict == "runs_ci" && check.CIRun > 0 {
		return check.CIRun, nil
	}
	if check.Verdict == "tested_tree" {
		for _, s := range stagings {
			if s.ID == check.Staging {
				n, run := 0, int64(0)
				for _, push := range s.Pushes {
					if push.N > n {
						n, run = push.N, push.Run
					}
				}
				if run > 0 {
					return run, nil
				}
			}
		}
	}
	return 0, fmt.Errorf("final tree check %s has no exact-tree evidence run", check.HeadSHA)
}

func selectRecordedMain(ctx context.Context, repo string, at time.Time, records []recordPublication, load func(context.Context, mergebotgithub.RecordPublication) ([]byte, error)) (mergebotgithub.MainRecord, error) {
	publications := make([]mergebotgithub.RecordPublication, len(records))
	for i, r := range records {
		publications[i] = r.Publication
	}
	if load == nil {
		load = func(_ context.Context, p mergebotgithub.RecordPublication) ([]byte, error) {
			for _, r := range records {
				if r.Publication.ID == p.ID && len(r.Data) > 0 {
					return r.Data, nil
				}
			}
			return nil, fmt.Errorf("artifact %d has no recorded bytes", p.ID)
		}
	}
	return mergebotgithub.SelectMainRecord(ctx, repo, publications, at, load)
}

func checkGoal(data any, _ options) result {
	r := data.(*goalRecord)
	var out result
	if len(r.PullRequests) == 0 {
		out.unread("window enumerated no merged pull requests")
	}
	if len(r.Groups) == 0 || r.FirstGroupAt.IsZero() {
		out.unread("no recorded groups establish readiness coverage")
	}
	var waits []time.Duration
	bound := map[string]bool{}
	for _, pr := range r.PullRequests {
		if pr.CreatedAt.IsZero() || r.FirstGroupAt.IsZero() || pr.CreatedAt.Before(r.FirstGroupAt) {
			out.unread("#%d was created before the first recorded group", pr.Number)
			continue
		}
		if pr.MergedAt == nil || pr.MergedAt.IsZero() {
			out.unread("#%d merge time is unreadable", pr.Number)
			continue
		}
		var ready time.Time
		for _, g := range r.Groups {
			if g.PassAt.Before(pr.CreatedAt) || g.PassAt.After(*pr.MergedAt) {
				continue
			}
			holds := false
			for _, m := range g.Members {
				if m.Number == pr.Number {
					holds = true
				}
			}
			for _, m := range g.LeftOut {
				if m.Number == pr.Number && m.Reason == "beyond_size" {
					holds = true
				}
			}
			if holds && (ready.IsZero() || g.PassAt.Before(ready)) {
				ready = g.PassAt
			}
		}
		if ready.IsZero() {
			out.unread("#%d has no first ready group", pr.Number)
		} else {
			waits = append(waits, pr.MergedAt.Sub(ready))
		}
		matches := 0
		for _, land := range r.Landed {
			for _, member := range land.Check.Members {
				if member.Number == pr.Number && member.Head == pr.Head {
					matches++
					bound[land.Commit] = true
					break
				}
			}
		}
		if matches != 1 {
			out.unread("#%d maps to %d final tree checks", pr.Number, matches)
		}
	}
	if len(waits) > 0 {
		slices.Sort(waits)
		median := waits[len(waits)/2]
		if len(waits)%2 == 0 {
			median = waits[len(waits)/2-1] + (median-waits[len(waits)/2-1])/2
		}
		if median > 30*time.Minute {
			out.fail("median first-ready-to-merge time %s exceeds 30m", median)
		}
	}
	if len(r.Runs) == 0 {
		out.unread("window enumerated no group runs")
	} else {
		cancelled := 0
		for _, run := range r.Runs {
			if run.Conclusion == "cancelled" {
				cancelled++
			}
			if run.Status != "completed" {
				out.unread("group run %d is incomplete", run.ID)
			}
		}
		if cancelled*5 >= len(r.Runs) {
			out.fail("%d of %d group runs cancelled (at least 20%%)", cancelled, len(r.Runs))
		}
	}
	if len(r.Landed) == 0 {
		out.unread("window enumerated no landed commits")
	}
	for _, land := range r.Landed {
		if !bound[land.Commit] {
			out.unread("landed commit %s has no merged member", land.Commit)
			continue
		}
		check := land.Check
		if check.Kind != "merge_group" || check.HeadSHA != land.Commit || land.Commit == "" || land.MergedAt.IsZero() {
			out.unread("landed commit %s has no final tree check or merge time", land.Commit)
			continue
		}
		run, err := evidenceRun(check, r.Stagings)
		if err != nil || run != land.Evidence.Run.ID || land.Evidence.Run.Status != "completed" || land.Evidence.Run.Attempt != 1 {
			out.unread("landed commit %s exact-tree evidence run is unreadable", land.Commit)
			continue
		}
		if land.Tree == "" || land.EvidenceTree != land.Tree {
			out.unread("landed commit %s evidence tree differs", land.Commit)
			continue
		}
		if check.Verdict == "runs_ci" && land.Evidence.Run.HeadSHA != land.Commit {
			out.unread("landed commit %s CI evidence is for another commit", land.Commit)
			continue
		}
		if check.Verdict == "tested_tree" {
			valid := false
			for _, s := range r.Stagings {
				if s.ID == check.Staging && s.Tree == land.Tree && s.SHA == land.Evidence.Run.HeadSHA {
					valid = true
				}
			}
			if !valid {
				out.unread("landed commit %s staging evidence is not bound to its tree", land.Commit)
				continue
			}
		}
		record, err := selectRecordedMain(context.Background(), r.Repo, land.MergedAt, land.Publications, nil)
		if err != nil {
			out.unread("landed commit %s record: %v", land.Commit, err)
			continue
		}
		if len(land.Evidence.Jobs) == 0 {
			out.unread("landed commit %s evidence enumerated no jobs", land.Commit)
			continue
		}
		for _, j := range land.Evidence.Jobs {
			if j.Conclusion == "success" || j.Conclusion == "neutral" || j.Conclusion == "skipped" || j.Name == "ci-ok" {
				continue
			}
			file := land.Evidence.FailedTargets[strconv.FormatInt(j.ID, 10)]
			if j.Conclusion != "failure" || file == nil || !file.Complete || file.Version != mergebot.FailedTargetsVersion || len(file.Targets) == 0 {
				out.unread("landed commit %s evidence job %s has no complete failed-target file", land.Commit, j.Name)
				continue
			}
			for _, target := range file.Targets {
				if len(target.FailedInputKeys) == 0 {
					out.unread("landed commit %s evidence target %s has no failed input key", land.Commit, target.Label)
					continue
				}
				for _, key := range target.FailedInputKeys {
					if key == "" {
						out.unread("landed commit %s evidence target %s has an empty failed input key", land.Commit, target.Label)
						continue
					}
					known := false
					for _, row := range record.FailingOnMain {
						if row.Target == target.Label && row.InputKey == key {
							known = true
							break
						}
					}
					if !known {
						out.fail("landed commit %s added failed target %s at input key %s", land.Commit, target.Label, key)
					}
				}
			}
		}
	}
	return out
}
