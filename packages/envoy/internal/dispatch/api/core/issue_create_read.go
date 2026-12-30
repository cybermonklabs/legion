package core

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"slices"
	"strings"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/platform/apiform"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/text"
)

type issueCreate struct {
	waits              IssueWaitsInput
	advances           []string
	assignee           *string
	title              string
	parentKey          string
	external           issueCreationExternal
	existing           string
	labels             []string
	priority           *int
	components         *componentsInput
	componentsProvided bool
	repo               *string
	dueDate            *string
}

func (s *Server) readIssueCreate(ctx context.Context, q Queryer, caller IssueWriter, input CreateIssueInput, outage bool, warn func(string, ...string)) (issueCreate, error) {
	var create issueCreate
	var err error
	if create.waits, err = resolveIssueWaits(input.waits); err != nil {
		return issueCreate{}, err
	}
	if create.advances, err = normalizeIssueAdvances(input.Advances); err != nil {
		return issueCreate{}, err
	}
	if input.Unassigned {
		if create.assignee, _, err = parseIssueAssignee(ctx, q, input.Assignee, ""); err != nil {
			return issueCreate{}, err
		}
		if create.assignee != nil {
			return issueCreate{}, Errorf(apicode.InvalidIssue, "unassigned cannot be combined with a non-null assignee")
		}
	}
	create.title = strings.TrimSpace(pmdoc.LineFeeds(input.Title))
	if input.Parent != nil {
		create.parentKey = strings.TrimSpace(*input.Parent)
	}
	if input.External != "" {
		if input.Project == "" {
			return issueCreate{}, InputErrorf("project", apicode.InvalidIssue, "project is required when external is set")
		}
		if create.external, err = parseIssueCreationExternal(input.External); err != nil {
			return issueCreate{}, err
		}
	}
	callerProject := caller.CallerProject
	if ProjectKeyPattern.MatchString(input.Project) {
		if err := requireCreateProject(ctx, q, caller.Caller, callerProject, input.Project); err != nil {
			return issueCreate{}, err
		}
	}
	if (callerProject.Tied() || ViewerHidesRows(ctx)) && (create.parentKey != "" || len(create.waits.targets) > 0) {
		if _, err := foreignDependencyTargets(ctx, q, input.Project, callerProject, create.waits, create.parentKey); err != nil {
			return issueCreate{}, err
		}
	}
	if input.External != "" {
		existing, err := resolveIssueRefOn(ctx, q, create.external.reference)
		if err == nil {
			create.existing = existing
			return create, nil
		}
		if !errors.Is(err, pgx.ErrNoRows) {
			return issueCreate{}, err
		}
		if create.title == "" {
			create.title = input.External
		}
	}
	if !ProjectKeyPattern.MatchString(input.Project) {
		return issueCreate{}, InputErrorf("project", apicode.InvalidIssue, "%s", ProjectKeyProblem("project", input.Project))
	}
	if create.title == "" {
		return issueCreate{}, InputErrorf("title", apicode.InvalidIssue, "title is required")
	}
	if length := text.Units16(create.title); length > contracts.IssueTitleMax {
		return issueCreate{}, apiform.CapExceeded("title", length, contracts.IssueTitleMax)
	}
	if warn != nil {
		warn("labels", input.Labels...)
	}
	if create.labels, err = normalizeIssueLabels(input.Labels); err != nil {
		return issueCreate{}, err
	}
	if create.priority, _, err = parseIssuePriority(input.Priority); err != nil {
		return issueCreate{}, err
	}
	if !outage {
		if _, err := refuseP0WithoutScope(ctx, q, caller, input.Project, create.priority, nil); err != nil {
			return issueCreate{}, err
		}
	}
	if create.parentKey != "" && create.priority == nil {
		if _, err := refuseNewChildP0WithoutScope(ctx, q, caller, input.Project, create.parentKey); err != nil {
			return issueCreate{}, err
		}
	}
	if !input.Unassigned {
		if create.assignee, _, err = parseIssueAssignee(ctx, q, input.Assignee, ""); err != nil {
			return issueCreate{}, err
		}
	}
	if create.components, create.componentsProvided, err = parseIssueComponents(input.Components); err != nil {
		return issueCreate{}, err
	}
	if create.repo, _, err = ParseIssueRepo(input.Repo, "repo", apicode.InvalidIssue); err != nil {
		return issueCreate{}, err
	}
	if create.dueDate, _, err = parseIssueDueDate(input.DueDate); err != nil {
		return issueCreate{}, err
	}
	return create, nil
}

func requireCreateProject(ctx context.Context, q Queryer, caller model.Actor, tie ProjectTie, project string) error {
	viewer, carried := ViewerFrom(ctx)
	if !carried {
		var err error
		if viewer, err = access.Resolve(ctx, q, caller); err != nil {
			return err
		}
	}
	if tie.Tied() {
		private, found, err := ProjectVisibility(ctx, q, project)
		if err != nil {
			return err
		}
		if !found || !access.CredentialCovers(tie.Credential(viewer.Restricted), project, private) {
			return pgx.ErrNoRows
		}
	}
	if !access.SeesEveryRow(viewer) && !slices.Contains(viewer.Sees, project) {
		return pgx.ErrNoRows
	}
	return nil
}

// AuthorizeStoredIssue holds the replay of a create to the project of the issue it answers, as the
// create itself is held. The answer is kept under the caller's login, which outlives what its
// credential reaches.
func (s *Server) AuthorizeStoredIssue(w http.ResponseWriter, r *http.Request, stored []byte) bool {
	var issue struct {
		Project string `json:"project"`
	}
	caller, _, admitted := AdmittedCallerOf(r)
	tie, err := s.CallerProject(r)
	switch {
	case err != nil:
	case !admitted:
		err = ErrNoAdmittedCaller
	default:
		if err = json.Unmarshal(stored, &issue); err == nil {
			err = requireCreateProject(r.Context(), s.Database(), caller, tie, issue.Project)
		}
	}
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return false
	}
	return true
}
