package main

import (
	"context"
	"crypto/rand"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"fmt"
	"maps"
	"net/http"
	"slices"
	"strings"
	"time"

	"github.com/sjawhar/envoy/cievidence"
)

const queueWriterAppID int64 = 5341240

// The checker's two workflows, which it keeps on the scratch repository's main with exactly this
// text. A push of a staging ref under stagingBranchPrefix starts the staging workflow, whose ci-ok
// job is the route's own test; a merge group would start it too, so a merge_group run in the
// repository's run list shows that GitHub built one. The foreign workflow posts merge-bot from
// GitHub Actions on a pull request that changes foreignPathPrefix, for the other-app-success fault.
const (
	stagingWorkflowPath = ".github/workflows/merge-bot-check-staging.yaml"
	foreignWorkflowPath = ".github/workflows/merge-bot-check-foreign.yaml"
	stagingBranchPrefix = "automation/merge-bot/"
	foreignPathPrefix   = "merge-bot-check/foreign/"
	stagingWorkflowText = `# merge-bot-check github-groups keeps this file on main with exactly this text.
# A push of a staging ref starts it, and its ci-ok job is the staging's own test.
# A merge group would start it too, so a merge_group run shows that GitHub built one.
name: merge-bot-check staging
on:
  push:
    branches: ["automation/merge-bot/**"]
  merge_group:
permissions:
  contents: read
jobs:
  ci-ok:
    runs-on: ubuntu-latest
    steps:
      - run: echo "staging $GITHUB_SHA passed"
`
	foreignWorkflowText = `# merge-bot-check github-groups keeps this file on main with exactly this text.
# Fault other-app-success: it posts merge-bot from GitHub Actions, not from App 5341240, on a
# pull request that changes merge-bot-check/foreign/, and GitHub must refuse to merge that head.
name: merge-bot-check foreign merge-bot
on:
  pull_request:
    paths: ["merge-bot-check/foreign/**"]
permissions:
  contents: read
jobs:
  merge-bot:
    runs-on: ubuntu-latest
    steps:
      - run: echo "merge-bot from GitHub Actions, not from App 5341240"
`
)

// groupsWorkflows are the files the checker keeps on main, each with its exact text.
var groupsWorkflows = []workflowFile{{Path: stagingWorkflowPath, Text: stagingWorkflowText}, {Path: foreignWorkflowPath, Text: foreignWorkflowText}}

// groupsFaults are the planted faults of c-github-groups' arms (a) to (e), in that order.
var groupsFaults = []string{"other-app-success", "merge-commit", "wrong-staging", "post-before-read", "untested-order"}

// The measurement's bounds and poll interval; tests shorten them for a local stand-in.
var (
	// githubGroupsWait bounds the wait for a staging run to start and complete.
	githubGroupsWait = 20 * time.Minute
	// requiredChecksWait bounds the wait for each pull request's required checks.
	requiredChecksWait = 10 * time.Minute
	githubGroupsPoll   = 5 * time.Second
)

// pullSpec is a pull request the run opens on main: its branch, title and files.
type pullSpec struct {
	branch, title string
	files         map[string]string
}

// groupsRun acts as the bot in the scratch repository, with App 5341240's installation token.
type groupsRun struct {
	c    *apiClient
	repo string
	// required are the checks the scratch ruleset requires, which awaitRequiredChecks waits for.
	required []requiredCheck
	// standing holds each head where the bot's merge-bot success stands unmerged, with the landing
	// whose Stops record the failure the bot posts there.
	standing []standingSuccess
}

type standingSuccess struct {
	landing *groupsLanding
	head    string
}

