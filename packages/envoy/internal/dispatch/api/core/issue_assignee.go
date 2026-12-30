package core

import (
	"context"
	"encoding/json"
	"fmt"

	"slices"
	"strings"

	"github.com/sjawhar/envoy/internal/ciphertoken"
	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/platform/apiform"
)

func ActorPerson(actor model.Actor) (string, bool) {
	if actor.Kind == "user" {
		return model.CanonicalLogin(actor.ID), true
	}
	if actor.Owner != nil {
		return model.CanonicalLogin(*actor.Owner), true
	}
	return "", false
}

func defaultAssignee(actor model.Actor, parent *string, projectDefault string) *string {
	if login, acts := ActorPerson(actor); acts {
		return &login
	}
	if parent != nil {
		return parent
	}
	return &projectDefault
}

func WhoamiScopes(credential *model.Credential) []string {
	switch {
	case credential == nil:
		return []string{}
	case credential.DeploysOnly:
		return []string{ciphertoken.ScopeDeploys}
	case credential.ReadOnly:
		return append(slices.Clip(credential.Scopes), model.ScopeRead)
	case len(credential.Scopes) == 0:
		return []string{}
	}
	return credential.Scopes
}

func MemberKindOf(viewer model.Viewer, resolved bool) *string {
	switch {
	case !resolved || viewer.Person == "":
		return nil
	case viewer.Restricted:
		return new(string(model.MemberRestricted))
	}
	return new(string(model.MemberFull))
}

func parseIssueAssignee(ctx context.Context, q Queryer, raw json.RawMessage, issueKey string) (assignee *string, provided bool, err error) {
	return apiform.TriState(raw, nil, func(raw json.RawMessage) (*string, error) {
		var login string
		if err := json.Unmarshal(raw, &login); err != nil {
			return nil, Errorf(apicode.InvalidIssue, "assignee must be a person's email or null")
		}
		canonical, err := AllowedProjectLogin(ctx, q, login, func() (string, error) {
			project, _, _, err := IssueProject(ctx, q, issueKey)
			return project, err
		})
		if err != nil {
			return nil, err
		}
		return &canonical, nil
	})
}

func AllowedLogin(ctx context.Context, q Queryer, login string) (string, error) {
	canonical := model.CanonicalLogin(login)
	known, err := signedIn(ctx, q, canonical)
	if err != nil {
		return "", err
	}
	if !known {
		return "", Errorf(apicode.AssigneeNotAllowed, "%q has not signed in to Dispatch", strings.TrimSpace(login))
	}
	return canonical, nil
}

// WaitingOnLogin is the login of a person whose asks ctx's reader lists. A limited member is not told whether that
// person has signed in, so for them a login of nobody passes too and lists nothing.
func WaitingOnLogin(ctx context.Context, q Queryer, login string) (string, error) {
	if _, limited := RestrictedPersonViewer(ctx); limited {
		return model.CanonicalLogin(login), nil
	}
	return AllowedLogin(ctx, q, login)
}

// RequireAskRecipientReadsProject refuses canonical, the login that the caller submitted as an ask's recipient, where
// that person may not read project. A limited member gets the refusal of a person whom AllowedProjectLogin does not
// know, so it does not tell them that the person exists. An empty project refuses nobody.
func RequireAskRecipientReadsProject(ctx context.Context, q Queryer, submitted, canonical, project string) error {
	if project == "" {
		return nil
	}
	recipient, err := access.Resolve(ctx, q, model.BrowserActor(canonical))
	if err != nil {
		return err
	}
	if recipient.Reads(project) {
		return nil
	}
	if _, limited := RestrictedPersonViewer(ctx); limited {
		return assigneeNotAvailable(submitted)
	}
	return Errorf(apicode.AssigneeNotAllowed, "%q cannot read this project", strings.TrimSpace(submitted))
}

func assigneeNotAvailable(login string) error {
	return Errorf(apicode.AssigneeNotAllowed, "%q is not an available assignee on this project", strings.TrimSpace(login))
}

func AllowedProjectLogin(ctx context.Context, q Queryer, login string, targetProject func() (string, error)) (string, error) {
	viewer, restricted := RestrictedPersonViewer(ctx)
	if !restricted {
		return AllowedLogin(ctx, q, login)
	}
	canonical := model.CanonicalLogin(login)
	if canonical != "" {
		project, err := targetProject()
		if err != nil {
			return "", err
		}
		people, err := ProjectNamedPeople(ctx, q, viewer, project, []string{canonical})
		if err != nil {
			return "", err
		}
		if len(people) != 0 {
			return canonical, nil
		}
	}
	return "", assigneeNotAvailable(login)
}

func signedIn(ctx context.Context, q Queryer, canonical string) (bool, error) {
	if canonical == "" {
		return false, nil
	}
	var known bool
	if err := q.QueryRow(ctx, `select exists(select 1 from people where email = $1)`, canonical).Scan(&known); err != nil {
		return false, fmt.Errorf("read whether a person has signed in: %w", err)
	}
	return known, nil
}
