package daemon

import (
	"fmt"
	"testing"
)

func TestT8526LimitOfAListedClose(t *testing.T) {
	for _, closes := range map[string]rootStep{"plain": otherClose, "verified": verifiedClose} {
		for _, next := range map[string]rootStep{"session": sessionTodo, "asked": askedTodo, "person": todoRoot} {
			for _, edit := range []rootEdit{renameOfAFreeRoot, linkUnderALiveTree} {
				h := newHistoryRig(t, edit)
				h.w.dispatch = unreadableLogBoard{h.served}
				hints := h.storeAll([]rootStep{editRoot, closes})
				h.list(false)
				h.admit()
				silent := h.end()
				h.w.dispatch = h.served
				h.deliver(hints...)
				late := h.end()
				h.deliver(h.store(next))
				h.list(false)
				h.admit()
				fmt.Printf("T8526|LIMC|%t|%s|%s|silent %+v|late %+v|then %+v\n", closes.unverified, next.session, edit.name, silent, late, h.end())
			}
		}
	}
}
