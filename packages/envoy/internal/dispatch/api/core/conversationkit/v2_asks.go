package conversationkit

import (
	askops "github.com/sjawhar/envoy/dispatchops/asks"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
)

var AskMarkAuthority = askops.MarkAuthority

//go:fix inline
const AskRowText = askops.RowText

const AsksAtACutText = "At a cut the route lists the asks that existed then, each at its newest state event at or before the cut, " +
	"with its newest reply then; state keeps those in the state then, and total counts them. " +
	"include=thread gives each thread as it stood at the cut. "

var V2AskList = routing.ListBounds{}