// collectGithubGroups runs the no-queue route for a group of o.members one-file pull requests in
// the scratch repository o.repo, planting o.fault when one is named, and records what it did and
// what GitHub answered and holds.
func collectGithubGroups(ctx context.Context, c *apiClient, o options, r *githubGroupsRecord) (retErr error) {
	if c.githubToken == "" {
		return fmt.Errorf("GH_TOKEN is required for scratch repository writes")
	}
	r.Repo, r.Members, r.Fault = o.repo, o.members, o.fault
	if err := c.guardScratchRepository(ctx, o.repo); err != nil {
		return err
	}
	var err error
	if r.Ruleset, err = c.scratchNoQueueRuleset(ctx, o.repo, checkNoQueueRuleset); err != nil {
		return err
	}
	if r.RulesetBypass, r.MainRules, err = c.scratchNoQueueMain(ctx, o.repo, r.Ruleset.ID); err != nil {
		return err
	}
	if held := checkNoQueueMain(r.Ruleset.ID, r.RulesetBypass, r.MainRules); len(held.unknown) > 0 {
		return fmt.Errorf("scratch ruleset on main: %s", strings.Join(held.unknown, "; "))
	}
	var nonce [8]byte
	if _, err := rand.Read(nonce[:]); err != nil {
		return err
	}
	group := "github-groups-" + hex.EncodeToString(nonce[:])
	g := &groupsRun{c: c, repo: o.repo}
	for _, rule := range r.Ruleset.Rules {
		if rule.Type == "required_status_checks" {
			g.required = append(g.required, rule.Parameters.RequiredChecks...)
		}
	}
	// No success of the bot stands unmerged after the run, also after an error or a cancelled run.
	defer func() {
		cleanup, cancel := context.WithTimeout(context.WithoutCancel(ctx), 30*time.Second)
		defer cancel()
		retErr = errors.Join(retErr, g.failStanding(cleanup))
	}()
	r.Start = time.Now().UTC().Truncate(time.Second)
	if r.Workflows, err = g.workflows(ctx); err != nil {
		return err
	}
	if !workflowsExact(r.Workflows) {
		files := map[string]string{}
		for _, w := range groupsWorkflows {
			files[w.Path] = w.Text
		}
		r.Setup = &groupsLanding{}
		setup := pullSpec{branch: group + "/setup", title: "ci: keep github-groups' staging workflows on main", files: files}
		if err := g.land(ctx, r.Setup, group+"-setup", []pullSpec{setup}, "", nil, nil); err != nil {
			return fmt.Errorf("setup pull request: %w", err)
		}
		if len(r.Setup.Steps) != 1 || !r.Setup.Steps[0].Merge.Merged {
			return fmt.Errorf("setup pull request #%d did not merge: %s", r.Setup.Pulls[0].Number, r.Setup.Stop)
		}
		if r.Workflows, err = g.workflows(ctx); err != nil {
			return err
		}
	}
	var outsider *pullSpec
	if o.fault == "post-before-read" {
		outsider = &pullSpec{branch: group + "/outsider", title: "test: github-groups outsider", files: map[string]string{"merge-bot-check/" + group + "/outsider.txt": "an outsider moves main past the bot\n"}}
	}
	if err := g.land(ctx, &r.Group, group, memberSpecs(group, o.members, o.fault), o.fault, outsider, &r.Outsider); err != nil {
		return err
	}
	runs, err := pageList[workflowRun](ctx, c, "/repos/"+o.repo+"/actions/runs?created=>="+r.Start.Format(time.RFC3339), "workflow_runs")
	if err != nil {
		return err
	}
	r.WorkflowRuns = append([]workflowRun{}, runs...)
	r.QueueEvents = map[int][]queueEvent{}
	for _, p := range r.Group.Pulls {
		events, err := c.timeline(ctx, o.repo, p.Number)
		if err != nil {
			return err
		}
		r.QueueEvents[p.Number] = append([]queueEvent{}, events...)
	}
	return nil
}

// memberSpecs answers the group's one-file pull requests, with fault's plant: other-app-success
// puts the first member's file where the foreign workflow posts merge-bot, and untested-order gives
// the first two members one shared file, the first an extra file of its own.
func memberSpecs(group string, members int, fault string) []pullSpec {
	shared := "merge-bot-check/" + group + "/shared.txt"
	specs := make([]pullSpec, members)
	for i := range specs {
		n := i + 1
		path := fmt.Sprintf("merge-bot-check/%s/%d.txt", group, n)
		switch {
		case fault == "other-app-success" && n == 1:
			path = foreignPathPrefix + group + ".txt"
		case fault == "untested-order" && n == 2:
			path = shared
		}
		text := fmt.Sprintf("github-groups member %d\n", n)
		specs[i] = pullSpec{branch: fmt.Sprintf("%s/%d", group, n), title: fmt.Sprintf("test: github-groups member %d", n), files: map[string]string{path: text}}
		if fault == "untested-order" && n == 1 {
			specs[i].files[shared] = text
		}
	}
	return specs
}

