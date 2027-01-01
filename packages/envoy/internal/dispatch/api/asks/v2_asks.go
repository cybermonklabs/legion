package asks

import (
	"context"
	"fmt"
	"github.com/jackc/pgx/v5"
	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	askroutes "github.com/sjawhar/envoy/internal/dispatch/asks/routes"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

func AskOpenRefusals(more ...apicode.Refusal) []apicode.Refusal {
	return append(core.AnchorRefusals([]apicode.Refusal{
		core.UndeclaredKeyRefusal, core.OwnerBusyRefusal, core.ValuePastBoundRefusal, core.AnchorInvalidRefusal, core.ArtifactNotDocumentRefusal,
		core.AskInvalidRefusal, core.AssigneeNotSignedInRefusal, core.RetiredDocumentWrittenRefusal,
		{Condition: apicode.AskKindRefused, Code: apicode.AskKindInput},
		{Condition: apicode.ComparisonStopped, Code: apicode.ShuttingDown},
	}...), more...)
}

const askDryRunDescription = "dry_run=true opens nothing: it compares the question with those that a person already " +
	"answered in the project or on the issue's parent, under the id in comparison, and answers 200 within 15 seconds. " +
	"outcome is passed; refused, with at most 5 earlier questions in matches and the person the new one would go to in " +
	"would_go_to; or not_made, with its reason. It refuses what the create refuses, and it keeps no answer under an " +
	"Idempotency-Key. Then send the create without dry_run: comparison names the comparison, or with force the refusal " +
	"that the ask goes past, and unread says that no result was heard. None of the three refuses the ask, and the " +
	"answer's comparison {id, outcome, reason?, refusal_unknown?} is how the ask left the record of it. "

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
