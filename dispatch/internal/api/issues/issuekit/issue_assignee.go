package issuekit

import (
	"context"
	"encoding/json"

	"strings"

	"github.com/cybermonklabs/legion/dispatch/internal/api/apicode"
	"github.com/cybermonklabs/legion/dispatch/internal/api/core"
	"github.com/cybermonklabs/legion/dispatch/internal/model"
	"github.com/cybermonklabs/legion/dispatch/internal/platform/apiform"
)

func defaultAssignee(actor model.Actor, parent *string, projectDefault string) *string {
	if login, acts := core.ActorPerson(actor); acts {
		return &login
	}
	if parent != nil {
		return parent
	}
	return &projectDefault
}

func parseIssueAssignee(ctx context.Context, q core.Queryer, raw json.RawMessage, issueKey string) (assignee *string, provided bool, err error) {
	return apiform.TriState(raw, nil, func(raw json.RawMessage) (*string, error) {
		var login string
		if err := json.Unmarshal(raw, &login); err != nil {
			return nil, core.Errorf(apicode.InvalidIssue, "assignee must be a person's email or null")
		}
		canonical, err := AllowedProjectLogin(ctx, q, login, func() (string, error) {
			project, _, err := core.IssueProject(ctx, q, issueKey)
			return project, err
		})
		if err != nil {
			return nil, err
		}
		return &canonical, nil
	})
}

func AllowedProjectLogin(ctx context.Context, q core.Queryer, login string, targetProject func() (string, error)) (string, error) {
	viewer, restricted := core.RestrictedPersonViewer(ctx)
	if !restricted {
		return core.AllowedLogin(ctx, q, login)
	}
	defer core.AuthTimeOf(ctx).Span()()
	canonical := model.CanonicalLogin(login)
	if canonical != "" {
		project, err := targetProject()
		if err != nil {
			return "", err
		}
		people, err := core.ProjectNamedPeople(ctx, q, viewer, project, []string{canonical})
		if err != nil {
			return "", err
		}
		if len(people) != 0 {
			return canonical, nil
		}
	}
	return "", notAvailable(login)
}

func notAvailable(login string) error {
	return core.Errorf(apicode.AssigneeNotAllowed, "%q is not an available assignee on this project", strings.TrimSpace(login))
}

// MayNotBeAsked is the refusal of an ask that would wait on a person who does not read its project. named is what the
// request names in asked_of, or nil where it names nobody. A limited member reads
// what AllowedProjectLogin says of any email it refuses them, and no name that they did not give.
func MayNotBeAsked(ctx context.Context, named *string, person string) error {
	_, restricted := core.RestrictedPersonViewer(ctx)
	switch {
	case named != nil && restricted:
		return notAvailable(*named)
	case named != nil:
		return core.Errorf(apicode.AssigneeNotAllowed, "%q can't read this project, so the question would never reach them: name somebody who can", strings.TrimSpace(*named))
	case restricted:
		return core.Errorf(apicode.AssigneeNotAllowed, "the question names nobody, and the person it would wait on can't read this project: name somebody who can in asked_of")
	}
	return core.Errorf(apicode.AssigneeNotAllowed, "the question names nobody, and %q, whom it would wait on, can't read this project: name somebody who can in asked_of", person)
}
