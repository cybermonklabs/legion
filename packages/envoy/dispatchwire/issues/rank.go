package issues

// RankInput is a new place in an order, by the neighbours that it is between.
type RankInput struct {
	Before *string `json:"before"`
	After  *string `json:"after"`
}
