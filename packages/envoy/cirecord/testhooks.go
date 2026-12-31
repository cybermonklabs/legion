//go:build testhooks

package cirecord

import (
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/cistore"
)

type SummaryObserver = cistore.SummaryObserver

func WithWriterBucketWrap(wrap func(bus.KeyValue) bus.KeyValue) cistore.WriterOption {
	return cistore.WithWriterBucketWrap(wrap)
}
