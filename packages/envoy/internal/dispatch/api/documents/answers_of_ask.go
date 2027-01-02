package documents

import (
	"context"
	"fmt"
	"strconv"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/dispatchops/answers"
	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/asks"
	"github.com/sjawhar/envoy/internal/dispatch/asks/rows"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/platform/keyset"
)

// answersOfAsk reads a page of the answers and declines that an ask was given, and how many there are. An ask has few,
// so one statement reads them all and Go cuts the page.
func (s *Server) answersOfAsk(ctx context.Context, ask string, page keyset.Page, trees bool) (answers.GivenAnswers, error) {
	id, err := uuid.Parse(ask)
	if err != nil || access.HidesID(ctx, ask) {
		return answers.GivenAnswers{}, noAsk(ask)
	}
	read, found, err := s.readAskActs(ctx, s.StoreOf(ctx).Pool, id.String())
	if err != nil {
		return answers.GivenAnswers{}, err
	}
	if !found {
		return answers.GivenAnswers{}, noAsk(ask)
	}
	given, _ := read.acts()
	total := len(given)
	listed, next := keyset.Sort(page, given, func(act *answerAct) keyset.Place {
		return keyset.Place{keyset.IntegerValue(timeOfDecided(*act.decided).UnixMicro()), keyset.TextValue(strconv.FormatInt(act.decided.Event, 10))}
	})
	list := answers.GivenAnswers{Items: make([]answers.GivenAnswer, len(listed)), Total: total, Next: next}
	reader := s.ReadDisplayTrees(ctx, trees)
	for index, act := range listed {
		list.Items[index] = read.answer(ctx, act)
		shapeAnswer(&list.Items[index], reader)
	}
	reader.Resolve()
	return list, nil
}

func noAsk(id string) error { return apicode.Refuse(apicode.AskNotFound, "no ask has the id %s", id) }

// readAskActs reads what an ask was given, if the caller may open the ask.
func (s *Server) readAskActs(ctx context.Context, q core.Queryer, ask string) (read answerActs, found bool, err error) {
	viewer, err := s.RequestViewer(ctx)
	if err != nil {
		return answerActs{}, false, err
	}
	read = newAnswerActs("")
	parts := []asks.Part{
		{Select: `select exists (select from place)`, Keep: func(row pgx.Row) error { return row.Scan(&found) }},
		read.recordedPart(),
		asks.DecidedPartUnchecked(`array(select id::text from place)`, &read.decided),
		asks.AskedPart(`array(select id from place)`, read.asked),
		read.documentsPart(`sight`, `coalesce(`+access.DocumentClause("artifacts", asks.AnsweredSight)+`, false)`),
	}
	if err := readParts(ctx, q, statementOfParts(askActsTables, parts), parts, ask, access.VisibilityArgument(viewer)); err != nil {
		return answerActs{}, false, fmt.Errorf("read the answers to an ask: %w", err)
	}
	return read, found, nil
}

// askActsTables finds the reviews of an ask by the artifacts that its events name, since artifact_reviews has no index by
// ask: an answer reviews only artifacts that its request names then. It names every type of events_ask_payload_id, as
// asks.DecidedPartUnchecked does.
var askActsTables = asks.SightTable("$2") + `, place as materialized (
		select a.id from sight cross join lateral ` + rows.Seen(asks.AnsweredSight, rows.ID) + ` a where a.id = (select $1::uuid)
	), recorded as materialized (
		select ` + docs.ReviewColumns + `,
			(select coalesce(placed.issue_key, placed.id::text) from artifacts placed where placed.id = artifact_reviews.artifact_id) as place
		from artifact_reviews
		where artifact_id = any(array(
			select requested.id from events e cross join lateral (` + requestedArtifacts("(e.payload->'approval')") + `) requested
			where e.type in ('ask.opened', 'ask.edited', 'ask.answered', 'ask.resolved') and e.payload->>'id' = (select id::text from place)
		)) and ask_id = (select id from place)
	)`

// timeOfDecided is the time under which the lists show an answer or a decline. The reviews of an answer have the time of
// its transaction. A decline has the time that its ask keeps, to the microsecond that the database holds.
func timeOfDecided(given asks.Decided) time.Time {
	if given.Decline != nil {
		return given.Decline.At.Round(time.Microsecond)
	}
	return given.Recorded
}

func (read *answerActs) answerWithoutReview(ctx context.Context, given asks.Decided) answers.GivenAnswer {
	asked := read.asked[given.AskID]
	answer := answers.GivenAnswer{
		ID: strconv.FormatInt(given.Event, 10), Type: "answer", Kind: docs.ReviewKindPerson, Outcome: "answered", ByPerson: true,
		CreatedAt: timeOfDecided(given), Selected: []string{}, AskID: &given.AskID, Ask: answeredAsk(*asked, &given), Artifacts: []answers.AnsweredArtifact{},
	}
	var actor model.Actor
	if given.Decline != nil {
		actor, answer.Type, answer.Outcome, answer.Text = given.Decline.Actor, "decline", "declined", &given.Decline.Reason
	} else {
		actor, answer.Text = model.Actor{Kind: "user", ID: given.Answer.User, Act: given.Answer.Act}, given.Answer.Text
		answer.Selected = append(answer.Selected, given.Answer.Selected...)
	}
	answer.Actor = core.VisibleActor(ctx, asked.Project(), actor)
	return answer
}
