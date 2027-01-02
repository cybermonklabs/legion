package catchup

import (
	"context"
	"errors"

	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/catchup/calls"
	"github.com/sjawhar/envoy/internal/catchup/lists"
	"github.com/sjawhar/envoy/internal/catchup/search"
	"github.com/sjawhar/envoy/internal/catchup/stores"
	"github.com/sjawhar/envoy/internal/kvpublish"
	"github.com/sjawhar/envoy/listenerwire/native"
)

const (
	causeRights       lists.Cause = "rights"
	causeBuild        lists.Cause = "build"
	causeTooMany      lists.Cause = "too_many"
	causeNoStorePlace lists.Cause = "no_store_place"
	causeNoAnswer     lists.Cause = "no_answer"
	causeOutOfTime    lists.Cause = "out_of_time"
	causeStoreRefused lists.Cause = "store_refused"
	causeOther        lists.Cause = "other"
)

var (
	causesOfEach = []lists.Cause{
		causeRights, causeBuild, lists.CauseNoTurn, causeTooMany, causeNoStorePlace, lists.CauseMove, lists.CauseOtherWriter,
		lists.CauseOtherIdentity, lists.CauseNotCompared, lists.CausePrivateProjects, causeNoAnswer, causeOutOfTime, causeStoreRefused, causeOther,
	}
	outcomeCauses = map[string][]lists.Cause{
		native.SessionCallRefusalUnavailable: causesOfEach,
		outcomeEndUnavailable:                causesOfEach,
		outcomeNoPlace:                       {lists.CauseNoTurn, causeTooMany, causeNoStorePlace},
	}
)

func causeOf(ctx context.Context, err error) lists.Cause {
	var again *lists.TryAgain
	for left := err; errors.As(left, &again); left = again.Err {
		if again.Cause != "" {
			return again.Cause
		}
	}
	sharedTryOver := again == nil && errors.Is(err, context.DeadlineExceeded)
	var refused *jetstream.APIError
	switch {
	case errors.Is(err, stores.ErrNoPlace):
		return causeNoStorePlace
	case errors.Is(err, lists.ErrOtherStore), errors.Is(err, calls.ErrTwoLogs), errors.Is(err, bus.ErrStreamIdentityChanged), errors.Is(err, bus.ErrStreamWentBack):
		return lists.CauseOtherIdentity
	case errors.Is(err, lists.ErrChanged):
		return lists.CauseOtherWriter
	case errors.Is(err, stores.ErrRecoveryNotSettled):
		return lists.CauseNotCompared
	case errors.Is(ctx.Err(), context.Canceled):
		return causeOther
	case ctx.Err() != nil, sharedTryOver, errors.Is(err, search.ErrNotMoved):
		return causeOutOfTime
	case stores.LogFull(err), bus.BucketMissing(err), errors.Is(err, stores.ErrRecordsSettings):
		return causeStoreRefused
	case kvpublish.IsOutage(err), bus.PublishUnanswered(err), errors.Is(err, context.DeadlineExceeded), errors.Is(err, nats.ErrNoResponders),
		errors.Is(err, bus.ErrNoLeaderAnswered), errors.Is(err, stores.ErrConnectionChanged), errors.Is(err, calls.ErrCopyUnanswered):
		return causeNoAnswer
	case errors.As(err, &refused):
		return causeStoreRefused
	}
	return causeOther
}

func over(ctx context.Context, why error) context.Context {
	ended, end := context.WithCancelCause(context.WithoutCancel(ctx))
	end(why)
	return ended
}
