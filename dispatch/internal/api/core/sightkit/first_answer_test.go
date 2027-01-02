package sightkit

import (
	"context"
	"errors"
	"testing"

	"github.com/cybermonklabs/legion/dispatch/internal/api/core/wirekit"
)

func TestARepeatIsJudgedByWhatTheLastRoundOfItsFirstRunWasTold(t *testing.T) {
	t.Parallel()
	ctx, asked := wirekit.WithFirstAnswers(context.Background()), 0
	answers := []string{"open", "closed", "a third answer"}
	write := func(staleRounds int) (string, error) {
		return ResolveThenLock(ctx, func(ctx context.Context) (string, error) {
			return wirekit.FirstAnswer(ctx, "the pull request", func() (string, error) {
				asked++
				return answers[asked-1], nil
			})
		}, func(_ context.Context, answer string) (string, error) {
			if staleRounds--; staleRounds >= 0 {
				return "", ErrStaleResolution
			}
			return answer, nil
		}, errors.New("each round was stale"))
	}
	if answer, err := write(1); answer != "closed" || err != nil {
		t.Fatalf("the first run, whose first round is stale, is judged by %q, %v; want the second round's answer", answer, err)
	}
	if answer, err := write(0); answer != "closed" || err != nil || asked != 2 {
		t.Errorf("the repeat is judged by %q, %v after %d questions; want the last answer and no third question", answer, err, asked)
	}
}
