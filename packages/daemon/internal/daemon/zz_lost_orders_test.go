package daemon

import "slices"

func (h *historyRig) renames(steps []rootStep) {
	h.storeAll(steps)
	edit := h.edit
	h.edit = rootEdit{field: "title", after: h.parent}
	rename := h.store(rootStep{edits: true})
	h.edit = edit
	h.deliver(rename)
}

func init() {
	readOrders["only by a restart"] = func(h *historyRig, steps []rootStep) {
		h.storeAll(steps)
		h.restart()
		h.listsUntilSettled()
	}
	readOrders["only by a later rename"] = func(h *historyRig, steps []rootStep) {
		h.renames(steps)
		h.listsUntilSettled()
	}
	readOrders["by listings, then a later rename"] = func(h *historyRig, steps []rootStep) {
		h.storeAll(steps)
		h.listsUntilSettled()
		h.renames(nil)
		h.listsUntilSettled()
	}
	readOrders["the stops lost"] = func(h *historyRig, steps []rootStep) {
		hints := h.storeAll(steps)
		if len(hints) != 0 {
			h.deliver(slices.Clone(hints[len(hints)-1:])...)
		}
		h.listsUntilSettled()
	}
}
