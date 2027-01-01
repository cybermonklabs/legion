package core

import (
	"context"
	"errors"
	"net/http"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

var (
	AskMarkAuthority = AuthorityRuleForAPI{
		Where: AuthorityWhereForAPI{In: PartQueryForAPI, Name: "include"}, Value: "mark", Scopes: RouteScopeSet{model.ScopePerson},
	}
)

var (
	AskInvalidRefusal = apicode.Refusal{Condition: apicode.AskInvalid, Code: apicode.InvalidAsk}
)

func AskOpenRefusals(more ...apicode.Refusal) []apicode.Refusal {
	return append(anchorRefusals([]apicode.Refusal{
		UndeclaredKeyRefusal, OwnerBusyRefusal, ValuePastBoundRefusal, anchorInvalidRefusal, ArtifactNotDocumentRefusal,
		AskInvalidRefusal, AssigneeNotSignedInRefusal, retiredDocumentWrittenRefusal,
		{Condition: apicode.AskKindRefused, Code: apicode.AskKindInput},
		{Condition: apicode.ComparisonStopped, Code: apicode.ShuttingDown},
	}...), more...)
}

// AskDryRunDescription says what the create of an ask on /api/v2 does with dry_run, comparison, force
// and unread.
const AskDryRunDescription = "dry_run=true opens nothing: it compares the question with those that a person already " +
	"answered in the project or on the issue's parent, under the id in comparison, and answers 200 within 15 seconds. " +
	"outcome is passed; refused, with at most 5 earlier questions in matches and the person the new one would go to in " +
	"would_go_to; or not_made, with its reason. It refuses what the create refuses, and it keeps no answer under an " +
	"Idempotency-Key. Then send the create without dry_run: comparison names the comparison, or with force the refusal " +
	"that the ask goes past, and unread says that no result was heard. None of the three refuses the ask, and the " +
	"answer's comparison {id, outcome, reason?, refusal_unknown?} is how the ask left the record of it. "

const AskRowText = "The ask's own fields at top level, ref (its dispatch:// address, " +
	"\"\" for an ask no address names); include=thread adds its thread and include=mark (the person scope) the " +
	"caller's mark on it."

var V2AskList = ListBoundsForAPI{}

func (s *Server) RequireIssueV2(w http.ResponseWriter, r *http.Request, key string) bool {
	err := pgx.ErrNoRows
	if !access.HidesIssue(r.Context(), key) {
		err = s.RefuseMissingIssueOnPool(r.Context(), key)
	}
	if err != nil {
		s.WriteHandlerError(w, r, IssueNotFoundOf(err, key))
		return false
	}
	return true
}

func IssueHeld(ctx context.Context, q Queryer, key string) (bool, error) {
	if access.HidesIssue(ctx, key) {
		return false, nil
	}
	err := RefuseMissingIssue(ctx, q, key)
	if errors.Is(err, pgx.ErrNoRows) {
		return false, nil
	}
	return err == nil, err
}

func IssueNotFoundV2(key string) error {
	return Errorf(apicode.IssueNotFound, "no issue %s", key)
}
