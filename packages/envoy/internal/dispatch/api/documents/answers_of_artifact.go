package documents

import (
	"context"
	"fmt"
	"net/url"
	"slices"
	"strconv"
	"strings"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/dispatchops/answers"
	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/asks"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/platform/keyset"
)

func placeOfReview(review placedReview) keyset.Place {
	var event keyset.Value
	if review.EventSeq != nil {
		event = keyset.IntegerValue(*review.EventSeq)
	}
	return keyset.Place{event, keyset.IntegerValue(review.CreatedAt.UnixMicro()), keyset.UUIDValue(uuid.MustParse(review.ID))}
}

// artifactAnswers is what one statement reads of an artifact and the acts that reviewed it.
type artifactAnswers struct {
	artifact  string
	found     bool
	total     int
	recorded  []placedReview
	decided   []asks.Decided
	asked     map[string]*asks.Asked
	documents map[string]answeredDocument
}

type placedReview struct {
	model.ArtifactReview `dispatch:"private"`
	place                string
}

// answeredDocument is an artifact as the answers about it show it.
type answeredDocument struct {
	ID, Slug, Name         string
	Project, RefKey        *string
	Seen, Deleted, Retired bool
	Latest                 int
	// Standing is the review that decides whether the artifact is approved.
	Standing *string
}

// answersOfArtifact reads a page of the answers that recorded a review of an artifact, and how many there are. One
// statement judges the artifact by what the caller sees, and reads the rest for it alone.
func (s *Server) answersOfArtifact(ctx context.Context, artifact string, order keyset.Order, page keyset.Page, trees bool) (answers.GivenAnswers, error) {
	viewer, err := s.RequestViewer(ctx)
	if err != nil {
		return answers.GivenAnswers{}, err
	}
	if artifact, err = core.SeenArtifactID(ctx, artifact); err != nil {
		return answers.GivenAnswers{}, err
	}
	read := artifactAnswers{artifact: artifact, asked: map[string]*asks.Asked{}, documents: map[string]answeredDocument{}}
	args := []any{artifact, page.Fetch(), access.VisibilityArgument(viewer)}
	if page.After != nil {
		args = append(args, order.Arguments(page.After)...)
	}
	if err := readParts(ctx, s.StoreOf(ctx).Pool, artifactAnswersStatement(order, page.After != nil), read.parts(), args...); err != nil {
		return answers.GivenAnswers{}, fmt.Errorf("read the answers about an artifact: %w", err)
	}
	if !read.found {
		return answers.GivenAnswers{}, core.ArtifactNotFound()
	}
	act := read.acts()
	listed, next := keyset.Sort(page, slices.DeleteFunc(read.recorded, func(review placedReview) bool { return review.ArtifactID != artifact }), placeOfReview)
	given := answers.GivenAnswers{Items: make([]answers.GivenAnswer, len(listed)), Total: read.total, Next: next}
	reader := s.ReadDisplayTrees(ctx, trees)
	for index, review := range listed {
		given.Items[index] = read.answer(ctx, act[review.ID])
		shapeAnswer(&given.Items[index], reader)
	}
	reader.Resolve()
	return given, nil
}

// artifactAnswersStatement reads the parts of artifactAnswers. An act has several reviews only under a request, which
// names each of their artifacts, or as the approval of a parent: docs.Ledger refuses any other. So the cost does not follow
// the number of artifacts of the issue. It can read a review that the page leaves out, of the time of one that it holds.
func artifactAnswersStatement(order keyset.Order, later bool) string {
	after := ""
	if later {
		after = ` where ` + order.After(4)
	}
	return statementOfParts(asks.SightTable("$3")+`, place as materialized (
		select artifacts.id, artifacts.issue_key, artifacts.project_key from sight cross join artifacts
		where artifacts.id = (select $1::uuid) and `+access.DocumentClause("artifacts", asks.AnsweredSight)+`
	), reviewed as materialized (
		select artifact_reviews.id, event_seq, created_at, ask_id, kind from place join artifact_reviews on artifact_id = place.id
	), listed as materialized (
		select created_at, ask_id, kind from reviewed artifact_reviews`+after+` order by `+order.Terms()+` limit (select $2::bigint)
	), recorded as materialized (
		select `+docs.ReviewColumns+`,
			(select coalesce(placed.issue_key, placed.id::text) from artifacts placed where placed.id = artifact_reviews.artifact_id) as place
		from artifact_reviews
		where artifact_id = any(array(
			select place.id from place
			union all select requested.id from listed join asks on asks.id = listed.ask_id cross join lateral (`+requestedArtifacts("asks.approval")+`) requested
			union all select given.artifact_id from artifact_reviews given
				where exists (select from listed where listed.kind = '`+docs.ReviewKindParentOwner+`')
					and given.kind = '`+docs.ReviewKindParentOwner+`' and given.created_at = any(array(select listed.created_at from listed))
		)) and created_at = any(array(select listed.created_at from listed))
	)`, new(artifactAnswers).parts())
}