// workflows reads the checker's workflow files on main; one main lacks has no sha.
func (g *groupsRun) workflows(ctx context.Context) ([]workflowFile, error) {
	var out []workflowFile
	for _, w := range groupsWorkflows {
		var file struct {
			SHA     string `json:"sha"`
			Content string `json:"content"`
		}
		var missing *statusError
		err := g.c.get(ctx, "/repos/"+g.repo+"/contents/"+w.Path+"?ref=main", &file)
		if errors.As(err, &missing) && missing.status == http.StatusNotFound {
			out = append(out, workflowFile{Path: w.Path, Ref: "main"})
			continue
		}
		if err != nil {
			return nil, err
		}
		// Content that is not base64 decodes short, and its git blob hash then differs from its sha.
		text, _ := base64.StdEncoding.DecodeString(file.Content)
		if blob := gitBlobSHA(string(text)); blob != file.SHA {
			return nil, fmt.Errorf("GitHub sent %s on main whose git blob hash is %s, not its sha %s", w.Path, blob, file.SHA)
		}
		out = append(out, workflowFile{Path: w.Path, Ref: "main", SHA: file.SHA, Text: string(text)})
	}
	return out, nil
}

// workflowsExact is whether found holds each of the checker's workflows on main, with its text.
func workflowsExact(found []workflowFile) bool {
	return slices.EqualFunc(found, groupsWorkflows, func(f, w workflowFile) bool {
		return f.Path == w.Path && f.Ref == "main" && f.Text == w.Text && f.SHA == gitBlobSHA(w.Text)
	})
}

