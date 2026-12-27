package writerhold

import (
	"context"
	"errors"

	"github.com/sjawhar/envoy/infra/authreplicas"
)

const (
	authFloorInput           = "--auth-floor"
	pausedConsumerFloorInput = "--paused-consumer-floor"
)

// ErrNoAuthBuilds is a floor held against a build with no read of the auth service's own builds
// (Deps.AuthBuilds).
var ErrNoAuthBuilds = errors.New("this build has no read of the builds that the deployed auth service runs, so none is shown to be at or after the floor")

// floorProblems are what the floors of o lack or misuse. Each streams word but the census needs an
// auth floor, though its run adds no capture, so that a deployment always gives one.
func (o streamsOptions) floorProblems() []string {
	if o.word == "census" {
		if o.authFloor != "" || o.pausedConsumerFloor != "" {
			return []string{authFloorInput + " and " + pausedConsumerFloorInput + " are not census's: it adds no capture and resumes no consumer"}
		}
		return nil
	}
	var problems []string
	if o.authFloor == "" {
		problems = append(problems, authFloorInput+" is required")
	} else if err := authreplicas.CheckFloor(authFloorInput, o.authFloor); err != nil {
		problems = append(problems, err.Error())
	}
	if o.pausedConsumerFloor != "" {
		if err := authreplicas.CheckFloor(pausedConsumerFloorInput, o.pausedConsumerFloor); err != nil {
			problems = append(problems, err.Error())
		}
	}
	return problems
}

func (d Deps) floorGate(h HubFlags, input, floor string) func(context.Context) error {
	return func(ctx context.Context) error {
		if err := authreplicas.CheckFloor(input, floor); err != nil {
			return err
		}
		if d.AuthBuilds == nil {
			return ErrNoAuthBuilds
		}
		reader, release, err := d.AuthBuilds(ctx, h, input)
		if err != nil {
			return err
		}
		return authreplicas.FloorGate{Input: input, Floor: floor, Reader: reader, Release: release}.Check(ctx)
	}
}

// barrierDeny is the read that a capture of the hold barrier's subject waits for. The deny's own read
// is last, since the capture is applied right after it, and the floor's two reads are a termination
// grace period apart.
func (d Deps) barrierDeny(h HubFlags, authFloor string) func(context.Context) error {
	return func(ctx context.Context) error {
		if d.BarrierDeny == nil {
			return ErrNoDenyRead
		}
		if err := d.floorGate(h, authFloorInput, authFloor)(ctx); err != nil {
			return err
		}
		return d.BarrierDeny(ctx, h, authFloor)
	}
}
