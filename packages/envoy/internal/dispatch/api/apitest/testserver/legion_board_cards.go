//go:build testhooks

package testserver

import (
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core"
)

func LegionCardHeld(board core.LegionBoardResponseForTest, key string) (core.LegionBoardCardForTest, bool) {
	for _, column := range board.Columns {
		for _, card := range column.Cards {
			if card.Key == key {
				return card, true
			}
		}
	}
	return core.LegionBoardCardForTest{}, false
}
