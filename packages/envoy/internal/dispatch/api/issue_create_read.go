package api

import (
	"context"
	"errors"
	"strings"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/itemblocks"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
)

// issueCreate is what a create reads of its body and of the stored rows before its near-copy
// gate (readIssueCreate): its dependency list, the priorities it advances, its assignee, its
// title as stored, its parent ("" for none), the GitHub issue an import names, the issue an
// import already linked (existing, which the create answers in place of a new one, "" for none),
// its labels, priority, components, repository and due date.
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

// readIssueCreate reads input, a create's body whose project is trimmed, for caller, the writer
// refuseIssueCreateWithoutScope passed, on q, and refuses it as createIssueFrom does before its
// near-copy gate, in its order: the write reads on the pool, and a capability check of the create
// on its read-only transaction. outage is the create of the outage route, which the p0 check of
// its own priority does not hold, as the write's check under the lock does not.
func (s *server) readIssueCreate(ctx context.Context, q queryer, caller issueWriter, input createIssueInput, outage bool) (issueCreate, error) {
	var create issueCreate
	var err error
	if create.waits, err = resolveIssueWaits(input.waits); err != nil {
		return issueCreate{}, err
	}
	if create.advances, err = normalizeIssueAdvances(input.Advances); err != nil {
		return issueCreate{}, err
	}
	if input.Unassigned {
		// Validate before an existing external reference can return its issue.
		if create.assignee, _, err = parseIssueAssignee(ctx, q, input.Assignee); err != nil {
			return issueCreate{}, err
		}
		if create.assignee != nil {
			return issueCreate{}, errorf(apicode.InvalidIssue, "unassigned cannot be combined with a non-null assignee")
		}
	}
	// The title is stored with line feeds alone (pmdoc.LineFeeds), as every text a write stores
	// is, read so before it is trimmed, so the duplicate check and the near-copy row read the title
	// the issue stores.
	create.title = strings.TrimSpace(pmdoc.LineFeeds(input.Title))
	if input.Parent != nil {
		create.parentKey = strings.TrimSpace(*input.Parent)
	}
	if input.External != "" {
		// An import names its project in the body, as every other create does: Dispatch finds
		// no project from a repository. The refusal comes before the scope check and before the
		// ref is resolved, so a create that names no project reads nothing and writes nothing.
		if input.Project == "" {
			return issueCreate{}, errorf(apicode.InvalidIssue, "project is required when external is set")
		}
		if create.externalRepo, create.externalNumber, err = externalRef(input.External); err != nil {
			return issueCreate{}, err
		}
	}
	// The one write whose project its address does not name, so withinProjectScope leaves it
	// here by its class (scopeProjectInBody). It runs once the body's project is read, and so
	// before the external ref is resolved to an issue already imported. Nothing is written before
	// this point. A credential that names one project cannot create in a private project it does
	// not name, whose visibility one statement reads here (projectVisibility). Such a caller gets
	// here the 404 NOT_FOUND of a project that does not exist (pgx.ErrNoRows) for that project and
	// for a project that no row holds. The checks before this one read no project, so the two get
	// one answer whatever else the body holds, and the caller cannot tell them apart. It is refused
	// here, so it is never answered with that project's issue, which
	// respondWithExistingExternalIssue would also record a related-check outcome on. A key that is
	// empty or not a project key is left to its 400 below. callerProject is empty for a credential
	// that names none, which is answered as before. The dependency lock step, the parent's read
	// and writeBlockedBy below read it again, because neither a blocked_by target's project nor
	// the parent's is part of this address.
	callerProject := caller.callerProject
	if callerProject != "" && projectKeyPattern.MatchString(input.Project) {
		private, found, err := projectVisibility(ctx, q, input.Project)
		if err != nil {
			return issueCreate{}, err
		}
		if !found || !access.CredentialCovers(access.Credential{Listed: []string{callerProject}}, input.Project, private) {
			return issueCreate{}, pgx.ErrNoRows
		}
	}
	// A scoped caller is asked here too about a parent or a blocked_by target
	// (foreignDependencyTargets), with no lock held, before the near-copy gate and every other
	// write before the transaction, so a create it may not make records no near-copy check. A
	// parent or a target that no issue holds, or of a private project that the credential does
	// not name, gets here the 400 of a parent or a target that does not exist. The lock step and
	// the reads under the locks ask again, the final check.
	if callerProject != "" && (create.parentKey != "" || len(create.waits.targets) > 0) {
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
				return issueCreate{}, errorf(apicode.ExternalProjectMismatch,
					"%s is already linked to %s of project %s, so it cannot be imported into project %s",
					input.External, existing, existingProject, input.Project)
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
	// Before the duplicate check, which reads the new title against every title in the project.
	if length := itemblocks.Units16(create.title); length > contracts.IssueTitleMax {
		return issueCreate{}, capExceededError("title", length, contracts.IssueTitleMax)
	}
	if create.labels, err = normalizeIssueLabels(input.Labels); err != nil {
		return issueCreate{}, err
	}
	if create.priority, _, err = parseIssuePriority(input.Priority); err != nil {
		return issueCreate{}, err
	}
	// A create that names priority 0 makes its new issue's own priority P0. It needs
	// the p0 scope or the written project's controller authority (p0_scope.go).
	// Check after answering an external ref Dispatch already imported, which makes
	// no new issue and changes no priority, and before the near-copy gate, which writes a
	// near_copy_checks row at its 409, and before everything else the create writes.
	if !outage {
		if _, err := refuseP0WithoutScope(ctx, q, caller, input.Project, create.priority, nil); err != nil {
			return issueCreate{}, err
		}
	}
	// A create that inherits P0 also permits the parent's architect. Ask first here, before the
	// near-copy gate; only the check in the transaction grants authority.
	if create.parentKey != "" && create.priority == nil {
		if _, err := refuseNewChildP0WithoutScope(ctx, q, caller, input.Project, create.parentKey); err != nil {
			return issueCreate{}, err
		}
	}
	// A create that did not request unassignment retains the existing assignee parsing order,
	// including an already-imported external issue's early return.
	if !input.Unassigned {
		if create.assignee, _, err = parseIssueAssignee(ctx, q, input.Assignee); err != nil {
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
