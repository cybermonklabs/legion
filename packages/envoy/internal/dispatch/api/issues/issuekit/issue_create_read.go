package issuekit

import (
	"context"
	"errors"
	"slices"
	"strings"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/platform/apiform"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/text"
)

type IssueCreate struct {
	Waits              core.IssueWaitsInput `json:"-" dispatch:"private"`
	Advances           []string             `json:"-" dispatch:"private"`
	assignee           *string
	title              string
	ParentKey          string `json:"-" dispatch:"private"`
	external           issueCreationExternal
	Existing           string `json:"-" dispatch:"private"`
	labels             []string
	Priority           *int                  `json:"-" dispatch:"private"`
	Components         *core.ComponentsInput `json:"-" dispatch:"private"`
	ComponentsProvided bool                  `json:"-" dispatch:"private"`
	repo               *string
	dueDate            *string
}

func (s *Server) ReadIssueCreate(ctx context.Context, q core.Queryer, caller core.IssueWriter, input CreateIssueInput, outage bool, warn func(string, ...string)) (IssueCreate, error) {
	var create IssueCreate
	var err error
	if create.Waits, err = resolveIssueWaits(input.waits); err != nil {
		return IssueCreate{}, err
	}
	if create.Advances, err = normalizeIssueAdvances(input.Advances); err != nil {
		return IssueCreate{}, err
	}
	if input.Unassigned {
		if create.assignee, _, err = parseIssueAssignee(ctx, q, input.Assignee, ""); err != nil {
			return IssueCreate{}, err
		}
		if create.assignee != nil {
			return IssueCreate{}, core.Errorf(apicode.InvalidIssue, "unassigned cannot be combined with a non-null assignee")
		}
	}
	create.title = strings.TrimSpace(pmdoc.LineFeeds(input.Title))
	if input.Parent != nil {
		create.ParentKey = strings.TrimSpace(*input.Parent)
	}
	if input.External != "" {
		if input.Project == "" {
			return IssueCreate{}, core.InputErrorf("project", apicode.InvalidIssue, "project is required when external is set")
		}
		if create.external, err = parseIssueCreationExternal(input.External); err != nil {
			return IssueCreate{}, err
		}
	}
	callerProject := caller.CallerProject
	if core.ProjectKeyPattern.MatchString(input.Project) {
		viewer, carried := core.ViewerFrom(ctx)
		if !carried {
			if viewer, err = access.Resolve(ctx, q, caller.Caller); err != nil {
				return IssueCreate{}, err
			}
		}
		if callerProject != "" {
			private, found, err := core.ProjectVisibility(ctx, q, input.Project)
			if err != nil {
				return IssueCreate{}, err
			}
			credential := access.Credential{Listed: []string{callerProject}, Restricted: viewer.Restricted}
			if !found || !access.CredentialCovers(credential, input.Project, private) {
				return IssueCreate{}, pgx.ErrNoRows
			}
		}
		if !access.SeesEveryRow(viewer) && !slices.Contains(viewer.Sees, input.Project) {
			return IssueCreate{}, pgx.ErrNoRows
		}
	}
	if (callerProject != "" || core.ViewerHidesRows(ctx)) && (create.ParentKey != "" || len(create.Waits.Targets) > 0) {
		if err := RefuseUnseenDependencies(ctx, q, callerProject, create.Waits, create.ParentKey); err != nil {
			return IssueCreate{}, err
		}
	}
	if input.External != "" {
		existing, err := resolveIssueRefOn(ctx, q, create.external.reference)
		if err == nil {
			create.Existing = existing
			return create, nil
		}
		if !errors.Is(err, pgx.ErrNoRows) {
			return IssueCreate{}, err
		}
		if create.title == "" {
			create.title = input.External
		}
	}
	if !core.ProjectKeyPattern.MatchString(input.Project) {
		return IssueCreate{}, core.InputErrorf("project", apicode.InvalidIssue, "%s", core.ProjectKeyProblem("project", input.Project))
	}
	if create.title == "" {
		return IssueCreate{}, core.InputErrorf("title", apicode.InvalidIssue, "title is required")
	}
	if length := text.Units16(create.title); length > contracts.IssueTitleMax {
		return IssueCreate{}, apiform.CapExceeded("title", length, contracts.IssueTitleMax)
	}
	if warn != nil {
		warn("labels", input.Labels...)
	}
	if create.labels, err = normalizeIssueLabels(input.Labels); err != nil {
		return IssueCreate{}, err
	}
	if create.Priority, _, err = parseIssuePriority(input.Priority); err != nil {
		return IssueCreate{}, err
	}
	if !outage {
		if _, err := RefuseP0WithoutScope(ctx, q, caller, input.Project, create.Priority, nil); err != nil {
			return IssueCreate{}, err
		}
	}
	if create.ParentKey != "" && create.Priority == nil {
		if _, err := RefuseNewChildP0WithoutScope(ctx, q, caller, input.Project, create.ParentKey); err != nil {
			return IssueCreate{}, err
		}
	}
	if !input.Unassigned {
		if create.assignee, _, err = parseIssueAssignee(ctx, q, input.Assignee, ""); err != nil {
			return IssueCreate{}, err
		}
	}
	if create.Components, create.ComponentsProvided, err = parseIssueComponents(input.Components); err != nil {
		return IssueCreate{}, err
	}
	if create.repo, _, err = core.ParseIssueRepo(input.Repo, "repo", apicode.InvalidIssue); err != nil {
		return IssueCreate{}, err
	}
	if create.dueDate, _, err = parseIssueDueDate(input.DueDate); err != nil {
		return IssueCreate{}, err
	}
	return create, nil
}