// requestedArtifacts selects the id of each artifact that an approval request names. An older request names one alone.
func requestedArtifacts(approval string) string {
	return `select named.id::uuid from jsonb_array_elements_text(
		jsonb_path_query_array(` + approval + `, '$.documents[*].artifact_id') || jsonb_path_query_array(` + approval + `, '$.artifact_id')
	) named(id)`
}

func (read *artifactAnswers) parts() []asks.Part {
	return []asks.Part{
		{Select: `select exists (select from place), (select count(*) from reviewed)`, Keep: func(row pgx.Row) error {
			return row.Scan(&read.found, &read.total)
		}},
		{Select: `select * from recorded`, Keep: func(row pgx.Row) error {
			var review placedReview
			var err error
			review.ArtifactReview, err = docs.ScanReview(row, &review.place)
			read.recorded = append(read.recorded, review)
			return err
		}},
		asks.DecidedPartUnchecked(`array(select ask_id::text from listed where ask_id is not null)`, &read.decided),
		asks.AskedPart(`array(select ask_id from listed where ask_id is not null)`, read.asked),
		// The viewer sees the project of place, so each other artifact of that project too.
		{Select: `
			select artifacts.id::text, artifacts.project_key, artifacts.slug, artifacts.name, artifacts.ref_key,
			       coalesce(artifacts.project_key = place.project_key, false),
			       exists (select 1 from artifact_deletions gone where gone.artifact_id = artifacts.id and gone.deleted_at is not null),
			       exists (select 1 from artifact_retirements retired where retired.artifact_id = artifacts.id),
			       coalesce((select max(version.number) from artifact_versions version where version.artifact_id = artifacts.id), 0),
			       standing.id::text
			from place cross join artifacts left join lateral (
				select artifact_reviews.id from artifact_reviews
				where artifact_id = artifacts.id and ` + docs.CurrentReviewAuthoritySQL + `
				order by ` + docs.ReviewOrder + ` limit 1
			) standing on true
			where artifacts.id = any(array(select artifact_id::uuid from recorded))`, Keep: func(row pgx.Row) error {
			var document answeredDocument
			err := row.Scan(&document.ID, &document.Project, &document.Slug, &document.Name, &document.RefKey, &document.Seen, &document.Deleted,
				&document.Retired, &document.Latest, &document.Standing)
			read.documents[document.ID] = document
			return err
		}},
	}
}

// answerAct is one act: the answer of an ask, if it is one, and the reviews that it recorded.
type answerAct struct {
	decided *asks.Decided
	reviews []placedReview
}

type actKey struct {
	ask                                   string
	at                                    int64
	kind, giverKind, giver, parent, place string
}

// acts is the act of each review, by the id of the review.
func (read *artifactAnswers) acts() map[string]*answerAct {
	slices.SortFunc(read.recorded, func(one, other placedReview) int {
		return answers.ByEvent.Compare(placeOfReview(one), placeOfReview(other))
	})
	of := map[actKey]*answerAct{}
	for index, decided := range read.decided {
		of[actKey{ask: decided.AskID, at: decided.At.UnixMicro()}] = &answerAct{decided: &read.decided[index]}
	}
	acts := make(map[string]*answerAct, len(read.recorded))
	for _, review := range read.recorded {
		key := actKey{ask: core.Deref(review.AskID), at: review.CreatedAt.UnixMicro()}
		act := of[key]
		if act == nil && review.CarriesVersion == nil {
			key.kind, key.giverKind, key.giver = review.Kind, review.Actor.Kind, review.Actor.ID
			key.parent, key.place = core.Deref(review.ParentIssueKey), review.place
			act = of[key]
		}
		if act == nil || slices.ContainsFunc(act.reviews, func(held placedReview) bool { return held.ArtifactID == review.ArtifactID }) {
			recorded := act != nil
			act = &answerAct{}
			if !recorded && review.CarriesVersion == nil {
				of[key] = act
			}
		}
		act.reviews = append(act.reviews, review)
		acts[review.ID] = act
	}
	return acts
}

