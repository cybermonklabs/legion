package cistore

import (
	"context"
	"errors"
	"fmt"
	"testing"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/nettimeout"
	"github.com/sjawhar/envoy/internal/testwait"
)

func TestBoundedHeadReadKeepsTimeoutAndRefusalDistinct(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name    string
		failure error
		timeout bool
		present bool
	}{
		{name: "broker timeout", failure: fmt.Errorf("read the broker: %w", nats.ErrTimeout), timeout: true},
		{name: "refusal", failure: errors.New("permission denied")},
		{name: "absent"},
		{name: "present", present: true},
	} {
		t.Run(row.name, func(t *testing.T) {
			parent, cancel := context.WithTimeout(testwait.Context(t), 2*bus.RequestTimeout)
			defer cancel()
			parentDeadline, _ := parent.Deadline()
			read := boundedHeadRead(func(ctx context.Context, _, _, _, head string) (State, bool, error) {
				deadline, ok := ctx.Deadline()
				if !ok || !deadline.Before(parentDeadline) || deadline.After(time.Now().Add(bus.RequestTimeout)) {
					t.Fatalf("read deadline = %v, present %t; want one request's allowance inside %v", deadline, ok, parentDeadline)
				}
				if !row.present {
					return State{}, false, row.failure
				}
				return State{SHA: head}, true, nil
			})
			state, present, err := read.Head(parent, "acme", "widgets", "7", "head-7")
			if !errors.Is(err, row.failure) || nettimeout.InChain(err) != row.timeout || present != row.present {
				t.Fatalf("read = present %t, error %v (timeout %t); want present %t, cause %v (timeout %t)", present, err, nettimeout.InChain(err), row.present, row.failure, row.timeout)
			}
			if row.present && state.SHA != "head-7" {
				t.Fatalf("present head = %q, want head-7", state.SHA)
			}
			if row.failure != nil && err.Error() != row.failure.Error() {
				t.Fatalf("failure text = %q, want %q", err.Error(), row.failure.Error())
			}
		})
	}
}
