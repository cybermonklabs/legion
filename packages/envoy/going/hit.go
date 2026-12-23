// Package going answers a question from what Dispatch holds. It searches, shows the hits to a
// text model through agentloop, and filters the answer before sending its frames to the caller.
package going

import (
	"github.com/sjawhar/envoy/going/goingevent"
	"github.com/sjawhar/envoy/internal/contracts"
)

// Hit is one search hit as the answerer sees it: what the model may cite, and what the stream
// names when the answer links it. Snippet is search's own snippet of it, as plain text: the body a
// hit that names no block is given (Request.Bodies). Block is the block of the hit that search
// matched (SearchResult.BlockID), empty for none.
type Hit struct {
	Kind    string
	ID      string
	Title   string
	Href    string
	Snippet string
	Block   string
}

// Key names a hit across kinds, since an id is unique only within its kind.
func (h Hit) Key() string { return h.Kind + ":" + h.ID }

// Item names a hit the answer cites, by the fields the page links and shows.
func Item(hit Hit) goingevent.Event {
	return goingevent.Event{Name: contracts.GoingEventItem, Data: goingevent.ItemData{
		Kind:  hit.Kind,
		ID:    hit.ID,
		Href:  hit.Href,
		Title: hit.Title,
	}}
}
