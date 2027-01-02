package conversationkit

import (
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

const AsksAtACutText = "At a cut the route lists the asks that existed then, each at its newest state event at or before the cut, " +
	"with its newest reply then; state keeps those in the state then, and total counts them. " +
	"include=thread gives each thread as it stood at the cut. "

var V2AskList = routing.ListBounds{}
