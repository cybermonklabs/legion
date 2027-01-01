//go:build testhooks

package documents

// comparisonHooks is what a test hears of a comparison of two versions: reads takes the length of
// each stretch of a stored text that the search for a written id compares.
type comparisonHooks struct {
	reads func(bytes int)
}

func (h comparisonHooks) afterRead(bytes int) {
	if h.reads != nil {
		h.reads(bytes)
	}
}
