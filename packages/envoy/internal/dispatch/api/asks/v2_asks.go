package asks

import (
	"context"
	"fmt"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/access"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apicode"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core"
	askroutes "github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/asks/routes"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
	"github.com/jackc/pgx/v5"
)

func AskOpenRefusals(more ...apicode.Refusal) []apicode.Refusal {
	return append(core.AnchorRefusals([]apicode.Refusal{
		core.UndeclaredKeyRefusal, core.OwnerBusyRefusal, core.ValuePastBoundRefusal, core.AnchorInvalidRefusal, core.ArtifactNotDocumentRefusal,
		core.AskInvalidRefusal, core.AssigneeNotSignedInRefusal, core.RetiredDocumentWrittenRefusal,
		{Condition: apicode.AskKindRefused, Code: apicode.AskKindInput},
	}...), more...)
}

var (
	askWaitingOnMeAuthority = core.AuthorityRuleForAPI{
		Where: core.AuthorityWhereForAPI{In: core.PartQueryForAPI, Name: "waiting_on"}, Value: "me", Scopes: core.RouteScopeSet{model.ScopePerson},
	}
	askAskedOfAuthority = core.AuthorityRuleForAPI{
		Where: core.AuthorityWhereForAPI{In: core.PartBodyForAPI, Name: "asked_of"}, Scopes: core.RouteScopeSet{model.ScopePerson},
	}
	askAnsweredAuthority = core.AuthorityRuleForAPI{
		Where: core.AuthorityWhereForAPI{In: core.PartBodyForAPI, Name: "state"}, Value: "answered", Scopes: core.RouteScopeSet{model.ScopePerson},
	}
	askDeclinedAuthority = core.AuthorityRuleForAPI{
		Where: core.AuthorityWhereForAPI{In: core.PartBodyForAPI, Name: "state"}, Value: "declined", Scopes: core.RouteScopeSet{model.ScopePerson},
	}
)

var (
	askBlockMissingRefusal = apicode.Refusal{Condition: apicode.AskBlockMissing, Code: apicode.TargetNotFound}
)

var (
	FollowerSessionBlankRefusal   = apicode.Refusal{Condition: apicode.FollowerSessionBlank, Code: apicode.FollowerInput}
	FollowerSessionTokenRefusal   = apicode.Refusal{Condition: apicode.FollowerSessionNotToken, Code: apicode.FollowerInput}
	followerSessionLongRefusal    = apicode.Refusal{Condition: apicode.FollowerSessionTooLong, Code: apicode.FollowerInput}
	FollowOfAnotherSessionRefusal = apicode.Refusal{Condition: apicode.FollowOfAnotherSession, Code: apicode.FollowerForbidden}
)

func missingAskV2(id string) error { return askroutes.NoAsk(id) }

func v2AskIDs() *core.IdRoute { return &core.IdRoute{Kind: "ask", NotFound: apicode.AskNotFound} }

func queueIssueHeldV2(ctx context.Context, b *pgx.Batch, key string) error {
	if access.HidesIssue(ctx, key) {
		return core.IssueNotFoundV2(key)
	}
	b.Queue(core.IssueHeldQuery, key).QueryRow(func(row pgx.Row) error {
		var held bool
		if err := row.Scan(&held); err != nil {
			return fmt.Errorf("read whether the issue exists: %w", err)
		}
		if !held {
			return core.IssueNotFoundV2(key)
		}
		return nil
	})
	return nil
}
