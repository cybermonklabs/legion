package api

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"maps"
	"net/http"
	"slices"
	"strings"

	"github.com/jackc/pgx/v5"
	"github.com/sjawhar/envoy/commitid"
	"github.com/sjawhar/legion/daemon/internal/appauth"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/ghrepo"
	"github.com/sjawhar/legion/daemon/internal/githubrest"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
)

const AnswerSubWorkflowReport AnswerID = "sub-workflow-report"

type SubWorkflowReportRequest struct {
	GrantID    string                    `json:"grantId"`
	Issue      string                    `json:"issue"`
	Generation uint64                    `json:"generation"`
	Version    int                       `json:"version"`
	Heads      []SubWorkflowReportHead   `json:"heads"`
	Tasks      []SubWorkflowReportTask   `json:"tasks"`
	Nested     []SubWorkflowReportNested `json:"nested,omitempty"`
}

type SubWorkflowReportHead struct {
	Repo string `json:"repo"`
	Head string `json:"head"`
}

type SubWorkflowReportTask struct {
	Task   string `json:"task"`
	Kind   string `json:"kind"`
	Place  int    `json:"place"`
	Starts int64  `json:"starts"`
	Head   string `json:"head"`
}

type SubWorkflowReportNested struct {
	Task           string `json:"task"`
	Child          string `json:"child"`
	ReportRevision int64  `json:"report_revision"`
}

type SubWorkflowReportResponse struct {
	Taken     bool `json:"taken"`
	Unchanged bool `json:"unchanged,omitempty"`
}

func (s *server) reportSubWorkflow(w http.ResponseWriter, r *http.Request) {
	var req SubWorkflowReportRequest
	if !s.readBody(w, r, &req, s.redeemIdentityCheck) || !s.requireFailureFields(w, r, field{"grantId", req.GrantID}, field{"issue", req.Issue}) {
		return
	}
	if !claim.IsIssueKey(req.Issue) || req.Generation == 0 || req.Version < 1 {
		s.writeFailure(w, r, http.StatusBadRequest, "INVALID_SUB_WORKFLOW_REPORT", "Name the child issue, its generation and its plan version.")
		return
	}
	if contract, stated := statedContract(r); stated && contract < entryNumber(subWorkflowReportContract) {
		s.writeFailure(w, r, http.StatusConflict, "REPORT_UNSUPPORTED", "Update the Legion plugin before reporting a bound workflow.")
		return
	}
	grant, ok := s.architectGrant(w, r, req.GrantID)
	if !ok {
		return
	}
	if grant.Issue != req.Issue {
		s.writeRefusal(w, r, intake.IssueOutsideTree(req.Issue, grant.Claim, "report_sub_workflow"))
		return
	}
	fact, ok := req.fact(grant.Claim)
	if !ok {
		s.writeFailure(w, r, http.StatusBadRequest, "INVALID_SUB_WORKFLOW_REPORT", "Name each repository's full commit and each task's attempt or nested report revision once.")
		return
	}
	if s.subWorkflowMilestone == nil {
		s.writeFailure(w, r, http.StatusInternalServerError, "RECORD_UNAVAILABLE", "The child workflow's report reader is unavailable.")
		return
	}
	var milestone record.SubWorkflowMilestone
	err := store.TransactWith(r.Context(), s.pool, pgx.TxOptions{AccessMode: pgx.ReadOnly, IsoLevel: pgx.RepeatableRead}, func(ctx context.Context, tx pgx.Tx) error {
		var err error
		milestone, err = s.subWorkflowMilestone(ctx, tx, req.Issue)
		return err
	})
	if err != nil {
		s.logRequestFailure(r, err, "api: read the child workflow's report milestone", "issue", req.Issue)
		s.writeFailure(w, r, http.StatusInternalServerError, "RECORD_UNAVAILABLE", "Could not read the child workflow's report milestone.")
		return
	}
	binding := milestone.Binding
	if binding.Child != req.Issue || binding.View || milestone.Generation != req.Generation || milestone.Version != req.Version {
		s.writeFailure(w, r, http.StatusConflict, "REPORT_STALE", "This is not the selected plan of a bound child workflow. Read the child again before reporting it.")
		return
	}
	if !binding.Started || len(milestone.Pending) != 0 {
		message := "The bound workflow has not started."
		if len(milestone.Pending) != 0 {
			message = "These tasks have not finished: " + strings.Join(milestone.Pending, ", ") + "."
		}
		s.writeFailure(w, r, http.StatusConflict, "PARTS_NOT_DONE", message)
		return
	}
	if len(milestone.Tasks) == 0 && len(milestone.Nested) == 0 {
		s.writeFailure(w, r, http.StatusConflict, "TASK_HAS_NO_PARTS", "The child workflow has no parts to report.")
		return
	}
	if !maps.Equal(milestone.Tasks, fact.Tasks) || !maps.Equal(milestone.Nested, fact.Nested) {
		s.writeFailure(w, r, http.StatusConflict, "REPORT_STALE", "These are not the current task attempts or nested reports. Read the child again before reporting it.")
		return
	}
	repositoryHeads := make(map[string]string, len(fact.Heads))
	used := make(map[string]bool, len(fact.Heads))
	for _, input := range milestone.Inputs {
		repo := strings.ToLower(input.Repo)
		if head := fact.Heads[repo]; head != "" {
			repositoryHeads[input.Repo] = head
			used[repo] = true
		}
	}
	if len(used) != len(fact.Heads) || len(used) == 0 {
		s.writeFailure(w, r, http.StatusConflict, "PARTS_NOT_JOINED", "Report the joined head of each repository that has passed work in the child workflow.")
		return
	}
	fact.Heads = repositoryHeads
	if binding.ReportCurrent && binding.ReportedGeneration == req.Generation && binding.ReportedVersion == req.Version &&
		maps.Equal(binding.ReportedTasks, fact.Tasks) && maps.Equal(binding.ReportedNested, fact.Nested) && maps.Equal(binding.ReportedHeads, fact.Heads) {
		s.writeAnswer(w, r, AnswerSubWorkflowReport, http.StatusOK, SubWorkflowReportResponse{Unchanged: true})
		return
	}
	clients := map[string]githubrest.Client{}
	var missing []string
	for _, input := range milestone.Inputs {
		tip := fact.Heads[input.Repo]
		joined, err := s.partJoined(r.Context(), clients, input.Repo, input.Head, tip)
		if err != nil {
			s.writePartReadFailure(w, r, req.Issue, err)
			return
		}
		if !joined {
			missing = append(missing, input.Task)
		}
	}
	if len(missing) != 0 {
		s.writePartsNotJoined(w, r, missing)
		return
	}
	fact.Inputs = milestone.Inputs
	encoded, err := json.Marshal(fact)
	if err != nil {
		s.writeFailure(w, r, http.StatusInternalServerError, "FACT_APPLY_FAILED", "Could not encode the child workflow report.")
		return
	}
	result, ok := s.takeFact(w, r, fmt.Sprintf("sub-workflow-report:%x", sha256.Sum256(encoded)), fact)
	if ok {
		s.writeAnswer(w, r, AnswerSubWorkflowReport, http.StatusOK, SubWorkflowReportResponse{Taken: !result.Duplicate && !result.Unspent, Unchanged: result.Duplicate || result.Unspent})
	}
}

