package api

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
