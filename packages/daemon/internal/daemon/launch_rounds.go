package daemon

import (
	"context"

	"github.com/cybermonklabs/legion/packages/daemon/internal/claim"
	"github.com/cybermonklabs/legion/packages/daemon/internal/ghrepo"
	"github.com/cybermonklabs/legion/packages/daemon/internal/runtime"
)

type launchRounds struct {
	read   runtime.RoundPodEnds
	record runtime.LaunchTakes
	finish runtime.LaunchTook
}

func (l *launchRounds) bind(read runtime.RoundPodEnds, record runtime.LaunchTakes, finish runtime.LaunchTook) {
	l.read, l.record, l.finish = read, record, finish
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
	if l.finish != nil {
		l.finish(ctx, taken)
	}
}
