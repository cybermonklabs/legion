package projectaccess

import (
	"context"
	"errors"
	"time"

	"github.com/sjawhar/envoy/internal/cipher/record"
)

// MailAccess answers a live or kept project verdict with its original check time.
// A failed lookup without a kept verdict remains an error, never a refusal.
func MailAccess(ctx context.Context, access Access, project, person string) (Answer, error) {
	if client, ok := access.(*Client); ok {
		return client.mailAccess(ctx, project, person)
	}
	return access.Access(ctx, project, person)
}

// KeptMailAccess returns a project's last recorded verdict without waiting for Dispatch.
func KeptMailAccess(ctx context.Context, access Access, project, person string) (Answer, error) {
	if client, ok := access.(*Client); ok {
		if answer, found := client.cachedAnswer(accessKey{project: project, person: record.CanonicalLogin(person)}); found {
			if answer.projectNotFound {
				return Answer{}, &ProjectNotFoundError{Project: project, AskedAt: answer.at}
			}
			return answer.answer, nil
		}
		return client.keptMailAccess(ctx, project, person, ErrUnchecked)
	}
	return Answer{}, ErrUnchecked
}

type mailReadKey struct{}

func (c *Client) mailAccess(ctx context.Context, project, person string) (Answer, error) {
	ctx = context.WithValue(ctx, mailReadKey{}, true)
	read, cancel := context.WithTimeout(ctx, 500*time.Millisecond)
	answer, err := c.Access(read, project, person)
	cancel()
	if err == nil || errors.Is(err, ErrProjectNotFound) || c.kept == nil {
		return answer, err
	}
	return c.keptMailAccess(ctx, project, person, err)
}

func (c *Client) keptMailAccess(ctx context.Context, project, person string, cause error) (Answer, error) {
	if c.kept == nil {
		return Answer{}, cause
	}
	key := accessKey{project: project, person: record.CanonicalLogin(person)}
	standing, found, readErr := c.kept.keeper.KeptProjectStanding(ctx, key.person, key.project)
	c.mu.Lock()
	unkept, remembered := c.kept.unkeptProjects[key]
	exists, existsUnkept := c.kept.unkeptExists[key.project]
	private, privateUnkept := c.kept.unkeptPrivate[key.project]
	c.mu.Unlock()
	if remembered && (readErr != nil || !found || !unkept.Before(standing.AskedAt)) {
		return Answer{Project: project, Person: key.person, Visibility: VisibilityPrivate, AskedAt: unkept}, nil
	}
	if readErr != nil || !found {
		return Answer{}, cause
	}
	switch standing.Visibility {
	case "":
		if existsUnkept && !exists.Before(standing.AskedAt) {
			return Answer{}, cause
		}
		return Answer{}, &ProjectNotFoundError{Project: project, AskedAt: standing.AskedAt}
	case VisibilityPublic:
		if privateUnkept && !private.Before(standing.AskedAt) {
			return Answer{}, cause
		}
	case VisibilityPrivate:
	default:
		return Answer{}, cause
	}
	return Answer{Project: project, Person: key.person, Visibility: standing.Visibility, Visible: standing.Visible, AskedAt: standing.AskedAt}, nil
}
