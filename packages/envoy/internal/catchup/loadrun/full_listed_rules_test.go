//go:build catchupload

package loadrun

import (
	"context"
	"errors"
	"testing"
	"testing/synctest"
	"time"
)

// TestFullListed lists a stream whose last write has number 9 from a server that comes to it after the time of the case.
func TestFullListed(t *testing.T) {
	broken := errors.New("no answer")
	for _, row := range []struct {
		name  string
		level time.Duration
		err   error
		held  int
	}{
		{"the server is level", 0, nil, 2},
		{"the server is behind for a second", time.Second, nil, 2},
		{"the server never comes to the last write", time.Hour, nil, 0},
		{"the server does not answer", 0, broken, 0},
	} {
		synctest.Test(t, func(t *testing.T) {
			began := time.Now()
			held, err := fullListed(t.Context(), 9, func() (map[string]uint64, error) {
				switch {
				case row.err != nil:
					return nil, row.err
				case time.Since(began) < row.level:
					return map[string]uint64{"a": 7}, nil
				default:
					return map[string]uint64{"a": 7, "b": 9}, nil
				}
			})
			if len(held) != row.held || !errors.Is(err, row.err) {
				t.Errorf("%s: the listing has %v, %v", row.name, held, err)
			}
			if took := time.Since(began); took > fullListWithin+time.Second {
				t.Errorf("%s: the listing took %s", row.name, took)
			}
		})
	}
	ctx, stop := context.WithCancel(t.Context())
	stop()
	if _, err := fullListed(ctx, 9, func() (map[string]uint64, error) { return nil, ctx.Err() }); !errors.Is(err, context.Canceled) {
		t.Errorf("a listing after the end of the run gives %v", err)
	}
}
