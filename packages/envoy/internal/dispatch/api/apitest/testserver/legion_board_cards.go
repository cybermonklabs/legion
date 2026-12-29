//go:build testhooks

package testserver

import (
	"github.com/sjawhar/envoy/internal/dispatch/api"
)

func LegionCardHeld(board api.LegionBoardResponseForTest, key string) (api.LegionBoardCardForTest, bool) {
	for _, column := range board.Columns {
		for _, card := range column.Cards {
			if card.Key == key {
				return card, true
			}
		}
	}
	return api.LegionBoardCardForTest{}, false
}
