package natscallout

import (
	"slices"
	"sync"

	"github.com/sjawhar/envoy/natsgrant"
	"github.com/sjawhar/envoy/natslayout"
)

// layoutUnknownReason is the refusal of a request whose server's tags name a layout step this
// release does not carry, or two steps; its label in the decision counter is labelLayoutUnknown.
const layoutUnknownReason = "layout_unknown: the server's tags name no one layout step this auth service carries"

// carriedSteps are the layout steps this release carries.
var carriedSteps = []natslayout.Step{natslayout.StepContainment}

// stepLayouts are the declarations of the layout steps this release carries, by step, built once:
// start builds them, so a declaration that does not build stops the service before it answers. A
// step's placements depend on no input the declaration takes, so each is built with none.
var stepLayouts = sync.OnceValues(func() (map[natslayout.Step]natslayout.Layout, error) {
	layouts := map[natslayout.Step]natslayout.Layout{}
	for _, step := range carriedSteps {
		layout, err := natslayout.Declared(step, natslayout.Inputs{})
		if err != nil {
			return nil, err
		}
		layouts[step] = layout
	}
	return layouts, nil
})

// globalSourceRows are the rows the operator's user service holds under a hold from a server with
// no step tag, beside Operator(held): the source rows of every carried step's moves out of the
// global account, where that user then sits, less those Operator(held) holds
// (natsgrant.GlobalSourceMoveRows), built once from stepLayouts.
var globalSourceRows = sync.OnceValues(func() ([]string, error) {
	layouts, err := stepLayouts()
	if err != nil {
		return nil, err
	}
	var stores []string
	for _, step := range carriedSteps {
		stores = append(stores, layouts[step].GlobalSourceStores()...)
	}
	return natsgrant.GlobalSourceMoveRows(stores), nil
})

// mirrorReaderRows are the rows the operator's user service holds before a hold from a server with no
// step tag, beside Operator(released): the reads of the consumers (natsgrant.MoveReaderRows) of the
// streams that every carried step's moves carry out of the global account by a mirror, built once
// from stepLayouts.
var mirrorReaderRows = sync.OnceValues(func() ([]string, error) {
	layouts, err := stepLayouts()
	if err != nil {
		return nil, err
	}
	var streams []string
	for _, step := range carriedSteps {
		streams = append(streams, layouts[step].MirroredStreams(natslayout.SourceGlobal)...)
	}
	return natsgrant.MoveReaderRows(streams), nil
})

// moveRows are the rows the operator user of account holds for the moves of layout's step beside
// the held rows of the streams its account holds: the destination rows
// (natsgrant.MoveDestinationRows) of each store a move brings into account. A move's source rows are
// globalSourceRows, since every move leaves the global account.
func moveRows(layout natslayout.Layout, account string) []string {
	var rows []string
	for _, m := range layout.Moves {
		if m.To == account {
			rows = append(rows, natsgrant.MoveDestinationRows(m.Store)...)
		}
	}
	return rows
}

// comparedRows are the rows by which the operator user of account reads, on a closed hub, each store that
// a move of layout's step brings into account, to compare the copy with the store that it left: the
// snapshot and its acknowledgements (natsgrant.MoveSourceRows). The server sends a snapshot to the
// address that the request names, and the user subscribes under its own prefix alone.
func comparedRows(layout natslayout.Layout, account string) []string {
	var rows []string
	for _, m := range layout.Moves {
		if m.To == account {
			rows = append(rows, natsgrant.MoveSourceRows(m.Store)...)
		}
	}
	return rows
}

// withPublish is grant with each of rows its publish allow lacks added after its entries. No row
// it is given overlaps a flow-control form or a role-lease key, so the grant keeps its denies.
func withPublish(grant natsgrant.Permissions, rows []string) natsgrant.Permissions {
	publish := slices.Clip(grant.Publish)
	for _, row := range rows {
		if !slices.Contains(publish, row) {
			publish = append(publish, row)
		}
	}
	grant.Publish = publish
	return grant
}

// requestLayout is the layout of the step that the tags of req's server name
// (natslayout.StepFromTags), the one carrier of a server's step: each server's render writes its
// own, so during a roll each server's connections follow the step that server renders. A server
// that names no step, the default render's, gets the empty layout, which places no one, so every
// user is placed in the account Settings.Account names (admit). A tag of the step prefix that
// names no step this release carries, and two such tags, are refused layout_unknown.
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
