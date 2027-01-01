//go:build testhooks

package main

type ciLaneHooks struct{ beforePublish func() }

func (h ciLaneHooks) runBeforePublish() {
	if h.beforePublish != nil {
		h.beforePublish()
	}
}