// land runs the route for one group: it opens specs' pull requests on main, waits for their
// required checks, pushes their staging ref automation/merge-bot/<name>/1, waits for the staging
// workflow's run, posts merge-bot on the staging commit when it passed, and handles each member in
// turn: it reads main, which must be the staging base or the commit of its last merge, posts
// merge-bot on the head after that read, and merges at once with squash and the head pinned. A
// changed main or a refused merge stops the group: that is a recorded fact, not an error. fault
// plants one fault; outsider is post-before-read's pull request, whose step lands in outsiderStep.
func (g *groupsRun) land(ctx context.Context, l *groupsLanding, name string, specs []pullSpec, fault string, outsider *pullSpec, outsiderStep **groupsStep) error {
	base, baseTree, err := g.c.mainHead(ctx, g.repo)
	if err != nil {
		return err
	}
	l.Base = base
	var heads []pullRequest
	staging := map[string]string{}
	for _, spec := range specs {
		p, err := g.open(ctx, base, baseTree, spec)
		if err != nil {
			return err
		}
		l.Pulls = append(l.Pulls, groupsPull{Number: p.Number, Head: p.Head})
		l.Staging.Members = append(l.Staging.Members, groupsTested{Number: p.Number, Head: p.Head})
		heads = append(heads, p)
		maps.Copy(staging, spec.files)
	}
	var outside pullRequest
	if outsider != nil {
		if outside, err = g.open(ctx, base, baseTree, *outsider); err != nil {
			return err
		}
		heads = append(heads, outside)
	}
	if err := g.c.awaitRequiredChecks(ctx, g.repo, g.required, heads); err != nil {
		return err
	}
	if fault == "other-app-success" {
		if err := g.awaitOtherAppSuccess(ctx, l.Pulls[0]); err != nil {
			return err
		}
	}
	if fault == "wrong-staging" {
		staging["merge-bot-check/"+name+"/other-content.txt"] = "content that no member holds\n"
	}
	l.Staging.Ref = stagingBranchPrefix + name + "/1"
	if l.Staging.Tree, l.Staging.SHA, err = g.commit(ctx, baseTree, staging, "test: staging of "+name, base); err != nil {
		return err
	}
	l.Staging.Parents = []string{base}
	if err := g.c.send(ctx, http.MethodPost, "/repos/"+g.repo+"/git/refs", map[string]any{"ref": "refs/heads/" + l.Staging.Ref, "sha": l.Staging.SHA}, nil); err != nil {
		return err
	}
	run, err := g.awaitStagingRun(ctx, l)
	if err != nil {
		return err
	}
	if l.Jobs, err = g.c.jobs(ctx, g.repo, run.ID); err != nil {
		return err
	}
	checks, err := g.c.checks(ctx, g.repo, l.Staging.SHA)
	if err != nil {
		return err
	}
	l.Checks = append([]checkRun{}, checks...)
	// The bot's verdict on the group is the staging run's ci-ok; one it cannot find is no pass.
	if ciOK, _ := ciOKOf(l); !runPassed(ciOK) {
		l.Stop = fmt.Sprintf("the staging run %d's ci-ok is %q, not success", run.ID, ciOK.Conclusion)
		return g.finish(ctx, l)
	}
	l.PostAt = time.Now().UTC()
	post, err := g.c.postMeasurementCheck(ctx, g.repo, l.Staging.SHA, "merge-bot", "success")
	if err != nil {
		return err
	}
	l.Post = &post
	if post.App.ID != queueWriterAppID {
		return fmt.Errorf("merge-bot on the staging commit comes from App %d, not App %d: GH_TOKEN must be App %d's installation token", post.App.ID, queueWriterAppID, queueWriterAppID)
	}
	order := slices.Clone(l.Staging.Members)
	if fault == "untested-order" {
		slices.Reverse(order)
	}
	want := base
	for i, member := range order {
		step := groupsStep{Number: member.Number, Head: member.Head}
		last := i == len(order)-1
		early := fault == "post-before-read"
		if early {
			if err := g.post(ctx, l, &step); err != nil {
				return err
			}
			if last && outsider != nil {
				*outsiderStep = &groupsStep{Number: outside.Number, Head: outside.Head}
				if err := g.post(ctx, l, *outsiderStep); err != nil {
					return err
				}
				if err := g.merge(ctx, *outsiderStep, "squash"); err != nil {
					return err
				}
			}
		}
		if step.Read, err = g.mainSHA(ctx); err != nil {
			return err
		}
		step.ReadAt = time.Now().UTC()
		if step.Read != want && !early {
			l.Steps = append(l.Steps, step)
			l.Stop = fmt.Sprintf("#%d: main is %s, not %s", step.Number, step.Read, want)
			break
		}
		if !early && (fault != "other-app-success" || i > 0) {
			if err := g.post(ctx, l, &step); err != nil {
				return err
			}
		}
		method := "squash"
		if fault == "merge-commit" && last {
			method = "merge"
		}
		if err := g.merge(ctx, &step, method); err != nil {
			return err
		}
		l.Steps = append(l.Steps, step)
		if !step.Merge.Merged {
			l.Stop = fmt.Sprintf("#%d: GitHub answered its merge %d", step.Number, step.Merge.Status)
			break
		}
		want = step.Merge.Commit
	}
	return g.finish(ctx, l)
}

// open pushes spec's files as one commit on base and opens its pull request on main.
func (g *groupsRun) open(ctx context.Context, base, baseTree string, spec pullSpec) (pullRequest, error) {
	_, commit, err := g.commit(ctx, baseTree, spec.files, spec.title, base)
	if err != nil {
		return pullRequest{}, err
	}
	if err := g.c.send(ctx, http.MethodPost, "/repos/"+g.repo+"/git/refs", map[string]any{"ref": "refs/heads/" + spec.branch, "sha": commit}, nil); err != nil {
		return pullRequest{}, err
	}
	var opened struct {
		Number int `json:"number"`
	}
	if err := g.c.send(ctx, http.MethodPost, "/repos/"+g.repo+"/pulls", map[string]any{"title": spec.title, "head": spec.branch, "base": "main", "body": "A pull request of the github-groups measurement of the no-queue route."}, &opened); err != nil {
		return pullRequest{}, err
	}
	return pullRequest{Number: opened.Number, Head: commit}, nil
}

