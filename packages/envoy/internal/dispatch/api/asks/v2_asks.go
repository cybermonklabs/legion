package asks

import (
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apicode"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core"
	askroutes "github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/asks/routes"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/platform/routing"
)

func AskOpenRefusals(more ...apicode.Refusal) []apicode.Refusal {
	return append(core.AnchorRefusals([]apicode.Refusal{
		core.UndeclaredKeyRefusal, core.OwnerBusyRefusal, core.ValuePastBoundRefusal, core.AnchorInvalidRefusal, core.ArtifactNotDocumentRefusal,
		core.AskInvalidRefusal, core.AssigneeNotSignedInRefusal, core.RetiredDocumentWrittenRefusal,
		{Condition: apicode.AskKindRefused, Code: apicode.AskKindInput},
	}...), more...)
}

var (
	askWaitingOnMeAuthority = routing.AuthorityRule{
		Where: routing.AuthorityWhere{In: routing.PartQuery, Name: "waiting_on"}, Value: "me", Scopes: routing.Scopes{model.ScopePerson},
	}
	askAskedOfAuthority = routing.AuthorityRule{
		Where: routing.AuthorityWhere{In: routing.PartBody, Name: "asked_of"}, Scopes: routing.Scopes{model.ScopePerson},
	}
	askAnsweredAuthority = routing.AuthorityRule{
		Where: routing.AuthorityWhere{In: routing.PartBody, Name: "state"}, Value: "answered", Scopes: routing.Scopes{model.ScopePerson},
	}
	askDeclinedAuthority = routing.AuthorityRule{
		Where: routing.AuthorityWhere{In: routing.PartBody, Name: "state"}, Value: "declined", Scopes: routing.Scopes{model.ScopePerson},
	}
)

var (
	askBlockMissingRefusal = apicode.Refusal{Condition: apicode.AskBlockMissing, Code: apicode.TargetNotFound}
)

var (
	FollowerSessionBlankRefusal   = apicode.Refusal{Condition: apicode.FollowerSessionBlank, Code: apicode.FollowerInput}
	FollowerSessionTokenRefusal   = apicode.Refusal{Condition: apicode.FollowerSessionNotToken, Code: apicode.FollowerInput}
	FollowerSessionLongRefusal    = apicode.Refusal{Condition: apicode.FollowerSessionTooLong, Code: apicode.FollowerInput}
	FollowOfAnotherSessionRefusal = apicode.Refusal{Condition: apicode.FollowOfAnotherSession, Code: apicode.FollowerForbidden}
)

func missingAskV2(id string) error { return askroutes.NoAsk(id) }

func v2AskIDs() *routing.IDRoute { return &routing.IDRoute{Kind: "ask", NotFound: apicode.AskNotFound} }
