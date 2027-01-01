package legion

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"math"
	"net/http"
	"net/url"
	"reflect"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/packages/envoy/commitid"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/access"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apicode"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/delivery"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/githubapp"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/issues"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/platform/routing"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/refs"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/workflowstore"
)

type preparedPullCheckInput struct {
	Repository string            `json:"repository" required:"true"`
	Branch     string            `json:"branch" required:"true"`
	Number     *int              `json:"number,omitempty" nullable:"false" min:"1"`
	Head       *string           `json:"head,omitempty" nullable:"false"`
	Task       string            `json:"task" required:"true"`
	Generation int64             `json:"generation" required:"true" min:"1"`
	Attempt    *int              `json:"attempt" required:"true" nullable:"false" min:"0"`
	Inputs     map[string]string `json:"inputs" required:"true" nullable:"false"`
}

type preparedPullCheckResult struct {
	Reason                     string        `json:"reason"`
	Pull                       *preparedPull `json:"pull,omitempty"`
	PreparedPlacementSupported bool          `json:"prepared_placement_supported,omitempty"`
}

type preparedPull struct {
	Repository string `json:"repository"`
	Number     int    `json:"number"`
	Branch     string `json:"branch"`
	Head       string `json:"head"`
	BaseRef    string `json:"base_ref"`
}

type preparedPullBasis struct {
	plan       *workflowstore.Plan
	repository string
	heads      []delivery.AttributedHead
	ownsPull   bool
}

type preparedPullObservation struct {
	preparedPull
	updatedAt time.Time
}

func (s *Server) checkPreparedPull(w http.ResponseWriter, r *http.Request) {
	writer, err := s.RequestWriter(r, nil)
	if err != nil {
		s.WriteAuthenticationError(w, r, err)
		return
	}
	ctx, issue := r.Context(), r.PathValue("key")
	if access.HidesIssue(ctx, issue) {
		core.WriteError(w, r, apicode.IssueNotFound, "issue not found")
		return
	}
	input := core.V2Body[preparedPullCheckInput](r)
	decoded, _ := core.DecodedV2(r)
	if err := input.validate(decoded.Members); err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	answer, err := s.readPreparedPullCheck(ctx, writer, issue, input)
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	routing.WriteJSON(w, http.StatusOK, answer)
}

func (input preparedPullCheckInput) validate(members map[string]json.RawMessage) error {
	if _, _, err := refs.SplitGitHubRepo(input.Repository); err != nil || strings.HasSuffix(strings.ToLower(input.Repository), ".git") {
		return core.Errorf(apicode.RunReportInput, "repository must name owner/repo")
	}
	if input.Generation < 1 || input.Attempt == nil || *input.Attempt < 0 ||
		!preparedPullNonblank(input.Branch) || !preparedPullNonblank(input.Task) || len(input.Inputs) == 0 {
		return core.Errorf(apicode.RunReportInput, "a positive generation, nonnegative attempt, branch, task and nonempty saved inputs are required")
	}
	for key := range members {
		switch strings.ToLower(key) {
		case "number":
			if input.Number == nil || *input.Number < 1 || *input.Number > math.MaxInt32 {
				return core.Errorf(apicode.RunReportInput, "number must be a positive pull request number")
			}
		case "head":
			if input.Head == nil || !preparedPullCommit(*input.Head) {
				return core.Errorf(apicode.RunReportInput, "head must be a nonzero whole commit SHA")
			}
		}
	}
	for name, sha := range input.Inputs {
		if !preparedPullNonblank(name) || !preparedPullCommit(sha) {
			return core.Errorf(apicode.RunReportInput, "each saved input must have a name and a nonzero whole commit SHA")
		}
	}
	return nil
}

func preparedPullNonblank(value string) bool {
	return value != "" && strings.TrimSpace(value) == value
}

func preparedPullCommit(sha string) bool {
	return commitid.Valid(sha) && !commitid.Zero(sha)
}

