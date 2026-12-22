package api

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"slices"
	"strconv"
	"strings"

	"github.com/google/go-github/v93/github"
	"gopkg.in/yaml.v3"

	"github.com/sjawhar/envoy/commitid"
	"github.com/sjawhar/envoy/githubrate"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/architecture/notes"
	"github.com/sjawhar/envoy/internal/dispatch/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/githubapp"
	"github.com/sjawhar/envoy/internal/dispatch/processes"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
)

// resolveCIResult reads GitHub outside the result transaction. Its answer belongs to this
// resolution alone: a retry that finds different check words must prove absence again.
func (s *server) resolveCIResult(ctx context.Context, check resolvedCheck, sha string) (checkResolution, error) {
	resolution := check.checkResolution
	ci, err := isCIResultCheck(ctx, s.deps.Store.Pool, check)
	if err != nil || !ci {
		return resolution, err
	}
	repo, err := s.repositoryWithoutJob(ctx, check.IssueKey, check.Attributes, sha)
	if err != nil {
		return resolution, err
	}
	if repo == "" {
		return resolution, ciResultRefusal(check.BlockID, check.Attributes.CICheck)
	}
	// Older servers would see this row as an ordinary record and remove ci_check on settlement.
	live, err := processes.Live(ctx, s.deps.Store.Pool)
	if err != nil {
		return resolution, err
	}
	for _, process := range live {
		if process.Commit != s.deps.BuildCommit {
			return resolution, errorf(apicode.CheckProvedByCI,
				"check %s: record the result after the Dispatch update finishes; another build still reads every recorded result as overriding ci_check", check.BlockID)
		}
	}
	resolution.ciAbsentRepo = repo
	return resolution, nil
}

// A job not visible in the check-run list may still be waiting on a dependency. Require
// positive Actions evidence and the committed job inventory, including the test merge tree
// used by pull_request and the base tree used by pull_request_target. No read of a moving ref
// establishes absence for the tested head.
func (s *server) repositoryWithoutJob(ctx context.Context, issue string, attributes docs.CheckAttributes, sha string) (string, error) {
	if s.deps.GitHub == nil {
		return "", nil
	}
	ctx, cancel := s.ciReadBound(githubrate.WithCaller(ctx, resultsCaller))
	defer cancel()
	heads, err := s.deps.Attributor.HeadsAttributedTo(ctx, s.deps.Store.Pool, issue, delivery.HeadAnswers{})
	if err != nil {
		return "", err
	}
	scope := ciRepoScopeOf(attributes.CIRepo)
	var repo string
	var pulls []int
	for _, head := range heads {
		key := ciRepoScopeOf(head.Repo)
		if !head.Open || head.HeadSHA != sha || (scope != "" && scope != key) {
			continue
		}
		if repo != "" && repo != key {
			return "", nil
		}
		repo = key
		if !slices.Contains(pulls, head.Number) {
			pulls = append(pulls, head.Number)
		}
	}
	if repo == "" {
		return "", nil
	}
	owner, name, err := refs.SplitGitHubRepo(repo)
	if err != nil {
		return "", nil
	}
	client := s.deps.GitHub
	token, err := client.RepositoryToken(ctx, owner, name)
	if err != nil {
		return "", nil
	}
	job := attributes.CICheck
	actionsSeen, jobMayRun := false, false
	err = client.ScanCommitCheckRuns(ctx, token, owner, name, sha, ciCheckRunPages, func(runs []github.CheckRun) {
		for i := range runs {
			run := &runs[i]
			app := run.GetApp()
			actions, known := actionsCheckApp(app.GetID(), app.GetSlug())
			actionsSeen = actionsSeen || actions
			jobMayRun = jobMayRun || run.GetName() == job && (actions || !known)
		}
	})
	if err != nil || !actionsSeen || jobMayRun {
		return "", nil
	}
	if len(pulls) > linkedPullRequestReads {
		return "", nil
	}
	commits := []string{sha}
	for _, number := range pulls {
		body, status, _, err := client.Read(ctx, token, githubapp.RepoPath(owner, name)+fmt.Sprintf("/pulls/%d", number))
		var pull github.PullRequest
		if err != nil || status != http.StatusOK || json.Unmarshal(body, &pull) != nil || pull.GetNumber() != number ||
			pull.GetState() != "open" || pull.GetHead().GetSHA() != sha || !strings.EqualFold(pull.GetBase().GetRepo().GetFullName(), repo) {
			return "", nil
		}
		base, merge := pull.GetBase().GetSHA(), pull.GetMergeCommitSHA()
		if !commitid.Valid(base) || !commitid.Valid(merge) {
			return "", nil
		}
		// GitHub can still be computing the test merge after a push.
		merged, err := client.GitCommit(ctx, token, owner, name, merge)
		if err != nil || len(merged.Parents) != 2 || merged.Parents[0] != base || merged.Parents[1] != sha {
			return "", nil
		}
		for _, commit := range []string{base, merge} {
			if !slices.Contains(commits, commit) {
				commits = append(commits, commit)
			}
		}
	}
	seenTrees := make(map[string]struct{}, len(commits))
	for _, commit := range commits {
		invalidFile := false
		tree, err := client.Dir(ctx, token, owner, name, commit, ".github/workflows", func(name string, kind notes.Kind) bool {
			if !strings.HasSuffix(name, ".yml") && !strings.HasSuffix(name, ".yaml") {
				return false
			}
			invalidFile = invalidFile || kind != notes.KindFile
			return kind == notes.KindFile
		})
		// A 404 cannot distinguish a missing directory from a revision GitHub cannot serve.
		if err != nil || invalidFile || tree.SHA == "" {
			return "", nil
		}
		if _, seen := seenTrees[tree.SHA]; seen {
			continue
		}
		seenTrees[tree.SHA] = struct{}{}
		files, err := client.DirFiles(ctx, token, owner, name, tree)
		if err != nil {
			return "", nil
		}
		for _, workflow := range files {
			if !workflowOmitsJob(workflow, job) {
				return "", nil
			}
		}
	}
	return repo, nil
}

