package calls

import (
	"context"

	"github.com/cybermonklabs/legion/packages/envoy/internal/catchup/forms"
	"github.com/cybermonklabs/legion/packages/envoy/internal/catchup/lists"
	"github.com/cybermonklabs/legion/packages/envoy/internal/catchup/mailrules"
	"github.com/cybermonklabs/legion/packages/envoy/listenerwire/native"
)

func (c *listCall) end(ctx context.Context) (native.SessionListResult, error) {
	at, err := c.settle(ctx, lists.Ask{AllSlices: true, Move: c.record.change})
	if err != nil {
		return native.SessionListResult{}, err
	}
	facts := mailrules.ListFacts{AllSlicesPlaced: true, Current: lastEntry(at, mailrules.ListRights{})}
	decision := mailrules.ChangeList(facts, c.change, nil)
	if decision.Write {
		list := at.NewestList
		by := forms.Author{Scope: list.Scope, SignIn: list.SignIn, RestsOn: list.RestsOn}
		if _, err := c.settings.Keeper.Write(ctx, c.store, at, lists.Next{List: forms.Body(&list, *decision.List, by), Kind: kindOwnEnd, Why: lists.Change}); err != nil {
			return native.SessionListResult{}, err
		}
	}
	return resultOf(decision, at, told{}), nil
}
