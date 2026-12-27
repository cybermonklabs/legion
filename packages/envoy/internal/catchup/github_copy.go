package catchup

import (
	"context"
	"errors"
	"fmt"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/githubevent"
	"github.com/sjawhar/envoy/listenerwire/native"
)

type copyVerdict uint8

const (
	copySend copyVerdict = iota
	copyWithhold
	copyWait
)

type copyKey struct {
	mailbox  string
	identity string
	seq      uint64
}

type copyWaitError struct {
	cause     waitCause
	project   string
	key       copyKey
	needs     []string
	authority string
	scope     contextScope
}

func (e *copyWaitError) Error() string {
	return fmt.Sprintf("project %s, cause %s: %s", e.project, e.cause, errVisibilityWait)
}

func (e *copyWaitError) Unwrap() error { return errVisibilityWait }

func githubKey(subject string) (string, error) {
	owner, repo, ok := githubevent.SubjectRepository(subject)
	if !ok {
		return "", nil
	}
	return native.RepositoryAuthoritySubject(owner, repo)
}

func listedVerdict(projects []string, permitted func(string) (bool, error)) (copyVerdict, error) {
	var missing *copyWaitError
	for _, project := range projects {
		allowed, err := permitted(project)
		if err == nil && allowed {
			return copySend, nil
		}
		if err == nil {
			continue
		}
		var wait *copyWaitError
		if !errors.As(err, &wait) {
			return copyWait, err
		}
		if missing == nil {
			missing = &copyWaitError{}
		}
		selected := firstCause(missing.cause, wait.cause)
		if selected != missing.cause {
			missing.project = project
		}
		missing.cause = selected
		missing.needs = append(missing.needs, project)
	}
	if missing != nil {
		return copyWait, missing
	}
	return copyWithhold, nil
}

func (s *Service) judgeGitHubCopy(ctx context.Context, conn *bus.Client, view passView, scope contextScope, frame native.Frame, data []byte) (copyVerdict, string, error) {
	item := frame.Item.Copy
	key, err := githubKey(item.OriginSubject)
	if err != nil {
		return copyWait, "", err
	}
	if key == "" {
		return copyWithhold, withheldNotInProject, nil
	}
	v := &visibilities{}
	notifications, err := s.newestStored(ctx, conn, v)
	if err != nil {
		return copyWait, "", err
	}
	copyID := copyKey{mailbox: frame.Subject, identity: frame.MailboxStreamID, seq: frame.Sequence}
	if decides, cause := view.decides(notifications.stream.identity, notifications.newest, visibilityFreshness); !decides {
		return copyWait, "", &copyWaitError{cause: cause, key: copyID, authority: key, scope: scope}
	}
	verdict, reason, err := s.githubCopyDecision(ctx, conn, view, notifications, scope, key, item.OriginSubject, data)
	if wait := (*copyWaitError)(nil); errors.As(err, &wait) {
		wait.key = copyID
		wait.authority = key
		wait.scope = scope
	}
	if verdict != copyWithhold {
		reason = ""
	}
	return verdict, reason, err
}

func (s *Service) githubCopyDecision(ctx context.Context, conn *bus.Client, view passView, notifications notificationsState, scope contextScope, key, subject string, data []byte) (copyVerdict, string, error) {
	set, restored, err := s.authoritySet(ctx, conn, view, notifications, key)
	if err != nil {
		return copyWait, "", err
	}
	if restored {
		return copyWait, "", &copyWaitError{cause: causeIdentity}
	}
	owner, repo, named, err := githubevent.Repository(subject, data)
	switch {
	case errors.Is(err, githubevent.ErrPrototypeKey):
		return copyWithhold, withheldPrototypeKey, nil
	case err != nil:
		return copyWithhold, withheldAmbiguousKey, nil
	case !named:
		return copyWithhold, withheldNotInProject, nil
	}
	var projects []string
	for _, repository := range set.Repositories {
		if githubevent.Named([]string{repository.Owner + "/" + repository.Repo}, owner, repo) {
			projects = repository.Projects
			break
		}
	}
	verdict, err := listedVerdict(projects, func(project string) (bool, error) {
		return copyProjectPermitted(view, notifications, scope, project, subject)
	})
	return verdict, withheldNotInProject, err
}

func (s *Service) countGitHubWithhold(reason string) {
	if reason != "" {
		s.githubWithheld.Inc([2]string{"reason", reason})
	}
}

func copyProjectPermitted(view passView, notifications notificationsState, scope contextScope, project, subject string) (bool, error) {
	public := scope.permits(project, subject, native.ProjectVisibilityPublic)
	if public == scope.permits(project, subject, native.ProjectVisibilityUnknown) {
		return public, nil
	}
	visibility, verdict, cause := view.decide(project, notifications.stream.identity, notifications.newest, visibilityFreshness)
	if verdict != passDecided {
		return false, &copyWaitError{cause: cause, project: project, needs: []string{project}}
	}
	return scope.permits(project, subject, visibility), nil
}
