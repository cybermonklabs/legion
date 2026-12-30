package calls

import (
	"context"

	"github.com/sjawhar/envoy/internal/catchup/forms"
	"github.com/sjawhar/envoy/internal/catchup/lists"
	"github.com/sjawhar/envoy/internal/catchup/mailrules"
	"github.com/sjawhar/envoy/listenerwire/native"
)

// end ends the list that the request names, for good. A later list, a handover or another end stays as it is. It
// returns lists.ErrChanged where another writer was first.
func (c *listCall) end(ctx context.Context) (native.SessionListResult, error) {
	at, err := c.settle(ctx, lists.Ask{AllSlices: true, Move: c.record.change})
	if err != nil {
		return native.SessionListResult{}, err
	}
	facts := mailrules.ListFacts{AllSlicesPlaced: true, Current: lastEntry(at, mailrules.ListRights{})}
	decision := mailrules.ChangeList(facts, c.change, nil)
	if decision.Write {
		list := at.NewestList
		by := forms.Author{Scope: list.Scope, Owner: list.Owner, SignIn: list.SignIn, RestsOn: list.RestsOn}
		if _, err := c.settings.Keeper.Write(ctx, c.store, at, lists.Next{List: forms.Body(&list, *decision.List, by), Kind: kindOwnEnd, Why: lists.Change}); err != nil {
			return native.SessionListResult{}, err
		}
	}
	return resultOf(decision, at, told{}), nil
}
