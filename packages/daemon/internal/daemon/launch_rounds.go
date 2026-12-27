package daemon

import (
	"context"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/ghrepo"
	"github.com/sjawhar/legion/daemon/internal/runtime"
)

type launchRounds struct {
	read   runtime.RoundPodEnds
	end    runtime.RoundPodTook
	record runtime.LaunchTakes
	tell   runtime.LaunchTook
}

func (l *launchRounds) bind(read runtime.RoundPodEnds, end runtime.RoundPodTook, record runtime.LaunchTakes, tell runtime.LaunchTook) {
	l.read, l.end, l.record, l.tell = read, end, record, tell
}

func (l *launchRounds) ends(ctx context.Context, token claim.Token, podUID string, repo ghrepo.Repository) (bool, error) {
	if l.read == nil {
		return false, nil
	}
	return l.read(ctx, token, podUID, repo)
}

func (l *launchRounds) ended(ctx context.Context, podUID string, failed error) {
	if l.end != nil {
		l.end(ctx, podUID, failed)
	}
}

func (l *launchRounds) takes(ctx context.Context, taken runtime.TakenPod) error {
	if l.record == nil {
		return nil
	}
	return l.record(ctx, taken)
}

func (l *launchRounds) took(ctx context.Context, taken runtime.TakenPod) {
	if l.tell != nil {
		l.tell(ctx, taken)
	}
}
