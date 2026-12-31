package core

import (
	"context"
	"errors"
	"testing"
	"testing/synctest"
	"time"
)

func enterLargeBody(t *testing.T, bodies *LargeBodies, size int64) (leave func()) {
	t.Helper()
	leave, err := bodies.Enter(t.Context(), size)
	if err != nil {
		t.Fatalf("a body of %d bytes got no room: %v", size, err)
	}
	return leave
}

func TestLargeBodiesShareOneRoom(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		var bodies LargeBodies
		began := time.Now()
		first := enterLargeBody(t, &bodies, MaxJSONRequestBytes)
		for range LargeBodyRoom/MaxJSONRequestBytes - 1 {
			enterLargeBody(t, &bodies, MaxJSONRequestBytes)
		}
		if waited := time.Since(began); waited != 0 {
			t.Errorf("the bodies that fit waited %s", waited)
		}

		if _, err := bodies.Enter(t.Context(), LargeBodyBytes+1); !errors.Is(err, ErrRequestBodiesBusy) {
			t.Errorf("one more body: %v, want %v", err, ErrRequestBodiesBusy)
		}
		if waited := time.Since(began); waited != largeBodyWait {
			t.Errorf("one more body waited %s, want %s", waited, largeBodyWait)
		}

		var entered []int64
		for _, size := range []int64{MaxJSONRequestBytes, LargeBodyBytes + 1} {
			go func() {
				if _, err := bodies.Enter(t.Context(), size); err == nil {
					entered = append(entered, size)
				}
			}()
			synctest.Wait()
		}
		first()
		synctest.Wait()
		if len(entered) != 1 || entered[0] != MaxJSONRequestBytes {
			t.Errorf("the room went to %d, want the first that waited", entered)
		}
		time.Sleep(largeBodyWait)
	})
}

func TestALargeBodyLongerThanTheRoomTakesAllOfIt(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		var bodies LargeBodies
		enterLargeBody(t, &bodies, 2*LargeBodyRoom)()
		enterLargeBody(t, &bodies, LargeBodyRoom)()
	})
}

func TestALargeBodyWhoseRequestEndsStopsWaiting(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		var bodies LargeBodies
		leave := enterLargeBody(t, &bodies, LargeBodyRoom)
		ctx, cancel := context.WithTimeout(t.Context(), time.Second)
		defer cancel()
		if _, err := bodies.Enter(ctx, MaxJSONRequestBytes); !errors.Is(err, context.DeadlineExceeded) || errors.Is(err, ErrRequestBodiesBusy) {
			t.Errorf("a request that ended while it waited: %v, want its own end", err)
		}
		leave()
		enterLargeBody(t, &bodies, LargeBodyRoom)()
	})
}