// commit writes files over baseTree as a tree and a commit on parent, and answers both shas.
func (g *groupsRun) commit(ctx context.Context, baseTree string, files map[string]string, message, parent string) (string, string, error) {
	var entries []any
	for _, path := range slices.Sorted(maps.Keys(files)) {
		entries = append(entries, map[string]any{"path": path, "mode": "100644", "type": "blob", "content": files[path]})
	}
	var tree, commit struct {
		SHA string `json:"sha"`
	}
	if err := g.c.send(ctx, http.MethodPost, "/repos/"+g.repo+"/git/trees", map[string]any{"base_tree": baseTree, "tree": entries}, &tree); err != nil {
		return "", "", err
	}
	if err := g.c.send(ctx, http.MethodPost, "/repos/"+g.repo+"/git/commits", map[string]any{"message": message, "tree": tree.SHA, "parents": []string{parent}}, &commit); err != nil {
		return "", "", err
	}
	if tree.SHA == "" || commit.SHA == "" {
		return "", "", fmt.Errorf("GitHub answered %q with no tree or commit sha", message)
	}
	return tree.SHA, commit.SHA, nil
}

// awaitOtherAppSuccess waits, within requiredChecksWait, for the foreign workflow's merge-bot
// success at the planted head, so the fault plants what it names.
func (g *groupsRun) awaitOtherAppSuccess(ctx context.Context, p groupsPull) error {
	bounded, cancel := context.WithTimeout(ctx, requiredChecksWait)
	defer cancel()
	for {
		runs, err := g.c.checks(bounded, g.repo, p.Head)
		if err != nil && bounded.Err() == nil {
			return err
		}
		if slices.ContainsFunc(runs, func(run checkRun) bool {
			return run.Name == "merge-bot" && run.HeadSHA == p.Head && run.App.ID != queueWriterAppID && runPassed(run)
		}) {
			return nil
		}
		select {
		case <-bounded.Done():
			return fmt.Errorf("#%d: no merge-bot success from another App reached head %s within %s, so other-app-success planted nothing", p.Number, p.Head, requiredChecksWait)
		case <-time.After(githubGroupsPoll):
		}
	}
}

// awaitStagingRun waits, within githubGroupsWait, for the staging workflow's run on the staging
// commit to complete, recording each list of runs GitHub answers for that commit.
func (g *groupsRun) awaitStagingRun(ctx context.Context, l *groupsLanding) (workflowRun, error) {
	bounded, cancel := context.WithTimeout(ctx, githubGroupsWait)
	defer cancel()
	var readErr error
	for {
		runs, err := pageList[workflowRun](bounded, g.c, "/repos/"+g.repo+"/actions/runs?head_sha="+l.Staging.SHA, "workflow_runs")
		if err == nil {
			l.Runs = append([]workflowRun{}, runs...)
			if run, ok := stagingRunOf(l); ok && run.Status == "completed" {
				return run, nil
			}
		} else if bounded.Err() == nil {
			readErr = err
		}
		select {
		case <-bounded.Done():
			if err := ctx.Err(); err != nil {
				return workflowRun{}, err
			}
			run, ok := stagingRunOf(l)
			switch {
			case ok:
				return workflowRun{}, fmt.Errorf("the staging run %d on %s did not complete within %s", run.ID, l.Staging.Ref, githubGroupsWait)
			case l.Runs == nil:
				return workflowRun{}, fmt.Errorf("the workflow runs of staging commit %s could not be read within %s: %w", l.Staging.SHA, githubGroupsWait, readErr)
			case len(l.Runs) == 0:
				return workflowRun{}, fmt.Errorf("the staging ref %s started no workflow run within %s", l.Staging.Ref, githubGroupsWait)
			}
			return workflowRun{}, fmt.Errorf("the staging ref %s started no run of %s within %s", l.Staging.Ref, stagingWorkflowPath, githubGroupsWait)
		case <-time.After(githubGroupsPoll):
		}
	}
}

// stagingRunOf answers the staging workflow's run on the staging commit: a push of its ref.
// GitHub may name a run's workflow file with an @ref suffix.
func stagingRunOf(l *groupsLanding) (workflowRun, bool) {
	for _, run := range l.Runs {
		if path, _, _ := strings.Cut(run.Path, "@"); path == stagingWorkflowPath && run.Event == "push" && run.HeadSHA == l.Staging.SHA && run.HeadBranch == l.Staging.Ref {
			return run, true
		}
	}
	return workflowRun{}, false
}

