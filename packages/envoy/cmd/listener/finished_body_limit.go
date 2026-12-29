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

func finishedBodyTooLarge(item contracts.Envelope) error {
	size, tooLarge, err := copyrules.FinishedBody(item)
	if err != nil || !tooLarge {
		return err
	}
	return finishedBodySizeError(size)
}

func (d *listenerDeps) tooLargeToPublish(item contracts.Envelope, byKey bool) error {
	var err error
	if byKey {
		err = d.client.TooLargeToPublishByKey(item)
	} else {
		err = d.client.TooLargeToPublish(item)
	}
	if err != nil {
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
