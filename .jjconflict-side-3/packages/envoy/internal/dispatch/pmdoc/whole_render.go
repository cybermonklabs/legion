package pmdoc

// WholeRenderCount receives one call before each whole-document render starts.
type WholeRenderCount func()

func (count WholeRenderCount) started() {
	if count != nil {
		count()
	}
}
