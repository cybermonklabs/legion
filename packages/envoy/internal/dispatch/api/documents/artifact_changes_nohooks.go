//go:build !testhooks

package documents

// comparisonHooks is empty: the production build reports no read of a comparison.
type comparisonHooks struct{}

func (comparisonHooks) afterRead(int) {}