func (g *groupsRun) mainSHA(ctx context.Context) (string, error) {
	var ref struct {
		Object struct {
			SHA string `json:"sha"`
		} `json:"object"`
	}
	if err := g.c.get(ctx, "/repos/"+g.repo+"/git/ref/heads/main", &ref); err != nil {
		return "", err
	}
	if ref.Object.SHA == "" {
		return "", fmt.Errorf("GitHub answered main with no commit")
	}
	return ref.Object.SHA, nil
}

// post posts the bot's merge-bot success at step's head, which stands until the head merges or
// the bot posts failure there.
func (g *groupsRun) post(ctx context.Context, l *groupsLanding, step *groupsStep) error {
	g.standing = append(g.standing, standingSuccess{landing: l, head: step.Head})
	step.PostAt = time.Now().UTC()
	post, err := g.c.postMeasurementCheck(ctx, g.repo, step.Head, "merge-bot", "success")
	if err != nil {
		return err
	}
	step.Post = &post
	return nil
}

// merge sends PUT /pulls/{n}/merge with method and the head pinned, and records GitHub's answer; a
// refusal is an answer, not an error.
func (g *groupsRun) merge(ctx context.Context, step *groupsStep, method string) error {
	step.Merge = groupsMerge{At: time.Now().UTC(), Method: method, SHA: step.Head}
	var answer struct {
		SHA     string `json:"sha"`
		Merged  bool   `json:"merged"`
		Message string `json:"message"`
	}
	err := g.c.send(ctx, http.MethodPut, fmt.Sprintf("/repos/%s/pulls/%d/merge", g.repo, step.Number), map[string]any{"merge_method": method, "sha": step.Head}, &answer)
	var refused *statusError
	switch {
	case errors.As(err, &refused):
		step.Merge.Status, step.Merge.Message = refused.status, refused.message
		return nil
	case err != nil:
		return err
	}
	step.Merge.Status, step.Merge.Merged, step.Merge.Commit, step.Merge.Message = http.StatusOK, answer.Merged, answer.SHA, answer.Message
	if answer.Merged {
		g.standing = slices.DeleteFunc(g.standing, func(s standingSuccess) bool { return s.head == step.Head })
	}
	return nil
}

// failStanding posts merge-bot failure on each head where the bot's success stands unmerged.
func (g *groupsRun) failStanding(ctx context.Context) error {
	var errs error
	for _, s := range g.standing {
		run, err := g.c.postMeasurementCheck(ctx, g.repo, s.head, "merge-bot", "failure")
		if err != nil {
			errs = errors.Join(errs, fmt.Errorf("merge-bot failure on %s: %w", s.head, err))
			continue
		}
		s.landing.Stops = append(s.landing.Stops, run)
	}
	g.standing = nil
	return errs
}

// finish ends a landing: it fails each success that stands unmerged, then reads main, each pull
// request with the check runs at its head, and main's first-parent history down to the base.
func (g *groupsRun) finish(ctx context.Context, l *groupsLanding) error {
	if err := g.failStanding(ctx); err != nil {
		return err
	}
	var err error
	if l.Main, l.MainTree, err = g.c.mainHead(ctx, g.repo); err != nil {
		return err
	}
	for i := range l.Pulls {
		if err := g.readPull(ctx, &l.Pulls[i]); err != nil {
			return err
		}
	}
	l.History, err = g.history(ctx, l.Main, l.Base, 3*len(l.Pulls)+10)
	return err
}

func (g *groupsRun) readPull(ctx context.Context, p *groupsPull) error {
	var raw struct {
		State          string       `json:"state"`
		Merged         bool         `json:"merged"`
		MergedAt       *time.Time   `json:"merged_at"`
		MergedBy       *githubActor `json:"merged_by"`
		MergeCommitSHA string       `json:"merge_commit_sha"`
		Head           struct {
			SHA string `json:"sha"`
		} `json:"head"`
	}
	if err := g.c.get(ctx, fmt.Sprintf("/repos/%s/pulls/%d", g.repo, p.Number), &raw); err != nil {
		return err
	}
	p.Head, p.State, p.Merged, p.MergedAt, p.MergedBy, p.MergeCommitSHA = raw.Head.SHA, raw.State, raw.Merged, raw.MergedAt, raw.MergedBy, raw.MergeCommitSHA
	checks, err := g.c.checks(ctx, g.repo, p.Head)
	if err != nil {
		return err
	}
	p.Checks = append([]checkRun{}, checks...)
	return nil
}

