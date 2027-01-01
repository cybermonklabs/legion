package issues

// RankInput is a new place in an order, by the neighbours that it is between.
type RankInput struct {
	Before *string `json:"before" description:"The one that this lands above."`
	After  *string `json:"after" description:"The one that this lands below."`
}
