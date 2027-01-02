package natscallout

import (
	"fmt"
	"slices"
	"sync"

	"github.com/sjawhar/envoy/natscred"
	"github.com/sjawhar/envoy/natsgrant"
	"github.com/sjawhar/envoy/natslayout"
)

// layoutUnknownReason is the refusal of a request whose server's tags name a layout step this
// release does not carry, two steps, or what no server of this set names (Deps.NeedsLayout); its label
// in the decision counter is labelLayoutUnknown.
const layoutUnknownReason = "layout_unknown: the server's tags do not name what this auth service answers on this set of servers"

// carriedSteps are the layout steps this release carries.
var carriedSteps = []natslayout.Step{natslayout.StepFirstHold, natslayout.StepContainment, natslayout.StepNative}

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

// moveRows are the rows the operator user of account holds for the moves of layout's step beside
// the held rows of the streams its account holds: the source rows (natsgrant.MoveSourceRows) of
// each store a move takes out of account and the destination rows (natsgrant.MoveDestinationRows)
// of each store a move brings into it, so a store's rows sit only with the two accounts of its move.
func moveRows(layout natslayout.Layout, account string) []string {
	var rows []string
	for _, m := range layout.Moves {
		switch account {
		case m.From:
			rows = append(rows, natsgrant.MoveSourceRows(m.Store)...)
		case m.To:
			rows = append(rows, natsgrant.MoveDestinationRows(m.Store)...)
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
// user is placed in the account Settings.Account names (admit). Refused layout_unknown are a server of
// the other set (Deps.NeedsLayout), a tag of the step prefix that names no step this release carries,
// and two such tags.
func (d Deps) requestLayout(req Request) (natslayout.Layout, *Refusal) {
	step, err := natslayout.StepFromTags(req.ServerTags)
	if err != nil {
		return natslayout.Layout{}, refuse(labelLayoutUnknown, layoutUnknownReason).because(err)
	}
	if d.NeedsLayout != (step == natslayout.StepNative) {
		return natslayout.Layout{}, refuse(labelLayoutUnknown, layoutUnknownReason).because(fmt.Errorf("the server names the layout step %q: each of the new servers names %q, and no other server does", step, natslayout.StepNative))
	}
	if step == natslayout.StepNone {
		return natslayout.Layout{}, nil
	}
	layouts, err := stepLayouts()
	if err != nil {
		return natslayout.Layout{}, refuse(labelLayoutUnknown, layoutUnknownReason).because(err)
	}
	return carriedLayout(layouts, step)
}

func carriedLayout(layouts map[natslayout.Step]natslayout.Layout, step natslayout.Step) (natslayout.Layout, *Refusal) {
	layout, carried := layouts[step]
	if !carried {
		return natslayout.Layout{}, refuse(labelLayoutUnknown, layoutUnknownReason).because(fmt.Errorf("this release does not carry the layout step %q", step))
	}
	return layout, nil
}

// placeOf is the account that layout gives occupant, and false where the step is StepNative and has none for
// it. Place answers the callout account there, where the auth service alone sits.
func placeOf(layout natslayout.Layout, occupant natslayout.Occupant) (account string, placed bool) {
	account = layout.Place(occupant)
	return account, layout.Step != natslayout.StepNative || account != layout.CalloutAccount
}

// placeOfReader is placeOf for the diagnostic reader of one store account, which only StepNative has: on
// every other server one reader sees every stream, as the user service.
func placeOfReader(layout natslayout.Layout, user string) (account string, placed bool) {
	if layout.Step != natslayout.StepNative && user != natscred.ServiceUser {
		return "", false
	}
	return placeOf(layout, natslayout.Occupant{Kind: natsgrant.KindJSRead, User: user})
}

func placeOnNewServers(layout natslayout.Layout, occupant natslayout.Occupant) (account string, placed bool) {
	if layout.Step != natslayout.StepNative {
		return "", false
	}
	return placeOf(layout, occupant)
}

func noAccount(occupant natslayout.Occupant) *Refusal {
	return refuse(labelNoAccount, "no_account: the server's layout has no account for a "+occupant.Kind+" client as user "+occupant.User)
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
