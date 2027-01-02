package core

import (
	"context"
	"errors"
	"io"
	"strings"
	"sync"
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

func TestFreeRoomIsTakenHoweverShortTheWait(t *testing.T) {
	t.Parallel()
	bodies := LargeBodies{Wait: time.Nanosecond}
	enterLargeBody(t, &bodies, LargeBodyRoom)()
}

func TestALargeBodyLongerThanTheRoomTakesAllOfIt(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		var bodies LargeBodies
		leave := enterLargeBody(t, &bodies, 2*LargeBodyRoom)
		if _, err := bodies.Enter(t.Context(), 1); !errors.Is(err, ErrRequestBodiesBusy) {
			t.Errorf("one byte beside a body that is longer than the room: %v, want %v", err, ErrRequestBodiesBusy)
		}
		leave()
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

func TestALargeBodyWhoseRequestHasEndedTakesNoFreeRoom(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		var bodies LargeBodies
		ctx, cancel := context.WithCancel(t.Context())
		cancel()
		if _, err := bodies.Enter(ctx, MaxJSONRequestBytes); !errors.Is(err, context.Canceled) || errors.Is(err, ErrRequestBodiesBusy) {
			t.Errorf("a request that had ended before it asked for free room: %v, want its own end", err)
		}
		enterLargeBody(t, &bodies, LargeBodyRoom)()
	})
}

func TestTheBytesOfLargeBodiesHaveALimit(t *testing.T) {
	t.Parallel()
	var bodies LargeBodies
	var most sync.WaitGroup
	for range largeBodiesKept / MaxJSONRequestBytes {
		most.Go(func() {
			if err := bodies.Keep(MaxJSONRequestBytes); err != nil {
				t.Errorf("a body within the limit: %v", err)
			}
		})
	}
	most.Wait()
	if err := bodies.Keep(1); !errors.Is(err, ErrRequestBodiesBusy) {
		t.Errorf("one byte more: %v, want %v", err, ErrRequestBodiesBusy)
	}
	bodies.GiveBack(1)
	if err := bodies.Keep(1); err != nil {
		t.Errorf("a byte in the place of one that was given back: %v", err)
	}
	if kept := bodies.Kept(); kept != largeBodiesKept {
		t.Errorf("the bodies keep %d bytes, want %d", kept, largeBodiesKept)
	}
}

type decodedJSON struct{ decoded bool }

func (d *decodedJSON) UnmarshalJSON([]byte) error {
	d.decoded = true
	return nil
}

func TestARefusedJSONBodyIsNotDecoded(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name    string
		end     error
		decoded bool
	}{
		{"refused", RefusedBodyError{Refusal: ErrRequestBodiesBusy}, false},
		{"cut after its value", io.ErrUnexpectedEOF, true},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			var value decodedJSON
			if _, err := DecodeJSONValue(io.MultiReader(strings.NewReader("{} "), endsWith{row.end}), &value, ErrJSONTooLarge); err == nil {
				t.Error("the body was accepted")
			}
			if value.decoded != row.decoded {
				t.Errorf("decoded = %v, want %v", value.decoded, row.decoded)
			}
		})
	}
}