func (s *Server) readPreparedPullCheck(ctx context.Context, writer core.IssueWriter, issue string, input preparedPullCheckInput) (preparedPullCheckResult, error) {
	answer := func(reason string) (preparedPullCheckResult, error) {
		return preparedPullCheckResult{Reason: reason}, nil
	}
	before, reason, err := s.preparedPullBasis(ctx, writer, issue, input, nil)
	if err != nil {
		return preparedPullCheckResult{}, err
	}
	if reason != "" {
		return answer(reason)
	}
	owner, repo, err := refs.SplitGitHubRepo(before.repository)
	if err != nil {
		return answer("repository_mismatch")
	}
	client := s.Deps.GitHub
	listToken, err := client.RepositoryToken(ctx, owner, repo)
	if err != nil {
		return answer("pull_unavailable")
	}
	observed, reason := readPreparedOpenPull(ctx, client, owner, repo, listToken, input.Branch)
	if reason != "" {
		return answer(reason)
	}
	if input.Number != nil && *input.Number != observed.Number || input.Head != nil && *input.Head != observed.Head {
		return answer("pull_mismatch")
	}
	if before.conflictsWithRecorded(observed) {
		return answer("pull_changed")
	}
	initial, reason := s.readPreparedPullEvidence(ctx, observed)
	if reason != "" {
		return answer(reason)
	}
	if !initial.AttributionComplete || initial.IssueKey == nil || *initial.IssueKey != issue {
		return answer("pull_not_owned")
	}
	contents, _, err := client.RepositoryContentsToken(ctx, owner, repo)
	if err != nil {
		return answer("input_unavailable")
	}
	for _, name := range slices.Sorted(maps.Keys(input.Inputs)) {
		contains, err := client.CommitOnBranch(ctx, contents, owner, repo, observed.Head, input.Inputs[name])
		if err != nil {
			return answer("input_unavailable")
		}
		if !contains {
			return answer("input_missing")
		}
	}
	current, reason := readPreparedOpenPull(ctx, client, owner, repo, listToken, input.Branch)
	if reason == "pull_unavailable" {
		return answer(reason)
	}
	if reason != "" || current.preparedPull != observed.preparedPull || !current.updatedAt.Equal(observed.updatedAt) {
		return answer("pull_changed")
	}
	evidence, reason := s.readPreparedPullEvidence(ctx, current)
	if reason != "" {
		return answer(reason)
	}
	after, reason, err := s.preparedPullBasis(ctx, writer, issue, input, &evidence)
	if err != nil {
		return preparedPullCheckResult{}, err
	}
	if reason != "" || before.repository != after.repository || !reflect.DeepEqual(before.plan, after.plan) {
		return answer("plan_changed")
	}
	if after.conflictsWithRecorded(current) {
		return answer("pull_changed")
	}
	if !after.ownsPull {
		return answer("pull_not_owned")
	}
	return preparedPullCheckResult{Reason: "prepared", Pull: &current.preparedPull, PreparedPlacementSupported: true}, nil
}

func (s *Server) preparedPullBasis(ctx context.Context, writer core.IssueWriter, issue string, input preparedPullCheckInput, evidence *delivery.PullRequestHead) (basis preparedPullBasis, reason string, err error) {
	pool, err := s.ReadyPool()
	if err != nil {
		return basis, "", err
	}
	err = pool.InSnapshot(ctx, func(tx pgx.Tx) error {
		stop := core.AuthTimeOf(ctx).Span()
		project, err := issues.ProjectOf(ctx, tx, issue)
		stop()
		if errors.Is(err, pgx.ErrNoRows) {
			return core.Errorf(apicode.IssueNotFound, "issue not found")
		}
		if err != nil {
			return err
		}
		if !writer.ProvesProjectDaemon(project) {
			return core.Errorf(apicode.RunReportForbidden, "only the issue's own proved daemon may check the saved inputs")
		}
		basis.plan, err = workflowstore.NewestPlan(ctx, tx, issue)
		if err != nil {
			return err
		}
		if basis.plan == nil {
			reason = "plan_missing"
			return nil
		}
		if basis.plan.TaskForm() || basis.plan.Generation != input.Generation || !slices.ContainsFunc(basis.plan.Tasks, func(task workflowstore.PlanTask) bool {
			return task.ID == input.Task
		}) {
			reason = "plan_mismatch"
			return nil
		}
		if !preparedPullBranch(issue, input.Task, input.Branch) {
			reason = "branch_not_owned"
			return nil
		}
		repository, err := refs.IssueRepository(ctx, tx, issue)
		if err != nil {
			return err
		}
		if repository == nil || !strings.EqualFold(refs.RepoKey(*repository), input.Repository) {
			reason = "repository_mismatch"
			return nil
		}
		basis.repository = refs.RepoKey(*repository)
		basis.heads, err = s.Deps.Attributor.HeadsAttributedTo(ctx, tx, issue, delivery.HeadAnswers{}, nil, nil)
		if err != nil || evidence == nil {
			return err
		}
		basis.ownsPull, err = delivery.TaskPullAttributedTo(ctx, tx, *evidence, issue)
		return err
	})
	return basis, reason, err
}

var (
	preparedPlainTaskSlug  = regexp.MustCompile(`^[a-z0-9][a-z0-9-]{0,39}$`)
	preparedHashedTaskSlug = regexp.MustCompile(`^t-[0-9a-f]{12}$`)
	preparedLaterBranch    = regexp.MustCompile(`^(?:[2-9]|[1-9][0-9]+)$`)
)

