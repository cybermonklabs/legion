package conversationkit

import (
	askops "github.com/sjawhar/envoy/dispatchops/asks"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
)

var AskMarkAuthority = askops.MarkAuthority

//go:fix inline
const AskRowText = askops.RowText

var V2AskList = routing.ListBounds{}
