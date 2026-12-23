package api

// legionCardHeld is the card for key and whether the board holds one at all, which an unstarted
// child turns on: an issue the board draws no card for is on no column.
func legionCardHeld(board legionBoardResponse, key string) (legionBoardCard, bool) {
	for _, column := range board.Columns {
		for _, card := range column.Cards {
			if card.Key == key {
				return card, true
			}
		}
	}
	return legionBoardCard{}, false
}
