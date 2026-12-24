package catchup

import (
	"context"
	"errors"
	"strings"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/listenerwire/native"
)

func (s *Service) ownCopyVerdict(ctx context.Context, conn *bus.Client, view passView, scope contextScope, frame native.Frame, data []byte) (copyVerdict, error) {
	item := frame.Item.Copy
	if frame.Item.Type != native.ItemTypeCopy || item == nil {
		return copySend, nil
	}
	if strings.HasPrefix(item.OriginSubject, contracts.GithubTopicPrefix) {
		return s.githubCopyVerdict(ctx, conn, view, scope, frame, data)
	}
	v := &visibilities{}
	public := scope.permits(item.OriginProject, item.OriginSubject, native.ProjectVisibilityPublic)
	if public == scope.permits(item.OriginProject, item.OriginSubject, native.ProjectVisibilityUnknown) {
		if public {
			return copySend, nil
		}
		return copyWithhold, nil
	}
	notifications, err := s.newestStored(ctx, conn, v)
	if err != nil {
		return copyWait, err
	}
	allowed, err := copyProjectPermitted(view, notifications, scope, item.OriginProject, item.OriginSubject)
	if err != nil {
		return copyWait, err
	}
	if allowed {
		return copySend, nil
	}
	return copyWithhold, nil
}

// copyView is the replica's applied copy once a read of the copies for the caller has applied what
// it found (newestPass), with what the replica's newest read of the copies found, the caller's or a
// later one, without which no copy decides (passView.decides).
func (s *Service) copyView(ctx context.Context, conn *bus.Client) (passView, error) {
	v := &visibilities{}
	if _, err := s.newestPass(ctx, conn, v); err != nil {
		return passView{}, err
	}
	return *v.view, nil
}

func (s *Service) decisionView(ctx context.Context, conn *bus.Client, view *passView) (passView, error) {
	if view != nil {
		return *view, nil
	}
	return s.copyView(ctx, conn)
}

func (s *Service) logCopyWait(sid, cid, read string, err error) {
	var wait *copyWaitError
	if errors.As(err, &wait) {
		s.visibilityWaits.record(sid, cid, read, wait.key, wait)
		s.logger.Warn("catch-up waits before an undecided copy", "sid", sid, "ctx", cid, "project", wait.project, "cause", wait.cause, "read", read)
	}
}
