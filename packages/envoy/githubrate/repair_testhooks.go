//go:build testhooks

package githubrate

type counterHooks struct{ settled func() }

func (h *counterHooks) runAfterSettled() {
	if h.settled != nil {
		h.settled()
	}
}
