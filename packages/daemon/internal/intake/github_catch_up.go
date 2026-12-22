package intake

import (
	"context"
	"fmt"
	"time"
)

// GitHubCatchUpTarget identifies the notification stream and the last sequence it held
// when boot began waiting for the GitHub consumer. A different stream can reuse that sequence.
type GitHubCatchUpTarget struct {
	StreamCreated time.Time
	Through       uint64
}

// GitHubTarget reads the notification stream's creation time and last sequence in one
// STREAM.INFO request. The new handle does not share a cache with the consumer loops.
func (c *Consumers) GitHubTarget(ctx context.Context) (GitHubCatchUpTarget, error) {
	stream, err := c.js.Stream(ctx, notificationStream)
	if err != nil {
		return GitHubCatchUpTarget{}, fmt.Errorf("read notification stream info: %w", err)
	}
	info := stream.CachedInfo()
	return GitHubCatchUpTarget{StreamCreated: info.Created, Through: info.State.LastSeq}, nil
}

// GitHubCatchUp reports whether the GitHub consumer covered the target and how many messages
// its consumer info counts as not yet delivered or delivered but not acknowledged.
type GitHubCatchUp struct {
	CaughtUp bool
	Waiting  uint64
}

// GitHubCaughtUp requires the target's stream and an epoch with no unresolved coverage gap.
// Within that epoch, an ack floor at the target or a confirmed idle consumer is sufficient.
// Otherwise, an older ack floor can be held by a retry for a message stored after the target;
// the first message on the consumer's filter subjects after the floor decides that case.
func (c *Consumers) GitHubCaughtUp(ctx context.Context, target GitHubCatchUpTarget) (GitHubCatchUp, error) {
	name := githubConsumerName(c.spec.Project)
	position, waiting, info, unconfirmed, err := c.consumerPosition(ctx, name, "GitHub")
	if err != nil {
		return GitHubCatchUp{}, err
	}
	result := GitHubCatchUp{Waiting: waiting}
	// PostgreSQL stores the epoch's creation time at microsecond precision.
	if position.Gap || target.StreamCreated.IsZero() || !position.StreamCreated.Equal(target.StreamCreated.Truncate(time.Microsecond)) {
		return result, nil
	}
	if info.AckFloor.Stream < target.Through && (!position.Idle || unconfirmed != nil) {
		read, cancel := c.spec.Clock.WithTimeout(ctx, consumerOldestBound)
		defer cancel()
		first, err := c.firstStoredAfter(read, consumerFilters(info.Config), info.AckFloor.Stream)
		if err != nil {
			return result, fmt.Errorf("read the GitHub consumer's first message after its ack floor: %w", err)
		}
		if first != nil && first.Sequence <= target.Through {
			return result, nil
		}
	}
	// The stream can be replaced before intake has recorded its new epoch. Confirm the live
	// incarnation after the consumer and stored-message reads, before trusting either.
	current, err := c.GitHubTarget(ctx)
	if err != nil {
		return result, err
	}
	if !current.StreamCreated.Equal(target.StreamCreated) || current.Through < target.Through {
		return result, nil
	}
	// A recreated consumer or changed filter set can advance the epoch while those reads run.
	// A newer epoch must make its own coverage claim, not inherit this one's observations.
	epoch, found, err := c.latestEpoch(ctx, name)
	if err != nil {
		return result, fmt.Errorf("confirm the GitHub consumer's coverage epoch: %w", err)
	}
	result.CaughtUp = found && epoch.Epoch == position.Epoch && epoch.FilterGeneration == position.Generation
	return result, nil
}
