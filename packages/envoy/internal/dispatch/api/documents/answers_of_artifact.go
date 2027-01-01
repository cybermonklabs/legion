package documents

import (
	"cmp"
	"fmt"
	"net/http"
	"slices"
	"strings"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/asks"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
)

func (s *Server) listArtifactAnswersV2(w http.ResponseWriter, r *http.Request) {
	credential, err := core.CredentialArgumentIn(r.Context())
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	given, err := listsAnswers(func(read *answerRead) ([]answerAct, int, error) {
		return read.ofArtifact(r.PathValue("id"), credential, core.V2Query[answersOfV2Query](r).Limit)
	}).given(&answerRead{ctx: r.Context(), db: s.Deps.Store.Pool, asks: s.AskReads()})
	s.writeGiven(w, r, given, err)
}

type artifactAnswers struct {
	found    bool
	total    int
	recorded []placedReview
	decided  []asks.Decided
}

// ofArtifact reads the newest reviews of an artifact with the acts that they are of, and how many reviews it has. One
// statement resolves the access of the credential, judges the artifact by it, and reads the rest for it alone.
func (read *answerRead) ofArtifact(id string, credential []byte, limit int) ([]answerAct, int, error) {
	id, err := core.SeenArtifactID(read.ctx, id)
	if err != nil {
		return nil, 0, err
	}
	var given artifactAnswers
	if err := read.readParts(artifactAnswersStatement, read.artifactAnswerParts(&given), id, limit, string(credential)); err != nil {
		return nil, 0, fmt.Errorf("read the answers about an artifact: %w", err)
	}
	if !given.found {
		return nil, 0, core.ArtifactNotFound()
	}
	slices.SortFunc(given.recorded, func(one, other placedReview) int {
		return cmp.Or(cmp.Compare(one.recordedAs(), other.recordedAs()), one.CreatedAt.Compare(other.CreatedAt), strings.Compare(one.ID, other.ID))
	})
	of := make(map[string]answerAct, len(given.recorded))
	for _, act := range groupActs(given.recorded, given.decided) {
		act.about = id
		for _, review := range act.reviews {
			of[review.ID] = act
		}
	}
	acts := make([]answerAct, 0, min(limit, len(given.recorded)))
	for _, review := range slices.Backward(given.recorded) {
		if review.AskID != nil && read.asked[*review.AskID] == nil {
			read.asked[*review.AskID] = nil
		}
		if review.ArtifactID == id && len(acts) < limit {
			acts = append(acts, of[review.ID])
		}
	}
	return acts, given.total, nil
}

var artifactAnswersStatement = statementOfParts(artifactAnswersTables, new(answerRead).artifactAnswerParts(new(artifactAnswers)))

// An act has several reviews only under a request, which names each of their artifacts, or as the approval of a parent:
// docs.Ledger refuses any other. So the cost does not follow the number of artifacts of the issue.
var artifactAnswersTables = asks.SightTable("$3") + `, place as materialized (
		select artifacts.id, artifacts.issue_key, artifacts.project_key from sight cross join artifacts
		where artifacts.id = (select $1::uuid) and ` + access.DocumentClause("artifacts", asks.AnsweredSight) + `
	), reviewed as materialized (
		select artifact_reviews.id, event_seq, created_at, ask_id, kind from place join artifact_reviews on artifact_id = place.id
	), listed as materialized (
		select created_at, ask_id, kind from reviewed artifact_reviews order by ` + docs.ReviewOrder + ` limit (select $2::bigint)
	), recorded as materialized (
		select ` + placedReviewColumns + ` from artifact_reviews
		where artifact_id = any(array(
			select place.id from place
			union all select requested.id from listed join asks on asks.id = listed.ask_id cross join lateral (` + requestedArtifacts("asks.approval") + `) requested
			union all select given.artifact_id from artifact_reviews given
				where exists (select from listed where listed.kind = '` + docs.ReviewKindParentOwner + `')
					and given.kind = '` + docs.ReviewKindParentOwner + `' and given.created_at = any(array(select listed.created_at from listed))
		)) and created_at = any(array(select listed.created_at from listed))
	)`

func (read *answerRead) artifactAnswerParts(given *artifactAnswers) []asks.Part {
	return []asks.Part{
		{Select: `select sight.arg, exists (select from place), (select count(*) from reviewed) from sight`, Keep: func(row pgx.Row) error {
			var sight []byte
			err := row.Scan(&sight, &given.found, &given.total)
			if err != nil {
				return err
			}
			if read.viewer, err = access.ArgumentViewer(sight); err != nil {
				return err
			}
			return read.keepViewer()
		}},
		{Select: `select * from recorded`, Keep: func(row pgx.Row) error {
			review, err := scanPlacedReview(row)
			given.recorded = append(given.recorded, review)
			return err
		}},
		asks.DecidedPartUnchecked(`array(select ask_id::text from listed where ask_id is not null)`, &given.decided),
		asks.AskedPart(`array(select ask_id from listed where ask_id is not null)`, read.asked),
		read.artifactsPart(`array(select artifact_id::uuid from recorded)`),
	}
}

// artifactsPart shows, beside place itself, the artifacts of its project, since its viewer sees that project.
func (read *answerRead) artifactsPart(ids string) asks.Part {
	columns, from := artifactColumns(`coalesce(artifacts.project_key = place.project_key, false)`, noRoot)
	return asks.Part{Select: `select ` + columns + ` from place cross join ` + from + ` where artifacts.id = any(` + ids + `)`, Keep: func(row pgx.Row) error {
		var scanned artifactRow
		if err := row.Scan(scanned.targets()...); err != nil {
			return err
		}
		artifact := scanned.artifact()
		artifact.Placed = true
		read.artifacts[artifact.ID] = artifact
		return nil
	}}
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
func (read *answerRead) readParts(statement string, parts []asks.Part, args ...any) error {
	rows, err := read.db.Query(read.ctx, statement, args...)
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