func preparedPullBranch(issue, task, branch string) bool {
	if !workflowstore.IsLegionBranch(issue, branch) {
		return false
	}
	if branch == "legion/"+issue {
		return true
	}
	slug := task
	if !preparedPlainTaskSlug.MatchString(slug) || preparedHashedTaskSlug.MatchString(slug) || slug == "lock" || slug == "removing" || slug == "join" {
		digest := sha256.Sum256([]byte(task))
		slug = fmt.Sprintf("t-%x", digest[:6])
	}
	name, give, numbered := strings.Cut(strings.TrimPrefix(branch, "legion/"+issue+"."), ".")
	return name == slug && (!numbered || preparedLaterBranch.MatchString(give))
}

func (basis preparedPullBasis) conflictsWithRecorded(pull preparedPullObservation) bool {
	for _, head := range basis.heads {
		if !head.Open || head.PullRepo != "" || !head.InRepo || !strings.EqualFold(head.Repo, pull.Repository) || head.HeadRef != pull.Branch {
			continue
		}
		if head.Number != pull.Number || head.HeadSHA != pull.Head || head.BaseRef != pull.BaseRef {
			return true
		}
	}
	return false
}

func (s *Server) readPreparedPullEvidence(ctx context.Context, observed preparedPullObservation) (delivery.PullRequestHead, string) {
	pull, err := s.Deps.Attributor.ReadOriginalTaskPull(ctx, s.Deps.Store.Pool, s.Deps.GitHub, observed.Repository, observed.Number, s.Clock().Now())
	if err != nil {
		return delivery.PullRequestHead{}, "pull_unavailable"
	}
	if pull.Number != observed.Number || !strings.EqualFold(pull.Repo, observed.Repository) || !strings.EqualFold(pull.VerifiedHeadRepository, observed.Repository) ||
		pull.State != "open" || pull.HeadRef != observed.Branch || pull.HeadSHA != observed.Head || pull.BaseRef != observed.BaseRef ||
		pull.EventAt == nil || !pull.EventAt.Equal(observed.updatedAt) {
		return delivery.PullRequestHead{}, "pull_changed"
	}
	return pull, ""
}

func readPreparedOpenPull(ctx context.Context, client *githubapp.Client, owner, repo, token, branch string) (preparedPullObservation, string) {
	query := url.Values{"head": {owner + ":" + branch}, "state": {"open"}}
	path := githubapp.RepoPath(owner, repo) + "/pulls?" + query.Encode()
	repository := owner + "/" + repo
	type pullRef struct {
		Ref  string `json:"ref"`
		SHA  string `json:"sha"`
		Repo struct {
			FullName string `json:"full_name"`
		} `json:"repo"`
	}
	var pull preparedPullObservation
	var ambiguous bool
	err := client.ReadListPages(ctx, token, path, 20, 1, githubapp.PollResponseLimit, nil, func(body []byte) (bool, error) {
		var page []struct {
			Number    int       `json:"number"`
			State     string    `json:"state"`
			Head      pullRef   `json:"head"`
			Base      pullRef   `json:"base"`
			UpdatedAt time.Time `json:"updated_at"`
		}
		if err := json.Unmarshal(body, &page); err != nil || page == nil {
			return false, errors.New("GitHub returned no complete open pull list")
		}
		for _, candidate := range page {
			if candidate.State != "open" || candidate.UpdatedAt.IsZero() || candidate.Head.Ref != branch ||
				!preparedPullCommit(candidate.Head.SHA) || !preparedPullNonblank(candidate.Base.Ref) ||
				!strings.EqualFold(candidate.Base.Repo.FullName, repository) || candidate.Head.Repo.FullName == "" ||
				candidate.Number < 1 || candidate.Number > math.MaxInt32 {
				return false, errors.New("GitHub returned incomplete or inconsistent pull evidence")
			}
			if !strings.EqualFold(candidate.Head.Repo.FullName, repository) {
				continue
			}
			if pull.Number != 0 {
				ambiguous = true
				return true, nil
			}
			pull = preparedPullObservation{
				preparedPull: preparedPull{Repository: repository, Number: candidate.Number, Branch: branch, Head: candidate.Head.SHA, BaseRef: candidate.Base.Ref},
				updatedAt:    candidate.UpdatedAt,
			}
		}
		return false, nil
	})
	switch {
	case err != nil:
		return preparedPullObservation{}, "pull_unavailable"
	case ambiguous:
		return preparedPullObservation{}, "pull_ambiguous"
	case pull.Number == 0:
		return preparedPullObservation{}, "pull_missing"
	default:
		return pull, ""
	}
}
