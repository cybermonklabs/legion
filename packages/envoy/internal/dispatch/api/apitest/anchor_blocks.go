//go:build testhooks

package apitest

type BlockWithReferences struct {
	ID         string `json:"id"`
	References struct {
		Asks     int `json:"asks"`
		Comments int `json:"comments"`
	} `json:"references"`
}

type AnchoredRecord struct {
	Anchor struct {
		BlockID string `json:"block_id"`
	} `json:"anchor"`
}
