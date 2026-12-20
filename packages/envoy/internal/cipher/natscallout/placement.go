package natscallout

import (
	"sync"

	"github.com/sjawhar/envoy/natslayout"
)

// layoutUnknownReason is the refusal of a request whose server's tags name a layout step this
// release does not carry, or two steps; its label in the decision counter is labelLayoutUnknown.
const layoutUnknownReason = "layout_unknown: the server's tags name no one layout step this auth service carries"

// stepLayouts are the declarations of the layout steps this release carries, by step, built once:
// start builds them, so a declaration that does not build stops the service before it answers. A
// step's placements depend on no input the declaration takes, so each is built with none.
var stepLayouts = sync.OnceValues(func() (map[natslayout.Step]natslayout.Layout, error) {
	layouts := map[natslayout.Step]natslayout.Layout{}
	for _, step := range []natslayout.Step{natslayout.StepFirstHold, natslayout.StepContainment} {
		layout, err := natslayout.Declared(step, natslayout.Inputs{})
		if err != nil {
			return nil, err
		}
		layouts[step] = layout
	}
	return layouts, nil
})

// requestLayout is the layout of the step that the tags of req's server name
// (natslayout.StepFromTags), the one carrier of a server's step: each server's render writes its
// own, so during a roll each server's connections follow the step that server renders. A server
// that names no step, the default render's, gets the empty layout, which places no one, so every
// user is placed as before any step. A tag of the step prefix that names no step this release
// carries, and two such tags, are refused layout_unknown.
func requestLayout(req Request) (natslayout.Layout, *Refusal) {
	step, err := natslayout.StepFromTags(req.ServerTags)
	if err != nil {
		return natslayout.Layout{}, refuse(labelLayoutUnknown, layoutUnknownReason).because(err)
	}
	if step == natslayout.StepNone {
		return natslayout.Layout{}, nil
	}
	layouts, err := stepLayouts()
	if err != nil {
		return natslayout.Layout{}, refuse(labelLayoutUnknown, layoutUnknownReason).because(err)
	}
	return layouts[step], nil
}

// storeAccountOf is the store account of layout whose operator user is user, and false where none
// is: no store account of the step, and none at all with no layout.
func storeAccountOf(layout natslayout.Layout, user string) (natslayout.Account, bool) {
	for _, account := range layout.StoreAccounts() {
		if natslayout.OperatorUser(account.Name) == user {
			return account, true
		}
	}
	return natslayout.Account{}, false
}
