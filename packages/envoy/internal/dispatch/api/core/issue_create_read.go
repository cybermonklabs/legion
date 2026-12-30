package core

import (
	"errors"
	"net/http"
	"slices"
	"strings"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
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
	refusedTarget      error
}

func (s *Server) readIssueCreate(r *http.Request, caller IssueWriter, input CreateIssueInput, outage bool) (issueCreate, error) {
	ctx := r.Context()
	var create issueCreate
	var err error
	if create.waits, err = resolveIssueWaits(input.waits); err != nil {
		return issueCreate{}, err
	}
	if create.advances, err = normalizeIssueAdvances(input.Advances); err != nil {
		return issueCreate{}, err
	}
	if input.Unassigned {
		if create.assignee, _, err = s.ParseIssueAssignee(ctx, input.Assignee, ""); err != nil {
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
			return issueCreate{}, Errorf(apicode.InvalidIssue, "project is required when external is set")
		}
		if create.external, err = parseIssueCreationExternal(input.External); err != nil {
			return issueCreate{}, err
		}
	}
	callerProject := caller.CallerProject
	if ProjectKeyPattern.MatchString(input.Project) {
		viewer, resolved := ResolvedViewer(ctx, true)
		if !resolved {
			if viewer, err = s.CallerViewer(r); err != nil {
				return issueCreate{}, err
			}
		}
		if callerProject != "" {
			private, found, err := ProjectVisibility(ctx, s.Deps.Store.Pool, input.Project)
			if err != nil {
				return issueCreate{}, err
			}
			credential := access.Credential{Listed: []string{callerProject}, Restricted: viewer.Restricted}
			if !found || !access.CredentialCovers(credential, input.Project, private) {
				return issueCreate{}, pgx.ErrNoRows
			}
		}
		if !access.SeesEveryRow(viewer) && !slices.Contains(viewer.Sees, input.Project) {
			return issueCreate{}, pgx.ErrNoRows
		}
	}
	namesTargets := create.parentKey != "" || len(create.waits.targets) > 0
	if callerProject != "" && namesTargets {
		if _, err := foreignDependencyTargets(ctx, s.Deps.Store.Pool, input.Project, callerProject, create.waits, create.parentKey); err != nil {
			return issueCreate{}, err
		}
	}
	if input.External != "" {
		repository, number, _ := strings.Cut(create.external.reference, "#")
		existing, err := externalIssueForImport(ctx, s.Deps.Store.Pool, input.External, input.Project, repository, number)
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
		return issueCreate{}, Errorf(apicode.InvalidIssue, "%s", ProjectKeyProblem("project", input.Project))
	}
	if create.title == "" {
		return issueCreate{}, Errorf(apicode.InvalidIssue, "title is required")
	}
	if length := text.Units16(create.title); length > contracts.IssueTitleMax {
		return issueCreate{}, CapExceededError("title", length, contracts.IssueTitleMax)
	}
	WarnOfALoneCR(r, "labels", input.Labels...)
	if create.labels, err = normalizeIssueLabels(input.Labels); err != nil {
		return issueCreate{}, err
	}
	if create.priority, _, err = parseIssuePriority(input.Priority); err != nil {
		return issueCreate{}, err
	}
	if !outage {
		if _, err := refuseP0WithoutScope(ctx, s.Deps.Store.Pool, caller, input.Project, create.priority, nil); err != nil {
			return issueCreate{}, err
		}
	}
	if create.parentKey != "" && create.priority == nil {
		if _, err := refuseNewChildP0WithoutScope(ctx, s.Deps.Store.Pool, caller, input.Project, create.parentKey); err != nil {
			return issueCreate{}, err
		}
	}
	if !input.Unassigned {
		if create.assignee, _, err = s.ParseIssueAssignee(ctx, input.Assignee, ""); err != nil {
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
	if callerProject == "" && namesTargets && ViewerHidesRows(ctx) {
		_, create.refusedTarget = foreignDependencyTargets(ctx, s.Deps.Store.Pool, input.Project, callerProject, create.waits, create.parentKey)
		if refusal := (*ApiError)(nil); create.refusedTarget != nil && !errors.As(create.refusedTarget, &refusal) {
			return issueCreate{}, create.refusedTarget
		}
	}
	return create, nil
}
