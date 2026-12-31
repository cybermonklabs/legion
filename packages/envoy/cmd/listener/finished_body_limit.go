package main

import (
	"fmt"
	"math"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/copyrules"
	"github.com/sjawhar/envoy/internal/metrics"
)

const finishedBodyRefusedMetric = "envoy_listener_finished_body_refused_total"

type finishedBodyLimitError struct{ size int64 }

func (e *finishedBodyLimitError) Error() string {
	return fmt.Sprintf("%s: a message whose finished body in JSON is %d bytes, past the %d bytes a message may hold", bus.ErrTooLarge, e.size, copyrules.MaxFinishedBody)
}

func (e *finishedBodyLimitError) Unwrap() error { return bus.ErrTooLarge }

func newFinishedBodyRefusedCounter(met *metrics.Registry) *metrics.Counter {
	counter := met.NewCounter(finishedBodyRefusedMetric, "Send and publish requests refused because their finished body exceeds 1000000 bytes; excludes server payload refusals")
	counter.Declare()
	return counter
}

func finishedBodySizeError(size int64) error {
	return &finishedBodyLimitError{size: size}
}

// With ENVOY_LISTENER_FINISHED_BODY_LIMIT=1 (off by default) both routes also judge a message by its
// finished body (copyrules.FinishedBody). A message over 1,000,000 bytes in that form is refused 413,
// recorded too_large and counted once in envoy_listener_finished_body_refused_total, separately from
// a refusal of the server's payload limit. The initial check precedes sender admission and bus
// requests; later checks follow sender-stamp reads and may follow a stopped target's wake. A live
// role send measures the actual forward, including its dedupe prefix and holder epoch, immediately
// before publication. A hand-off to a stopped agent's daemon measures its stamped envelope too. The
// server's max-payload checks remain alongside these checks, including the real message-id header
// for keyed sends and each later send's own check (checkSend, ownTopicTooLarge,
// bus.Client.RelayFrameTooLarge).
func finishedBodyTooLarge(item contracts.Envelope) error {
	size, tooLarge, err := copyrules.FinishedBody(item)
	if err != nil || !tooLarge {
		return err
	}
	return finishedBodySizeError(size)
}

func (d *listenerDeps) tooLargeToPublish(item contracts.Envelope, msgID string, serverLimit func(contracts.Envelope, string) error) error {
	if err := serverLimit(item, msgID); err != nil {
		return err
	}
	return d.stampedTooLarge(item)
}

func (d *listenerDeps) stampedTooLarge(item contracts.Envelope) error {
	if !d.finishedBodyLimit {
		return nil
	}
	return finishedBodyTooLarge(item)
}

// A kept forward is measured at HTTP admission in the form its drain builds (roleForward.forwarded),
// once with the prefixed key and once for each holder its mention_dedupe_keys names, with the widest
// epoch and time it can be given, since its eventual holder and store time are not known yet; the
// contracts bound no mention key's length, so the item's own keys are the longest any holder could
// get.
func (d *listenerDeps) keptForwardTooLarge(item contracts.Envelope) error {
	if !d.finishedBodyLimit {
		return nil
	}
	if err := finishedBodyTooLarge(widestKeptForward(item, "")); err != nil {
		return err
	}
	for holder := range item.MentionDedupeKeys {
		if err := finishedBodyTooLarge(widestKeptForward(item, holder)); err != nil {
			return err
		}
	}
	return nil
}

func widestKeptForward(item contracts.Envelope, holder string) contracts.Envelope {
	forward := roleForward{item: item, sessionID: holder}.forwarded()
	epoch, keptAt := int64(math.MinInt64), int64(math.MinInt64)
	forward.HolderEpoch, forward.KeptAt = &epoch, &keptAt
	return forward
}
