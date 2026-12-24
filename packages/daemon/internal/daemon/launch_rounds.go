package daemon

import (
	"context"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/ghrepo"
	"github.com/sjawhar/legion/daemon/internal/runtime"
)

type launchRounds struct {
	read   runtime.RoundPodEnds
	record runtime.LaunchTakes
	tell   runtime.LaunchTook
	covers runtime.PauseStopCovers
	keep   runtime.PauseStopKept
}

func (l *launchRounds) bind(read runtime.RoundPodEnds, record runtime.LaunchTakes, tell runtime.LaunchTook, covers runtime.PauseStopCovers, keep runtime.PauseStopKept) {
	l.read, l.record, l.tell, l.covers, l.keep = read, record, tell, covers, keep
}

func (l *launchRounds) ends(ctx context.Context, token claim.Token, podUID string, repo ghrepo.Repository) (bool, error) {
	if l.read == nil {
		return false, nil
	}
	return l.read(ctx, token, podUID, repo)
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

func (l *launchRounds) stopCovers(ctx context.Context, token claim.Token, issue, podUID string) (runtime.PauseStopAnswer, error) {
	if l.covers == nil {
		return runtime.PauseStopAnswer{}, nil
	}
	return l.covers(ctx, token, issue, podUID)
}

func (l *launchRounds) kept(ctx context.Context, kept runtime.KeptPod) {
	if l.keep != nil {
		l.keep(ctx, kept)
	}
}
