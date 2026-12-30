package natscallout

import (
	"slices"
	"sync"

	"github.com/sjawhar/envoy/natsgrant"
	"github.com/sjawhar/envoy/natslayout"
)

const layoutUnknownReason = "layout_unknown: the server's tags name no one layout step this auth service carries"

var sessionLayout = sync.OnceValues(func() (natslayout.Layout, error) {
	return natslayout.Declared(natslayout.StepSession, natslayout.Inputs{})
})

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

func requestLayout(req Request) (natslayout.Layout, *Refusal) {
	step, err := natslayout.StepFromTags(req.ServerTags)
	if err != nil {
		return natslayout.Layout{}, refuse(labelLayoutUnknown, layoutUnknownReason).because(err)
	}
	if step == natslayout.StepNone {
		return natslayout.Layout{}, nil
	}
	layout, err := sessionLayout()
	if err != nil {
		return natslayout.Layout{}, refuse(labelLayoutUnknown, layoutUnknownReason).because(err)
	}
	return layout, nil
}

func storeAccountOf(layout natslayout.Layout, user string) (natslayout.Account, bool) {
	for _, account := range layout.StoreAccounts() {
		if natslayout.OperatorUser(account.Name) == user {
			return account, true
		}
	}
	return natslayout.Account{}, false
}
