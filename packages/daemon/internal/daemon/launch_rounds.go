package daemon

import (
	"context"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/ghrepo"
	"github.com/sjawhar/legion/daemon/internal/runtime"
)

type launchRounds struct {
	read   runtime.RoundPodEnds
	take   runtime.StartTakesPod
	record runtime.LaunchTakes
	tell   runtime.LaunchTook
}

func (l *launchRounds) bind(read runtime.RoundPodEnds, take runtime.StartTakesPod, record runtime.LaunchTakes, tell runtime.LaunchTook) {
	l.read, l.take, l.record, l.tell = read, take, record, tell
}

func (l *launchRounds) startTakes(token claim.Token, podUID string) runtime.PodTaking {
	if l.take == nil {
		return runtime.PodTaking{Held: "the daemon has not read its claims yet"}
	}
	return l.take(token, podUID)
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
