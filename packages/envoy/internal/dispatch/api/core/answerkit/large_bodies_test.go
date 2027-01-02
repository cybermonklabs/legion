package answerkit

import (
	"context"
	"errors"
	"io"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/api/core/wirekit"
)

func enterLargeBody(t *testing.T, bodies *wirekit.LargeBodies, size int64) (leave func()) {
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
		var bodies wirekit.LargeBodies
		began := time.Now()
		first := enterLargeBody(t, &bodies, wirekit.MaxJSONRequestBytes)
		for range wirekit.LargeBodyRoom/wirekit.MaxJSONRequestBytes - 1 {
			enterLargeBody(t, &bodies, wirekit.MaxJSONRequestBytes)
		}
		if waited := time.Since(began); waited != 0 {
			t.Errorf("the bodies that fit waited %s", waited)
		}

		if _, err := bodies.Enter(t.Context(), wirekit.LargeBodyBytes+1); !errors.Is(err, wirekit.ErrRequestBodiesBusy) {
			t.Errorf("one more body: %v, want %v", err, wirekit.ErrRequestBodiesBusy)
		}
		if waited := time.Since(began); waited != wirekit.LargeBodyWait {
			t.Errorf("one more body waited %s, want %s", waited, wirekit.LargeBodyWait)
		}

		var entered []int64
		for _, size := range []int64{wirekit.MaxJSONRequestBytes, wirekit.LargeBodyBytes + 1} {
			go func() {
				if _, err := bodies.Enter(t.Context(), size); err == nil {
					entered = append(entered, size)
				}
			}()
			synctest.Wait()
		}
		first()
		synctest.Wait()
		if len(entered) != 1 || entered[0] != wirekit.MaxJSONRequestBytes {
			t.Errorf("the room went to %d, want the first that waited", entered)
		}
		time.Sleep(wirekit.LargeBodyWait)
	})
}

func TestALargeBodyLongerThanTheRoomTakesAllOfIt(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		var bodies wirekit.LargeBodies
		leave := enterLargeBody(t, &bodies, 2*wirekit.LargeBodyRoom)
		if _, err := bodies.Enter(t.Context(), 1); !errors.Is(err, wirekit.ErrRequestBodiesBusy) {
			t.Errorf("one byte beside a body that is longer than the room: %v, want %v", err, wirekit.ErrRequestBodiesBusy)
		}
		leave()
		enterLargeBody(t, &bodies, wirekit.LargeBodyRoom)()
	})
}

func TestALargeBodyWhoseRequestEndsStopsWaiting(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		var bodies wirekit.LargeBodies
		leave := enterLargeBody(t, &bodies, wirekit.LargeBodyRoom)
		ctx, cancel := context.WithTimeout(t.Context(), time.Second)
		defer cancel()
		if _, err := bodies.Enter(ctx, wirekit.MaxJSONRequestBytes); !errors.Is(err, context.DeadlineExceeded) || errors.Is(err, wirekit.ErrRequestBodiesBusy) {
			t.Errorf("a request that ended while it waited: %v, want its own end", err)
		}
		leave()
		enterLargeBody(t, &bodies, wirekit.LargeBodyRoom)()
	})
}

func TestTheBytesOfLargeBodiesHaveALimit(t *testing.T) {
	t.Parallel()
	var bodies wirekit.LargeBodies
	var most sync.WaitGroup
	for range wirekit.LargeBodiesKept / wirekit.MaxJSONRequestBytes {
		most.Go(func() {
			if err := bodies.Keep(wirekit.MaxJSONRequestBytes); err != nil {
				t.Errorf("a body within the limit: %v", err)
			}
		})
	}
	most.Wait()
	if err := bodies.Keep(1); !errors.Is(err, wirekit.ErrRequestBodiesBusy) {
		t.Errorf("one byte more: %v, want %v", err, wirekit.ErrRequestBodiesBusy)
	}
	bodies.GiveBack(1)
	if err := bodies.Keep(1); err != nil {
		t.Errorf("a byte in the place of one that was given back: %v", err)
	}
	if kept := bodies.Kept(); kept != wirekit.LargeBodiesKept {
		t.Errorf("the bodies keep %d bytes, want %d", kept, wirekit.LargeBodiesKept)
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
		{"refused", wirekit.RefusedBodyError{Refusal: wirekit.ErrRequestBodiesBusy}, false},
		{"cut after its value", io.ErrUnexpectedEOF, true},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			var value decodedJSON
			if _, err := DecodeJSONValue(io.MultiReader(strings.NewReader("{} "), endsWith{row.end}), &value, wirekit.ErrJSONTooLarge); err == nil {
				t.Error("the body was accepted")
			}
			if value.decoded != row.decoded {
				t.Errorf("decoded = %v, want %v", value.decoded, row.decoded)
			}
		})
	}
}
