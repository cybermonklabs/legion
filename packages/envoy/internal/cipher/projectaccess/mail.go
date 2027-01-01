package projectaccess

import (
	"context"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/record"
	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/store"
)

// MailAnswerWait is the most that LiveMailAccess waits for Dispatch's answer.
const MailAnswerWait = 500 * time.Millisecond

// LiveMailAccess answers from Dispatch or its current cache without reading kept standing. Neither it nor
// KeptMailAccess compares the cache with the counts of losses: their caller asks for a token that the
// database has just called active, and a loss of its person's access ends the token.
// checked is true only when Dispatch was asked.
func LiveMailAccess(ctx context.Context, access Access, project, person string) (answer Answer, checked bool, err error) {
	if client, ok := access.(*Client); ok {
		if cached, found := client.cachedAnswer(accessKey{project: project, person: record.CanonicalLogin(person)}); found {
			if cached.projectNotFound {
				return Answer{}, false, &ProjectNotFoundError{Project: project, AskedAt: cached.at}
			}
			return cached.answer, false, nil
		}
	}
	ctx = context.WithValue(Fresh(ctx), mailReadKey{}, true)
	read, cancel := context.WithTimeout(ctx, MailAnswerWait)
	defer cancel()
	answer, err = access.Access(read, project, person)
	return answer, true, err
}

// KeptMailAccess returns a project's last recorded verdict without waiting for Dispatch.
// Once ctx has ended, it answers from this client's memory alone and starts no store read.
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

func (c *Client) keptMailAccess(ctx context.Context, project, person string, cause error) (Answer, error) {
	if c.kept == nil {
		return Answer{}, cause
	}
	key := accessKey{project: project, person: record.CanonicalLogin(person)}
	var standing store.ProjectStanding
	var found bool
	readErr := ctx.Err()
	if readErr == nil {
		standing, found, readErr = c.kept.keeper.KeptProjectStanding(ctx, key.person, key.project)
	}
	c.mu.Lock()
	unkept, remembered := c.kept.unkeptProjects[key]
	missingAt, missingUnkept := c.kept.unkeptMissing[key.project]
	exists, existsUnkept := c.kept.unkeptExists[key.project]
	private, privateUnkept := c.kept.unkeptPrivate[key.project]
	c.mu.Unlock()
	if missingUnkept && (readErr != nil || !found || !missingAt.Before(standing.AskedAt)) {
		standing, found, readErr = store.ProjectStanding{AskedAt: missingAt}, true, nil
	}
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
