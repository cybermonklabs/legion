package conversationkit

import (
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
)

var (
	AskMarkAuthority = routing.AuthorityRule{
		Where: routing.AuthorityWhere{In: routing.PartQuery, Name: "include"}, Value: "mark", Scopes: routing.Scopes{model.ScopePerson},
	}
)

const AskRowText = "The ask's own fields at top level, ref (its dispatch:// address, " +
	"\"\" for an ask no address names). priority is the issue's own, and resolved_priority the one it resolves to: " +
	"its own, else that of the nearest issue above it that has one, whose key priority_from is; it is null where the " +
	"priority is the issue's own or none, and where the caller does not read that issue; all three are null for an ask " +
	"on a project document. include=thread adds its thread and include=mark (the person scope) the " +
	"caller's mark on it."

var V2AskList = routing.ListBounds{}

// V2Asks bounds a page of GET /asks, which holds as many asks with their threads as a page of an issue's
// threads.
var V2Asks = routing.ListBounds{Default: routing.DefaultListLimit, Max: routing.MaxListLimit, Counts: true, Included: contracts.MaxThreadPageLimit}
