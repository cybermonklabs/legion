package conversationkit

import (
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
)

var (
	AskMarkAuthority = core.AuthorityRuleForAPI{
		Where: core.AuthorityWhereForAPI{In: core.PartQueryForAPI, Name: "include"}, Value: "mark", Scopes: core.RouteScopeSet{model.ScopePerson},
	}
)

const AskRowText = "The ask's own fields at top level, ref (its dispatch:// address, " +
	"\"\" for an ask no address names); include=thread adds its thread and include=mark (the person scope) the " +
	"caller's mark on it."

var V2AskList = core.ListBoundsForAPI{}
