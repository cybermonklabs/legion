package conversationkit

import (
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

var (
	AskMarkAuthority = core.AuthorityRuleForAPI{
		Where: core.AuthorityWhereForAPI{In: core.PartQueryForAPI, Name: "include"}, Value: "mark", Scopes: core.RouteScopeSet{model.ScopePerson},
	}
)

const AskRowText = "The ask's own fields at top level, ref (its dispatch:// address, " +
	"\"\" for an ask no address names). priority is the issue's own, and resolved_priority the one it resolves to: " +
	"its own, else that of the nearest issue above it that has one, whose key priority_from is; it is null where the " +
	"priority is the issue's own or none, and where the caller does not read that issue; all three are null for an ask " +
	"on a project document. include=thread adds its thread and include=mark (the person scope) the " +
	"caller's mark on it."

var V2AskList = core.ListBoundsForAPI{}
