package issues

// RankInput is a new place in an order, by the neighbours that it is between.
type RankInput struct {
	Before *string `json:"before" doc:"The one that this lands above."`
	After  *string `json:"after" doc:"The one that this lands below."`
}
