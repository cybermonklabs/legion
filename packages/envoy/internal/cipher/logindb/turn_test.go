package logindb_test

import (
	"context"
	"errors"
	"testing"
	"testing/synctest"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/internal/cipher/logindb"
)

func TestACopyAwaitsItsTurnForAMinuteAfterTheLastWordOfAnother(t *testing.T) {
	t.Parallel()
	const long, pause = 10 * time.Minute, 2 * time.Second
	answers := func(serves bool) func(context.Context, int) (bool, error) {
		return func(context.Context, int) (bool, error) { return serves, nil }
	}
	none, another := answers(false), answers(true)
	fails := func(context.Context, int) (bool, error) { return false, errors.New("no answer") }
	hangs := func(ctx context.Context, _ int) (bool, error) {
		<-ctx.Done()
		return false, ctx.Err()
	}
	inTurn := func(one, other func(context.Context, int) (bool, error)) func(context.Context, int) (bool, error) {
		return func(ctx context.Context, asked int) (bool, error) {
			if asked%2 == 0 {
				return one(ctx, asked)
			}
			return other(ctx, asked)
		}
	}
	for name, row := range map[string]struct {
		first       func(ctx context.Context, asked int) (bool, error)
		lasts       time.Duration
		then        func(ctx context.Context, asked int) (bool, error)
		least, most time.Duration
	}{
		"no-other-one-serves":                          {then: none, least: time.Minute, most: time.Minute},
		"no-question-is-answered":                      {then: fails, least: time.Minute, most: time.Minute},
		"each-question-hangs":                          {then: hangs, least: time.Minute, most: time.Minute},
		"answers-and-failures-in-turn-with-nobody":     {then: inTurn(none, fails), least: time.Minute, most: time.Minute},
		"another-one-serves-and-then-none":             {another, long, none, long + time.Minute - pause, long + time.Minute},
		"another-one-serves-and-then-nobody-says":      {another, long, hangs, long + time.Minute - pause, long + time.Minute},
		"an-older-one-serves-with-failures-in-between": {inTurn(another, fails), long, none, long + time.Minute - 2*pause, long + time.Minute},
		"another-one-is-silent-for-less-than-a-minute": {inTurn(fails, none), 50 * time.Second, another, long, long},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				ctx, end := context.WithTimeout(t.Context(), long+time.Minute)
				defer end()
				if row.least == long {
					ctx, end = context.WithTimeout(t.Context(), long)
					defer end()
				}
				began, asked := time.Now(), 0
				err := logindb.AwaitTurn(ctx, func(ctx context.Context) (bool, error) {
					asked++
					if time.Since(began) < row.lasts {
						return row.first(ctx, asked)
					}
					return row.then(ctx, asked)
				})
				if row.least == long {
					require.ErrorIs(t, err, context.DeadlineExceeded, "the wait of a copy beside one that serves to the end")
				} else {
					require.NoError(t, err)
				}
				took := time.Since(began)
				require.GreaterOrEqual(t, took, row.least, "the time until this copy went on")
				require.LessOrEqual(t, took, row.most, "the time until this copy went on")
			})
		})
	}
}
