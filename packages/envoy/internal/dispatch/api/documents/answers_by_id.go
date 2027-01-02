package documents

import (
	"context"
	"fmt"
	"strconv"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/dispatchops/answers"
	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
)

// answerByID reads the act that the lists of answers give under the id, without the trees of its texts. It reads through
// q alone, so in a transaction it sees what the transaction wrote. Without such an act that the caller may see it
// answers pgx.ErrNoRows.
func (s *Server) answerByID(ctx context.Context, q core.Queryer, id string) (answers.GivenAnswer, error) {
	if review, err := uuid.Parse(id); err == nil {
		return s.answerOfReview(ctx, q, review.String())
	}
	event, err := strconv.ParseInt(id, 10, 64)
	if err != nil {
		return answers.GivenAnswer{}, pgx.ErrNoRows
	}
	var ask string
	if err := q.QueryRow(ctx, `select payload->>'id' from events where id = $1 and type in ('ask.answered', 'ask.resolved')`, event).Scan(&ask); err != nil {
		return answers.GivenAnswer{}, fmt.Errorf("find the ask of the answer %s: %w", id, err)
	}
	read, found, err := s.readAskActs(ctx, q, ask)
	if err != nil {
		return answers.GivenAnswer{}, err
	}
	if found {
		given, _ := read.acts()
		for _, act := range given {
			if act.decided.Event == event {
				return read.answer(ctx, act), nil
			}
		}
	}
	return answers.GivenAnswer{}, pgx.ErrNoRows
}

// answerOfReview reads an act that is no answer to an ask, by the id of the review that it recorded first.
func (s *Server) answerOfReview(ctx context.Context, q core.Queryer, review string) (answers.GivenAnswer, error) {
	viewer, err := s.RequestViewer(ctx)
	if err != nil {
		return answers.GivenAnswer{}, err
	}
	var artifact string
	if err := q.QueryRow(ctx, `select artifact_id::text from artifact_reviews where id = $1`, review).Scan(&artifact); err != nil {
		return answers.GivenAnswer{}, fmt.Errorf("find the artifact of the review %s: %w", review, err)
	}
	read := artifactAnswers{answerActs: newAnswerActs(artifact)}
	if err := readParts(ctx, q, artifactAnswersStatement(` where artifact_reviews.id = (select $2::uuid)`), read.parts(),
		artifact, review, access.VisibilityArgument(viewer)); err != nil {
		return answers.GivenAnswer{}, fmt.Errorf("read the act of the review %s: %w", review, err)
	}
	_, reviewed := read.acts()
	act := reviewed[review]
	if !read.found || act == nil || act.decided != nil || act.reviews[0].ID != review {
		return answers.GivenAnswer{}, pgx.ErrNoRows
	}
	return read.answer(ctx, act), nil
}
