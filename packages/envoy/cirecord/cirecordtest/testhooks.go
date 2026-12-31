//go:build testhooks

package cirecordtest

import "github.com/sjawhar/envoy/internal/cistore"

func WithSummaryObserver(observer cistore.SummaryObserver) Option {
	return cistore.WithSummaryObserver(observer)
}
