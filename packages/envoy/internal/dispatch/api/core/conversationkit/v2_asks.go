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
	"\"\" for an ask no address names); include=thread adds its thread, whose followers leave out a session " +
	"that the caller may not see, and include=mark (the person scope) the caller's mark on it."

var V2AskList = routing.ListBounds{}