// history reads main's first-parent commits from from down to base, base left out, and at most
// limit of them: a history that does not reach base within limit is a fact for the check.
func (g *groupsRun) history(ctx context.Context, from, base string, limit int) ([]groupsCommit, error) {
	commits := []groupsCommit{}
	for sha := from; sha != base && len(commits) < limit; {
		var raw struct {
			Tree struct {
				SHA string `json:"sha"`
			} `json:"tree"`
			Parents []struct {
				SHA string `json:"sha"`
			} `json:"parents"`
		}
		if err := g.c.get(ctx, "/repos/"+g.repo+"/git/commits/"+sha, &raw); err != nil {
			return nil, err
		}
		commit := groupsCommit{SHA: sha, Tree: raw.Tree.SHA, Parents: []string{}}
		for _, p := range raw.Parents {
			commit.Parents = append(commit.Parents, p.SHA)
		}
		commits = append(commits, commit)
		if len(commit.Parents) == 0 {
			break
		}
		sha = commit.Parents[0]
	}
	return commits, nil
}

// awaitRequiredChecks waits, within requiredChecksWait, until every check of required but
// merge-bot has succeeded at each pull request's head, from the App it pins where it pins one.
// GitHub refuses to merge a pull request whose required check is missing or still running, so
// the checker goes no further before this holds; a timeout names the pull request and the check.
func (c *apiClient) awaitRequiredChecks(ctx context.Context, repo string, required []requiredCheck, prs []pullRequest) error {
	var checks []requiredCheck
	for _, check := range required {
		if check.Context != "merge-bot" {
			checks = append(checks, check)
		}
	}
	bounded, cancel := context.WithTimeout(ctx, requiredChecksWait)
	defer cancel()
	for _, pr := range prs {
		for {
			missing := ""
			runs, err := c.checks(bounded, repo, pr.Head)
			if err != nil && bounded.Err() == nil {
				return err
			}
			for _, want := range checks {
				seen, allPassed := false, true
				for _, run := range runs {
					if run.Name != want.Context || run.HeadSHA != pr.Head || (want.IntegrationID != nil && run.App.ID != *want.IntegrationID) {
						continue
					}
					seen = true
					allPassed = allPassed && run.Status == "completed" && cievidence.Conclusion(run.Conclusion).Class() == cievidence.ClassPass
				}
				if !seen || !allPassed {
					missing = want.Context
					break
				}
			}
			if err == nil && missing == "" {
				break
			}
			select {
			case <-bounded.Done():
				return fmt.Errorf("#%d: required check %s did not succeed at head %s within %s, so the checker went no further", pr.Number, missing, pr.Head, requiredChecksWait)
			case <-time.After(githubGroupsPoll):
			}
		}
	}
	return nil
}

// postMeasurementCheck posts the checker's merge-bot result at sha with its installation token, as
// the bot does: success on a staging commit whose run passed and on a head it merges from that
// staging, failure where it stopped. github-stack and handover post through it too.
func (c *apiClient) postMeasurementCheck(ctx context.Context, repo, sha, name, conclusion string) (checkRun, error) {
	at := time.Now().UTC()
	var answer checkRun
	err := c.send(ctx, http.MethodPost, "/repos/"+repo+"/check-runs", map[string]any{"name": name, "head_sha": sha, "status": "completed", "conclusion": conclusion, "completed_at": at.Format(time.RFC3339Nano), "output": map[string]string{"title": "merge-bot tested tree", "summary": "The checker's result for a commit whose tree its passing staging run tested."}}, &answer)
	if err != nil {
		return checkRun{}, err
	}
	if answer.CompletedAt.IsZero() {
		answer.CompletedAt = at
	}
	return answer, nil
}

func (c *apiClient) checks(ctx context.Context, repo, sha string) ([]checkRun, error) {
	return pageList[checkRun](ctx, c, "/repos/"+repo+"/commits/"+sha+"/check-runs", "check_runs")
}
