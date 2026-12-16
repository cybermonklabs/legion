package api

import (
	"net/http"

	blockswire "github.com/sjawhar/envoy/dispatchwire/blocks"
	eventswire "github.com/sjawhar/envoy/dispatchwire/events"
	legionwire "github.com/sjawhar/envoy/dispatchwire/legion"

	"github.com/sjawhar/envoy/internal/dispatch/model"
)

// getLimits answers the bounds this server holds a write to, each read from the constant that
// enforces it, so a client prints them (`dispatch limits`) rather than carrying a copy that can
// drift from what the server refuses.
func (s *server) getLimits(w http.ResponseWriter, r *http.Request) {
	if !s.requireAuthenticated(w, r) {
		return
	}
	WriteJSON(w, http.StatusOK, model.DispatchLimits{
		BlockUnits:     blockswire.DispatchBlockUnits,
		ItemBlocks:     blockswire.DispatchItemBlocks,
		AskOptions:     maxAskOptions,
		AskUnits:       eventswire.DispatchEventBodyMax,
		EventBodyUnits: eventswire.DispatchEventBodyMax,
		RequestBytes:   maxJSONRequestBytes,
		DocumentBytes:  maxDocumentMarkdownBytes,
		HandoffBytes:   legionwire.DispatchHandoffBodyMax,
	})
}
