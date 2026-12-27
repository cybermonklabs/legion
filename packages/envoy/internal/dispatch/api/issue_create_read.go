package api

import (
	"context"
	"errors"
	"fmt"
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
	waits                        issueWaitsInput
	advances                     []string
	assignee                     *string
	title                        string
	parentKey                    string
	externalRepo, externalNumber string
	existing                     string
	labels                       []string
	priority                     *int
	components                   *componentsInput
	componentsProvided           bool
	repo                         *string
	dueDate                      *string
}

func (s *server) readIssueCreate(ctx context.Context, q queryer, caller issueWriter, input createIssueInput, outage bool) (issueCreate, error) {
	return s.readIssueCreateWithWarnings(ctx, q, caller, input, outage, nil)
}

func (s *server) readIssueCreateWithWarnings(ctx context.Context, q queryer, caller issueWriter, input createIssueInput, outage bool, warn func(string, ...string)) (issueCreate, error) {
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
			return issueCreate{}, errorf(apicode.InvalidIssue, "unassigned cannot be combined with a non-null assignee")
		}
	}
	create.title = strings.TrimSpace(pmdoc.LineFeeds(input.Title))
	if input.Parent != nil {
		create.parentKey = strings.TrimSpace(*input.Parent)
	}
	if input.External != "" {
		if input.Project == "" {
			return issueCreate{}, errorf(apicode.InvalidIssue, "project is required when external is set")
		}
		if create.externalRepo, create.externalNumber, err = externalRef(input.External); err != nil {
			return issueCreate{}, err
		}
	}
	callerProject := caller.callerProject
	if projectKeyPattern.MatchString(input.Project) {
		viewer, carried := viewerFrom(ctx)
		if !carried {
			if viewer, err = access.Resolve(ctx, q, caller.caller); err != nil {
				return issueCreate{}, err
			}
		}
		if callerProject != "" {
			private, found, err := projectVisibility(ctx, q, input.Project)
			if err != nil {
				return issueCreate{}, err
			}
			credential := access.Credential{Listed: []string{callerProject}, Restricted: viewer.Restricted}
			if !found || !access.CredentialCovers(credential, input.Project, private) {
				return issueCreate{}, pgx.ErrNoRows
			}
		}
		if !viewerSeesEveryRow(viewer) && !slices.Contains(viewer.Sees, input.Project) {
			return issueCreate{}, pgx.ErrNoRows
		}
	}
	if (callerProject != "" || viewerHidesRows(ctx)) && (create.parentKey != "" || len(create.waits.targets) > 0) {
		if _, err := foreignDependencyTargets(ctx, q, input.Project, callerProject, create.waits, create.parentKey); err != nil {
			return issueCreate{}, err
		}
	}
	if input.External != "" {
		existing, err := resolveIssueRef(ctx, q, input.External)
		if err == nil {
			var existingProject string
			if err := q.QueryRow(ctx, `
				select project_key from issues where key = $1
			`, existing).Scan(&existingProject); err != nil {
				return issueCreate{}, err
			}
			if existingProject != input.Project {
				linked := fmt.Sprintf("%s of project %s", existing, existingProject)
				if viewer, held := viewerFrom(ctx); held && !viewerSeesEveryRow(viewer) && !slices.Contains(viewer.Sees, existingProject) {
					linked = "an issue of another project"
				}
				return issueCreate{}, errorf(apicode.ExternalProjectMismatch,
					"%s is already linked to %s, so it cannot be imported into project %s", input.External, linked, input.Project)
			}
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
	if !projectKeyPattern.MatchString(input.Project) {
		return issueCreate{}, errorf(apicode.InvalidIssue, "%s", projectKeyProblem("project", input.Project))
	}
	if create.title == "" {
		return issueCreate{}, errorf(apicode.InvalidIssue, "title is required")
	}
	if length := text.Units16(create.title); length > contracts.IssueTitleMax {
		return issueCreate{}, capExceededError("title", length, contracts.IssueTitleMax)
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
	if create.repo, _, err = parseIssueRepo(input.Repo, "repo", apicode.InvalidIssue); err != nil {
		return issueCreate{}, err
	}
	if create.dueDate, _, err = parseIssueDueDate(input.DueDate); err != nil {
		return issueCreate{}, err
	}
	return create, nil
}