func (read *artifactAnswers) answer(ctx context.Context, act *answerAct) answers.GivenAnswer {
	first := act.reviews[0]
	answer := answers.GivenAnswer{
		ID: first.ID, Type: "review", Kind: first.Kind, Outcome: first.State, Actor: core.VisibleActor(ctx, core.Deref(read.documents[first.ArtifactID].Project), first.Actor),
		ByPerson: first.Kind == docs.ReviewKindPerson && first.Actor.Kind == "user" && first.Actor.ID != "", Carried: first.CarriesVersion != nil,
		CreatedAt: first.CreatedAt, Selected: []string{}, AskID: first.AskID, ParentIssueKey: core.ShownIssueKey(ctx, first.ParentIssueKey), Artifacts: []answers.AnsweredArtifact{},
	}
	if given := act.decided; given != nil {
		answer.ID, answer.Type, answer.Text = strconv.FormatInt(given.Event, 10), "answer", given.Answer.Text
		answer.Selected = append(answer.Selected, given.Answer.Selected...)
	}
	for _, review := range act.reviews {
		if document := read.documents[review.ArtifactID]; document.ID == read.artifact || document.Seen && !document.Deleted {
			answer.Artifacts = append(answer.Artifacts, document.answered(review))
		}
	}
	if answer.AskID != nil && read.asked[*answer.AskID] != nil {
		answer.Ask = answeredAsk(*read.asked[*answer.AskID], act.decided)
	}
	return answer
}

func (document answeredDocument) answered(review placedReview) answers.AnsweredArtifact {
	owner := strings.TrimSuffix(core.Deref(document.RefKey), "/"+document.Slug)
	return answers.AnsweredArtifact{
		ID: document.ID, ReviewID: review.ID, EventSeq: review.EventSeq, Name: document.Name, Slug: document.Slug, Project: core.Deref(document.Project),
		Ref:     "dispatch://" + owner + "/artifact/" + url.PathEscape(document.Slug) + "@v" + strconv.Itoa(review.Version),
		Version: review.Version, CarriesVersion: review.CarriesVersion,
		ContentSHA256: review.ContentSHA256, ContentSHA256Source: review.ContentSHA256Source,
		Reason: review.Reason, Stands: document.standsBy(review),
	}
}

func (document answeredDocument) standsBy(review placedReview) bool {
	return core.Deref(document.Standing) == review.ID &&
		(review.State == "changes_requested" || review.Version == document.Latest && !document.Retired)
}

const partStarts = "part_starts"

// statementOfParts gives the rows of every part, with the columns of the other parts null. Each part can select from
// tables.
func statementOfParts(tables string, parts []asks.Part) string {
	var statement strings.Builder
	statement.WriteString(`with ` + tables + ` select * from `)
	for index, part := range parts {
		joined, on := ` full join `, ` on false`
		if index == 0 {
			joined, on = ``, ``
		}
		fmt.Fprintf(&statement, `%s(select true as %s, part.* from (%s) part) part%d%s`, joined, partStarts, part.Select, index, on)
	}
	return statement.String()
}

// readParts runs the statementOfParts of the parts.
func readParts(ctx context.Context, db core.Queryer, statement string, parts []asks.Part, args ...any) error {
	rows, err := db.Query(ctx, statement, args...)
	if err != nil {
		return err
	}
	defer rows.Close()
	var starts []int
	for index, field := range rows.FieldDescriptions() {
		if field.Name == partStarts {
			starts = append(starts, index)
		}
	}
	for rows.Next() {
		values := rows.RawValues()
		of := slices.IndexFunc(starts, func(start int) bool { return values[start] != nil })
		if err := parts[of].Keep(partRow{rows, starts[of] + 1}); err != nil {
			return err
		}
	}
	return rows.Err()
}

type partRow struct {
	rows pgx.Rows
	from int
}

// Scan scans the columns of the one part that the row is of.
func (row partRow) Scan(targets ...any) error {
	all := make([]any, len(row.rows.RawValues()))
	copy(all[row.from:], targets)
	return row.rows.Scan(all...)
}