func (req SubWorkflowReportRequest) fact(by claim.Token) (intake.SubWorkflowReported, bool) {
	fact := intake.SubWorkflowReported{Issue: req.Issue, Generation: req.Generation, Version: req.Version, By: by,
		Heads: make(map[string]string, len(req.Heads)), Tasks: make(map[string]record.SubWorkflowTaskFence, len(req.Tasks)),
		Nested: make(map[string]record.SubWorkflowNestedFence, len(req.Nested))}
	for _, head := range req.Heads {
		repo := strings.ToLower(head.Repo)
		if _, err := ghrepo.Parse("report repository", repo); err != nil || !commitid.Valid(head.Head) || fact.Heads[repo] != "" {
			return fact, false
		}
		fact.Heads[repo] = head.Head
	}
	for _, task := range req.Tasks {
		if _, duplicate := fact.Tasks[task.Task]; duplicate || task.Task == "" || task.Kind == "" || task.Place < 0 || task.Starts < 1 || task.Head != "" && !commitid.Valid(task.Head) {
			return fact, false
		}
		fact.Tasks[task.Task] = record.SubWorkflowTaskFence{Place: record.StepPlace{Task: task.Task, Kind: task.Kind, Place: task.Place}, Starts: task.Starts, PassedHead: task.Head}
	}
	for _, nested := range req.Nested {
		if _, duplicate := fact.Nested[nested.Task]; duplicate || nested.Task == "" || !claim.IsIssueKey(nested.Child) || nested.ReportRevision < 1 {
			return fact, false
		}
		fact.Nested[nested.Task] = record.SubWorkflowNestedFence{Child: nested.Child, ReportRevision: nested.ReportRevision}
	}
	return fact, true
}

func (s *server) partJoined(ctx context.Context, clients map[string]githubrest.Client, repo, source, head string) (bool, error) {
	if head == "" || source == "" {
		return false, nil
	}
	if source == head {
		return true, nil
	}
	key := strings.ToLower(repo)
	github, ok := clients[key]
	if !ok {
		if s.tokens == nil {
			return false, fmt.Errorf("GitHub token source is unavailable")
		}
		repository, err := ghrepo.Parse("the part's repository", repo)
		if err != nil {
			return false, err
		}
		repository = s.serving(repository)
		lease, err := s.tokens.Token(ctx, appauth.Implement, repository.Owner())
		if err != nil {
			return false, err
		}
		github = githubrest.Client{Token: lease.Token, API: githubrest.RepositoryAPI(s.githubAPI, repository)}
		clients[key] = github
	}
	comparison, err := github.Compare(ctx, source, head)
	if err != nil {
		return false, err
	}
	switch comparison.Status {
	case "ahead", "identical":
		return true, nil
	case "behind", "diverged":
		return false, nil
	default:
		return false, fmt.Errorf("GitHub returned comparison status %q", comparison.Status)
	}
}

func (s *server) writePartReadFailure(w http.ResponseWriter, r *http.Request, issue string, err error) {
	s.logRequestFailure(r, err, "api: compare the sub-workflow's part heads", "issue", issue)
	s.writeFailure(w, r, http.StatusBadGateway, "PARTS_READ_FAILED", "Could not compare the parts' commits. Nothing was recorded. Retry the report.")
}

func (s *server) writePartsNotJoined(w http.ResponseWriter, r *http.Request, missing []string) {
	slices.Sort(missing)
	s.writeFailure(w, r, http.StatusConflict, "PARTS_NOT_JOINED", "The reported commit does not contain the work of these parts: "+strings.Join(slices.Compact(missing), ", ")+". Add a part that needs the unjoined parts. Its first step repairs the join.")
}
