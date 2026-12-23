package daemon

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/store"
)

type unansweredStart struct{ *releaseRecord }

func (unansweredStart) StartProjectRelease(ctx context.Context, _ string, _ func() time.Time, _ time.Duration) (store.ProjectRelease, []store.TakenOverIdleRelease, []store.ProjectReleaseClaim, error) {
	<-ctx.Done()
	return store.ProjectRelease{}, nil, nil, ctx.Err()
}

func TestAProjectReleaseStartTheStoreDoesNotAnswerGivesUpAtItsOwnDeadline(t *testing.T) {
	t.Parallel()
	mark := &projectRelease{}
	r := &projectReleaser{ctx: context.Background(), project: "legion", mark: mark, store: unansweredStart{&releaseRecord{}},
		pods: &releasePods{}, defaultBound: time.Minute, now: time.Now, log: quietLogger()}
	request, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	began := time.Now()
	_, started, err := r.Start(request, 10*time.Second, false)
	took := time.Since(began)
	if !errors.Is(err, context.DeadlineExceeded) || started {
		t.Fatalf("Start whose store never answered = started %v, %v; want the deadline's error", started, err)
	}
	if took < projectReleaseStartFloor || took > 30*time.Second || request.Err() != nil {
		t.Fatalf("Start whose store never answered answered after %s, the request %v; want at least %s, the start's deadline for a bound of 10s, and well before the request's minute ended",
			took, request.Err(), projectReleaseStartFloor)
	}
	if mark.held() {
		t.Fatal("the start that answered an error left the mark held, which holds every start of the project until the next boot")
	}
	if round := r.AskRound(); round != "" {
		t.Fatalf("the start that answered an error asks under %q, want no round", round)
	}
}
