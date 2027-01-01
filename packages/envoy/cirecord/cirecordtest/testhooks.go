//go:build testhooks

package cirecordtest

import "github.com/cybermonklabs/legion/packages/envoy/internal/cistore"

func WithSummaryObserver(observer cistore.SummaryObserver) Option {
	return cistore.WithSummaryObserver(observer)
}