// Matrix, reusable-workflow and expression-generated names can match more than their literal
// part. Do not evaluate expressions or decide whether a declared job's condition will be true.
func workflowOmitsJob(workflow []byte, name string) bool {
	var data struct {
		Jobs map[string]struct {
			Name     string
			Uses     string
			Strategy struct{ Matrix yaml.Node }
		}
	}
	decoder := yaml.NewDecoder(bytes.NewReader(workflow))
	if decoder.Decode(&data) != nil || len(data.Jobs) == 0 || decoder.Decode(new(any)) != io.EOF {
		return false
	}
	for key, job := range data.Jobs {
		display := strings.TrimSpace(job.Name)
		if display == "" {
			display = key
		}
		prefix, _, dynamic := strings.Cut(display, "${{")
		if key == name || display == name || (dynamic && strings.HasPrefix(name, strings.TrimSpace(prefix))) ||
			(job.Strategy.Matrix.Kind != 0 && strings.HasPrefix(name, display+" (")) ||
			(job.Uses != "" && strings.HasPrefix(name, display+" / ")) {
			return false
		}
	}
	return true
}

func hasOrdinaryResult(results []displaymodel.CheckResult) bool {
	return slices.ContainsFunc(results, func(result displaymodel.CheckResult) bool { return result.CIAbsentRepo == "" })
}

func hasCIAbsenceAt(check *displaymodel.CheckBlock, repo, sha string) bool {
	return slices.ContainsFunc(check.Results, func(result displaymodel.CheckResult) bool {
		return result.CommitSHA == sha && result.CheckSHA256 == check.SHA256 &&
			result.CIAbsentRepo != "" && strings.EqualFold(result.CIAbsentRepo, repo)
	})
}

func suppressCIAbsence(results []displaymodel.CheckResult, repo, sha string) {
	for i := range results {
		result := &results[i]
		if result.CommitSHA == sha && result.CIAbsentRepo != "" && strings.EqualFold(result.CIAbsentRepo, repo) {
			result.NotCounted = ciResultSuperseded
		}
	}
}

const ciResultSuperseded = "the named CI job has authority at this commit"

var actionsCheckAppID, _ = strconv.ParseInt(contracts.GithubActionsAppID, 10, 64)

func actionsCheckApp(id int64, slug string) (actions, known bool) {
	if id > 0 {
		return id == actionsCheckAppID, true
	}
	return slug == "github-actions", slug != ""
}

// A missing verdict, unlike an absent job, never permits the fallback.
func ciAllowsFallback(ciCase string, verified bool) bool {
	return ciCase == ciCaseAbsent && verified
}
