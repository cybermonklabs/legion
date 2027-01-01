package documents

import (
	"cmp"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/access"
	apiaccess "github.com/sjawhar/envoy/internal/dispatch/api/access"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/asks"
	askroutes "github.com/sjawhar/envoy/internal/dispatch/asks/routes"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/platform/apiform"
	"github.com/sjawhar/envoy/internal/dispatch/platform/ownhistory"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/texttrees"
)

// GivenAnswer is one act of one giver: an answer to an ask, a decline of it, or a review of one or
// more artifacts. Artifacts names those that the act recorded a review of, and never what a request named besides.
type GivenAnswer struct {
	ID             string                     `json:"id"`
	Type           string                     `json:"type" enum:"answer,decline,review"`
	Kind           string                     `json:"kind"`
	Outcome        string                     `json:"outcome"`
	Actor          model.Actor                `json:"actor"`
	ByPerson       bool                       `json:"by_person"`
	Carried        bool                       `json:"carried"`
	CreatedAt      time.Time                  `json:"created_at"`
	Selected       []string                   `json:"selected"`
	SelectedTrees  []displaymodel.DisplayTree `json:"selected_trees,omitempty"`
	Text           *string                    `json:"text"`
	TextTree       displaymodel.DisplayTree   `json:"text_tree,omitempty"`
	AskID          *string                    `json:"ask_id"`
	Ask            *AnsweredAsk               `json:"ask,omitempty"`
	ParentIssueKey *string                    `json:"parent_issue_key,omitempty"`
	Artifacts      []AnsweredArtifact         `json:"artifacts"`
	Project        string                     `json:"project,omitempty"`
	Root           string                     `json:"root,omitempty"`
	ThroughToken   *model.MyAnswerToken       `json:"through_token,omitempty"`
}

// AnsweredAsk is the ask of an answer as it is now. Current says that it still holds that answer.
type AnsweredAsk struct {
	ID              string                   `json:"id"`
	Question        string                   `json:"question"`
	QuestionTree    displaymodel.DisplayTree `json:"question_tree,omitempty"`
	Kind            string                   `json:"kind"`
	State           string                   `json:"state" closedset:"ask_state"`
	EditedAt        *string                  `json:"edited_at"`
	Current         bool                     `json:"current"`
	Ref             string                   `json:"ref"`
	Owner           model.OpenAskOwner       `json:"owner"`
	WaitingOnPerson string                   `json:"waiting_on_person,omitempty"`
}

// AnsweredArtifact is the review that an act recorded of one artifact. Stands says that the review
// decides now whether the artifact is approved, with any open request for its approval left aside. EventSeq is
// the number of the review's event in the log that the artifact's events go to, and null for a review that is
// older than the numbers.
type AnsweredArtifact struct {
	ID                  string                   `json:"id"`
	ReviewID            string                   `json:"review_id"`
	EventSeq            *int64                   `json:"event_seq"`
	Name                string                   `json:"name"`
	Slug                string                   `json:"slug"`
	Project             string                   `json:"project"`
	Ref                 string                   `json:"ref"`
	Version             int                      `json:"version"`
	CarriesVersion      *int                     `json:"carries_version"`
	ContentSHA256       *string                  `json:"content_sha256"`
	ContentSHA256Source *string                  `json:"content_sha256_source"`
	Reason              *string                  `json:"reason"`
	ReasonTree          displaymodel.DisplayTree `json:"reason_tree,omitempty"`
	Stands              bool                     `json:"stands"`
}

const (
	typeAnswer  = "answer"
	typeDecline = "decline"
	typeReview  = "review"

	outcomeAnswered = "answered"
	outcomeDeclined = "declined"
)

// GivenAnswers are the first answers of a list. Total counts all of them.
type GivenAnswers struct {
	Items []GivenAnswer `json:"items"`
	Total int           `json:"total"`
}

var answerList = core.ListBoundsForAPI{Default: 50, Max: 200, Counts: true}

type answersV2Query struct {
	myAnswersV2Query `dispatch:"private"`
	Ask              *string `query:"ask"`
	Artifact         *string `query:"artifact"`
	Issue            *string `query:"issue"`
}

type answersOfV2Query struct {
	Limit int `query:"limit"`
}

type myAnswersV2Query struct {
	Limit        int        `query:"limit"`
	Type         []string   `query:"type" enum:"answer,decline,review"`
	Project      []string   `query:"project"`
	Root         *string    `query:"root"`
	ThroughToken *bool      `query:"through_token"`
	TokenName    *string    `query:"token_name"`
	From         *time.Time `query:"from"`
	To           *time.Time `query:"to"`
}

// filters refuses a value with the code that every final address has for it (apicode.ValueInvalid): the one of
// ownhistory.V2Query is that of /me/answers and /me/reviews.
func (query myAnswersV2Query) filters() (ownhistory.Filters, error) {
	filters, err := ownhistory.V2Query{
		Project: query.Project, Root: query.Root, ThroughToken: query.ThroughToken, TokenName: query.TokenName, From: query.From, To: query.To,
	}.Filters()
	if err != nil {
		return ownhistory.Filters{}, apicode.Refuse(apicode.InvalidInput, "%s", err)
	}
	return filters, nil
}

func (s *Server) listAskAnswersV2(w http.ResponseWriter, r *http.Request) {
	limit, id := core.V2Query[answersOfV2Query](r).Limit, r.PathValue("id")
	s.writeAnswers(w, r, nil, (*answerRead).readViewer, func(read *answerRead) ([]answerAct, int, error) {
		if _, err := uuid.Parse(id); err != nil {
			return nil, 0, askroutes.NoAsk(id)
		}
		b := &pgx.Batch{}
		read.queueAsks(b, []string{id})
		if err := read.asks.Send(read.ctx, b); err != nil {
			return nil, 0, err
		}
		if read.asked[id] == nil {
			return nil, 0, askroutes.NoAsk(id)
		}
		decided, err := read.asks.DecidedUnchecked(read.ctx, []string{id})
		if err != nil {
			return nil, 0, err
		}
		if read.asked[id].Kind == "approval" {
			if err := read.recordedOf(decided); err != nil {
				return nil, 0, err
			}
		}
		return newest(read.decidedActs(decided), limit), len(decided), nil
	})
}

func (s *Server) listIssueAnswersV2(w http.ResponseWriter, r *http.Request) {
	limit, key := core.V2Query[answersOfV2Query](r).Limit, r.PathValue("key")
	sees := func(read *answerRead) error {
		b := &pgx.Batch{}
		if err := apiaccess.QueueSeen(read.ctx, b, core.ProjectPathIssueForAPI, r, core.IssueNotFoundV2(key), func(viewer model.Viewer) { read.viewer = viewer }); err != nil {
			return err
		}
		if err := read.asks.Send(read.ctx, b); err != nil {
			return err
		}
		return read.keepViewer()
	}
	s.writeAnswers(w, r, nil, sees, func(read *answerRead) ([]answerAct, int, error) {
		asked, err := read.asks.OfIssueUnchecked(read.ctx, key)
		if err != nil {
			return nil, 0, err
		}
		decided, err := read.asks.DecidedUnchecked(read.ctx, asked)
		if err != nil {
			return nil, 0, err
		}
		recorded, err := read.reviews(`where artifact_id in (select placed.id from artifacts placed where placed.issue_key = $1)
			order by `+recordedOrder, key)
		if err != nil {
			return nil, 0, err
		}
		acts := slices.DeleteFunc(groupActs(recorded, decided), func(act answerAct) bool {
			return act.decided == nil && !slices.ContainsFunc(act.reviews, func(review placedReview) bool { return !review.deleted })
		})
		return newest(acts, limit), len(acts), nil
	})
}

func (s *Server) listMyDecisionsV2(w http.ResponseWriter, r *http.Request) {
	caller, ok := s.ActingPerson(w, r)
	if !ok {
		return
	}
	query := core.V2Query[myAnswersV2Query](r)
	filters, err := query.filters()
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	credential, err := core.CredentialArgumentIn(r.Context())
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	wants := func(kind string) bool { return len(query.Type) == 0 || slices.Contains(query.Type, kind) }
	list := func(read *answerRead) ([]answerAct, int, error) {
		var answered, declined asks.OwnDecided
		var reviewed []placedReview
		var reviews int
		b := &pgx.Batch{}
		if wants(typeAnswer) {
			asks.QueueAnsweredBy(b, caller, credential, filters, query.Limit, read.recorded(model.Viewer{}, asks.AnsweredSight), &answered, read.asked, &read.viewer)
		}
		if wants(typeDecline) {
			asks.QueueDeclinedBy(b, caller, read.viewer, filters, query.Limit, &declined)
		}
		if wants(typeReview) {
			read.queueReviewedFor(b, caller, filters, query.Limit, &reviewed, &reviews)
		}
		if err := read.asks.Send(read.ctx, b); err != nil {
			return nil, 0, err
		}
		if wants(typeAnswer) {
			if err := read.keepViewer(); err != nil {
				return nil, 0, err
			}
		}
		acts := newestWithTies(slices.Concat(read.decidedActs(answered.Newest), groupActs(nil, declined.Newest), groupActs(reviewed, nil)), query.Limit)
		if err := read.load(acts); err != nil {
			return nil, 0, err
		}
		return newest(acts, query.Limit), answered.Total + declined.Total + reviews, nil
	}
	if wants(typeDecline) || wants(typeReview) {
		s.writeAnswers(w, r, &caller, (*answerRead).readViewer, list)
		return
	}
	given, err := listsAnswers(list).given(&answerRead{ctx: r.Context(), db: s.Deps.Store.Pool, asks: s.AskReads(), mine: &caller})
	s.writeGiven(w, r, given, err)
}

func (read answerRead) queueReviewedFor(b *pgx.Batch, person model.Actor, filters ownhistory.Filters, limit int, newest *[]placedReview, total *int) {
	const given = `review.kind = 'person' and review.actor->>'kind' = 'user' and user_threads_login(review.actor->>'id') = (select $1::text)`
	args := []any{model.CanonicalLogin(person.ID), limit}
	everyRow := access.SeesEveryRow(read.viewer)
	_, under := refs.IssueWalks(read.viewer, "$3")
	kept := ""
	if !everyRow {
		args = append(args, access.VisibilityArgument(read.viewer))
		kept = " and " + access.DocumentClause("ar", "$3")
	}
	kept += filters.Where(&args, ownhistory.Columns{
		Project: "ar.project_key", Issue: "ar.issue_key",
		ActRecorded: "coalesce(review.actor->'act', 'null'::jsonb) <> 'null'::jsonb", TokenName: "review.actor->'act'->>'token_name'",
		At: "review.created_at", OnePlan: true,
	}, under)
	placed := ""
	if filters.ByPlace() || !everyRow {
		placed = "join artifacts ar on ar.id = review.artifact_id"
	}
	b.Queue(`
		with mine as materialized (
			select review.id, review.created_at from artifact_reviews review `+placed+`
			where review.ask_id is null and `+given+kept+`
			union all
			select review.id, review.created_at from artifact_reviews review `+placed+`
			where review.ask_id is not null and review.carries_version is not null and `+given+kept+`
			  and not exists (
				select 1 from person_answers answer
				where answer.ask_id = review.ask_id and answer.event_id is not null and answer.at = review.created_at
			  )
			union all
			select review.id, review.created_at from artifact_reviews review join artifacts ar on ar.id = review.artifact_id
			left join issues child on child.key = ar.issue_key
			left join projects p on p.key = ar.project_key
			where review.kind = 'parent_owner' and user_threads_login(coalesce(child.assignee, p.default_assignee)) = (select $1::text)`+kept+`
		), counted as materialized (
			select count(*) as reviews, count(distinct mine.created_at) as times from mine
		), together as (
			select distinct review.created_at, review.kind, review.actor->>'kind' as giver_kind, review.actor->>'id' as giver,
			       review.parent_issue_key, coalesce(ar.issue_key, ar.id::text) as place, review.artifact_id
			from artifact_reviews review join artifacts ar on ar.id = review.artifact_id
			where review.carries_version is null and review.id in (
				select mine.id from mine join (select created_at from mine group by created_at having count(*) > 1) shared using (created_at)
			)
		)
		select newest.*, counted.reviews - case when counted.reviews = counted.times then 0 else (
			select count(*) from together) - (
			select count(*) from (select distinct created_at, kind, giver_kind, giver, parent_issue_key, place from together) acts
		) end
		from counted left join (
			select `+placedReviewColumns+` from artifact_reviews
			where artifact_reviews.id in (
				select mine.id from mine order by mine.created_at desc
				limit (select $2::bigint + counted.reviews - counted.times from counted)
			)
		) newest on true
		order by newest.event_seq nulls first, newest.created_at, newest.id`, args...).Query(func(rows pgx.Rows) error {
		for rows.Next() {
			if values := rows.RawValues(); values[0] == nil {
				into := make([]any, len(values))
				into[len(values)-1] = total
				if err := rows.Scan(into...); err != nil {
					return fmt.Errorf("count the reviews of a person: %w", err)
				}
				continue
			}
			review, err := scanPlacedReview(rows, total)
			if err != nil {
				return fmt.Errorf("read the reviews of a person: %w", err)
			}
			*newest = append(*newest, review)
		}
		if err := rows.Err(); err != nil {
			return fmt.Errorf("read the reviews of a person: %w", err)
		}
		return nil
	})
}

func newest(acts []answerAct, limit int) []answerAct {
	slices.SortFunc(acts, func(one, other answerAct) int {
		return cmp.Or(other.at().Compare(one.at()), strings.Compare(other.id(), one.id()))
	})
	return acts[:min(limit, len(acts))]
}

// newestWithTies keeps each act that newest can keep once the events of the declines, which give them their ids, are read.
func newestWithTies(acts []answerAct, limit int) []answerAct {
	if len(acts) <= limit || limit == 0 {
		return acts[:min(limit, len(acts))]
	}
	slices.SortFunc(acts, func(one, other answerAct) int { return other.at().Compare(one.at()) })
	last := acts[limit-1].at()
	return slices.DeleteFunc(acts, func(act answerAct) bool { return act.at().Before(last) })
}

// writeAnswers reads a list and, by sees, the access of its caller in one snapshot. The gate judged the list's target before
// that snapshot, so sees or the list judges it again.
func (s *Server) writeAnswers(w http.ResponseWriter, r *http.Request, mine *model.Actor, sees func(*answerRead) error, list listsAnswers) {
	var given GivenAnswers
	err := s.Deps.Store.Pool.InSnapshot(r.Context(), func(tx pgx.Tx) error {
		read := &answerRead{ctx: r.Context(), db: tx, asks: s.AskReads().InRead(tx), mine: mine}
		err := sees(read)
		if err == nil {
			given, err = list.given(read)
		}
		return err
	})
	s.writeGiven(w, r, given, err)
}

func (read *answerRead) readViewer() (err error) {
	read.ctx, read.viewer, err = core.SnapshotViewerOf(read.ctx, read.db)
	return err
}

// keepViewer is readViewer for a viewer that a statement of the list gave back.
func (read *answerRead) keepViewer() (err error) {
	access.KeepReader(read.ctx, read.viewer)
	read.ctx, _, err = core.WithSnapshotViewer(read.ctx, read.viewer)
	return err
}

func (s *Server) writeGiven(w http.ResponseWriter, r *http.Request, given GivenAnswers, err error) {
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	reader := s.ReadDisplayTrees(r.Context(), texttrees.Wanted(r))
	for index := range given.Items {
		given.Items[index].shape(reader)
	}
	reader.Resolve()
	core.WriteJSON(w, http.StatusOK, given)
}

type listsAnswers func(read *answerRead) ([]answerAct, int, error)

func (list listsAnswers) given(read *answerRead) (GivenAnswers, error) {
	read.artifacts, read.asked, read.reviewed = map[string]answeredDocument{}, map[string]*asks.Asked{}, map[int64][]placedReview{}
	acts, total, err := list(read)
	if err != nil {
		return GivenAnswers{}, err
	}
	answers, err := read.answers(acts)
	return GivenAnswers{Items: answers, Total: total}, err
}

func (answer *GivenAnswer) shape(reader *texttrees.Reader) {
	reader.TextOf(&answer.TextTree, answer.Text)
	texttrees.RegisterSelectedLabels(reader, answer.Selected, &answer.SelectedTrees)
	if answer.Ask != nil {
		reader.Text(&answer.Ask.QuestionTree, answer.Ask.Question)
	}
	for index := range answer.Artifacts {
		artifact := &answer.Artifacts[index]
		reader.TextOf(&artifact.ReasonTree, artifact.Reason)
	}
}

type answerRead struct {
	ctx       context.Context
	db        core.Queryer
	viewer    model.Viewer
	asks      *asks.Reads
	artifacts map[string]answeredDocument
	asked     map[string]*asks.Asked
	// reviewed are the reviews that each answer recorded, by its event.
	reviewed map[int64][]placedReview
	mine     *model.Actor
}

// answeredDocument is an artifact as the answers about it show it. Root is there where Placed says that it was read.
type answeredDocument struct {
	ID, Project, Root, Slug, Name, RefKey string
	IssueKey                              *string
	Deleted, Retired, Seen, Placed        bool
	Latest                                int
	// Standing is the review that decides whether the artifact is approved, or "".
	Standing, StandingState string
	StandingVersion         int
}

type answerAct struct {
	decided *asks.Decided
	reviews []placedReview
	about   string
}

type placedReview struct {
	model.ArtifactReview `dispatch:"private"`
	place                string
	deleted              bool
}

// recordedAs is the event that recorded the review, or 0 for an old one whose event nobody kept.
func (review placedReview) recordedAs() int64 {
	if review.EventSeq == nil {
		return 0
	}
	return *review.EventSeq
}

type decidedKey struct {
	ask string
	at  int64
}

type actKey struct {
	decidedKey
	kind, giverKind, giver, parent, place string
}

const recordedOrder = `event_seq nulls first, created_at, artifact_reviews.id`

const placedReviewColumns = docs.ReviewColumns + `,
	(select coalesce(placed.issue_key, placed.id::text) from artifacts placed where placed.id = artifact_reviews.artifact_id) as place,
	exists (select 1 from artifact_deletions gone where gone.artifact_id = artifact_reviews.artifact_id and gone.deleted_at is not null) as deleted`

func scanPlacedReview(row pgx.Row, after ...any) (placedReview, error) {
	var review placedReview
	var err error
	review.ArtifactReview, err = docs.ScanReview(row, append([]any{&review.place, &review.deleted}, after...)...)
	return review, err
}

func (read answerRead) reviews(which string, args ...any) ([]placedReview, error) {
	rows, err := read.db.Query(read.ctx, `select `+placedReviewColumns+` from artifact_reviews `+which, args...)
	if err != nil {
		return nil, fmt.Errorf("read the reviews of answers: %w", err)
	}
	return pgx.CollectRows(rows, func(row pgx.CollectableRow) (placedReview, error) { return scanPlacedReview(row) })
}

func groupActs(recorded []placedReview, decided []asks.Decided) []answerAct {
	acts := make([]answerAct, len(decided), len(decided)+len(recorded))
	of := make(map[actKey]int, len(acts))
	for index := range decided {
		acts[index].decided = &decided[index]
		of[actKey{decidedKey: decidedKey{ask: decided[index].AskID, at: decided[index].At.UnixMicro()}}] = index
	}
	for _, review := range recorded {
		key := actKey{decidedKey: decidedKey{ask: core.Deref(review.AskID), at: review.CreatedAt.UnixMicro()}}
		index, held := of[key]
		if !held && review.CarriesVersion == nil {
			key.kind, key.giverKind, key.giver = review.Kind, review.Actor.Kind, review.Actor.ID
			key.parent, key.place = core.Deref(review.ParentIssueKey), review.place
			index, held = of[key]
		}
		switch {
		case held && !acts[index].reviewed(review.ArtifactID):
			acts[index].reviews = append(acts[index].reviews, review)
			continue
		case !held && review.CarriesVersion == nil:
			of[key] = len(acts)
		}
		acts = append(acts, answerAct{reviews: []placedReview{review}})
	}
	return acts
}

func (act answerAct) reviewed(artifactID string) bool {
	return slices.ContainsFunc(act.reviews, func(review placedReview) bool { return review.ArtifactID == artifactID })
}

func (act answerAct) askID() *string {
	if act.decided != nil {
		return &act.decided.AskID
	}
	return act.reviews[0].AskID
}

func (act answerAct) at() time.Time {
	if act.decided != nil {
		return act.decided.At
	}
	return act.reviews[0].CreatedAt
}

func (act answerAct) id() string {
	if act.decided != nil {
		return strconv.FormatInt(act.decided.Event, 10)
	}
	return act.reviews[0].ID
}

func (read answerRead) queueArtifacts(b *pgx.Batch, ids []string) {
	if len(ids) == 0 {
		return
	}
	root := noRoot
	if read.mine != nil {
		topIssue, _ := refs.IssueWalks(read.viewer, "$2")
		root = topIssue("artifacts.issue_key")
	}
	columns, from := artifactColumns(artifactSeen(read.viewer, "$2"), root)
	b.Queue(`select `+columns+` from `+from+` where artifacts.id = any((select $1::uuid[])::uuid[])`, append([]any{ids}, read.sightArgument()...)...).Query(func(found pgx.Rows) error {
		var row artifactRow
		if _, err := pgx.ForEachRow(found, row.targets(), func() error {
			artifact := row.artifact()
			artifact.Placed = true
			read.artifacts[artifact.ID] = artifact
			return nil
		}); err != nil {
			return fmt.Errorf("read the artifacts of answers: %w", err)
		}
		return nil
	})
}

func (read answerRead) sightArgument() []any {
	if access.SeesEveryRow(read.viewer) {
		return nil
	}
	return []any{access.VisibilityArgument(read.viewer)}
}

func artifactSeen(viewer model.Viewer, sight string) string {
	if access.SeesEveryRow(viewer) {
		return "true"
	}
	return access.DocumentClause("artifacts", sight)
}

const noRoot = "null::text"

// artifactColumns are what artifactRow scans, over a from of artifacts. Seen is whether the viewer sees one.
func artifactColumns(seen, root string) (columns, from string) {
	return `artifacts.id::text, artifacts.issue_key, artifacts.project_key, ` + root + `, artifacts.slug, artifacts.name, artifacts.ref_key, ` + seen + `,
		exists (select 1 from artifact_deletions gone where gone.artifact_id = artifacts.id and gone.deleted_at is not null),
		exists (select 1 from artifact_retirements retired where retired.artifact_id = artifacts.id),
		coalesce((select max(version.number) from artifact_versions version where version.artifact_id = artifacts.id), 0),
		standing.id::text, coalesce(standing.version, 0), standing.state`, `artifacts left join lateral (
			select artifact_reviews.id, version, state from artifact_reviews
			where artifact_id = artifacts.id and ` + docs.CurrentReviewAuthoritySQL + `
			order by ` + docs.ReviewOrder + ` limit 1
		) standing on true`
}

type artifactRow struct {
	id, issueKey, project, root, slug, name, refKey, standing, standingState *string
	seen, deleted, retired                                                   *bool
	latest, standingVersion                                                  *int
}

func (row *artifactRow) targets() []any {
	return []any{&row.id, &row.issueKey, &row.project, &row.root, &row.slug, &row.name, &row.refKey, &row.seen, &row.deleted, &row.retired,
		&row.latest, &row.standing, &row.standingVersion, &row.standingState}
}

func (row *artifactRow) artifact() answeredDocument {
	return answeredDocument{
		ID: *row.id, IssueKey: row.issueKey, Project: core.Deref(row.project), Root: core.Deref(row.root), Slug: *row.slug, Name: *row.name,
		RefKey: core.Deref(row.refKey), Seen: *row.seen, Deleted: *row.deleted, Retired: *row.retired, Latest: *row.latest,
		Standing: core.Deref(row.standing), StandingVersion: *row.standingVersion, StandingState: core.Deref(row.standingState),
	}
}

// requestedArtifacts selects the id of each artifact that an approval request names. An older request names one alone.
func requestedArtifacts(approval string) string {
	return `select named.id::uuid from jsonb_array_elements_text(
		jsonb_path_query_array(` + approval + `, '$.documents[*].artifact_id') || jsonb_path_query_array(` + approval + `, '$.artifact_id')
	) named(id)`
}

// recorded reads into reviewed and artifacts the reviews of an answer and the artifacts that they are of. An act
// reviews the artifacts that its request names as its event holds it, so they lead to its reviews.
func (read answerRead) recorded(viewer model.Viewer, sight string) asks.PerAnswer {
	columns, from := artifactColumns(artifactSeen(viewer, sight), noRoot)
	var id, state, kind *string
	var version *int
	var actor []byte
	var artifact artifactRow
	var review placedReview
	return asks.PerAnswer{
		Select: `
			select review.event_seq as recorded_seq, review.id::text as review_id, review.version as review_version, review.state as review_state,
			       review.kind as review_kind, review.carries_version, review.actor as review_actor, review.parent_issue_key, review.reason,
			       review.content_sha256, review.content_sha256_source, ` + columns + `
			from artifact_reviews review join ` + from + ` on artifacts.id = review.artifact_id
			where jsonb_typeof(said.approval) = 'object' and review.artifact_id = any(array(` + requestedArtifacts("said.approval") + `))
				and review.created_at = e.created_at and review.ask_id = said.id::uuid`,
		Order: `given.recorded_seq nulls first, given.review_id`,
		Targets: append([]any{&review.EventSeq, &id, &version, &state, &kind, &review.CarriesVersion, &actor, &review.ParentIssueKey, &review.Reason,
			&review.ContentSHA256, &review.ContentSHA256Source}, artifact.targets()...),
		Keep: func(event int64) error {
			if id == nil {
				return nil
			}
			kept := review
			kept.ID, kept.ArtifactID, kept.Version, kept.State, kept.Kind = *id, *artifact.id, *version, *state, *kind
			if err := json.Unmarshal(actor, &kept.Actor); err != nil {
				return fmt.Errorf("decode who gave the review %s: %w", kept.ID, err)
			}
			read.reviewed[event] = append(read.reviewed[event], kept)
			if _, held := read.artifacts[kept.ArtifactID]; !held {
				read.artifacts[kept.ArtifactID] = artifact.artifact()
			}
			return nil
		},
	}
}

func (read answerRead) recordedOf(decided []asks.Decided) error {
	events := make([]int64, len(decided))
	for index := range decided {
		events[index] = decided[index].Event
	}
	each := read.recorded(read.viewer, "$2")
	found, err := read.db.Query(read.ctx, `
		select given.* from (
			select e.id as event_id, beside.* from events e cross join lateral `+asks.EventParts+` cross join lateral (`+each.Select+`) beside
			where e.id = any($1::bigint[])
		) given
		order by given.event_id, `+each.Order, append([]any{events}, read.sightArgument()...)...)
	if err != nil {
		return fmt.Errorf("read the reviews of answers: %w", err)
	}
	var event int64
	if _, err := pgx.ForEachRow(found, append([]any{&event}, each.Targets...), func() error { return each.Keep(event) }); err != nil {
		return fmt.Errorf("read the reviews of answers: %w", err)
	}
	return nil
}

func (read answerRead) decidedActs(decided []asks.Decided) []answerAct {
	acts := groupActs(nil, decided)
	for index := range decided {
		for _, review := range read.reviewed[decided[index].Event] {
			if !acts[index].reviewed(review.ArtifactID) {
				acts[index].reviews = append(acts[index].reviews, review)
			}
		}
	}
	return acts
}

func (document answeredDocument) standsBy(review placedReview) bool {
	return document.Standing == review.ID && (document.StandingState == "changes_requested" || document.StandingVersion == document.Latest && !document.Retired)
}

func (read answerRead) load(acts []answerAct) error {
	var askIDs, artifactIDs []string
	var declines []*asks.Decided
	for _, act := range acts {
		if id := act.askID(); id != nil {
			askIDs = append(askIDs, *id)
		}
		if act.decided != nil && act.decided.Event == 0 {
			declines = append(declines, act.decided)
		}
		for _, review := range act.reviews {
			held := read.artifacts[review.ArtifactID]
			if (held.ID == "" || act.decided == nil && !held.Placed) && !slices.Contains(artifactIDs, review.ArtifactID) {
				artifactIDs = append(artifactIDs, review.ArtifactID)
			}
		}
	}
	b := &pgx.Batch{}
	read.queueAsks(b, askIDs)
	read.queueArtifacts(b, artifactIDs)
	asks.QueueDeclineEvents(b, declines)
	return read.asks.Send(read.ctx, b)
}

func (read answerRead) answers(acts []answerAct) ([]GivenAnswer, error) {
	if err := read.load(acts); err != nil {
		return nil, err
	}
	answers := make([]GivenAnswer, len(acts))
	for index, act := range acts {
		answers[index] = read.answer(act)
	}
	if read.mine != nil {
		return answers, read.place(answers, acts)
	}
	return answers, nil
}

func (read answerRead) place(answers []GivenAnswer, acts []answerAct) error {
	through := make([]*model.ActorAct, len(acts))
	for index, act := range acts {
		if act.decided != nil {
			through[index] = act.decided.Act()
			if ask := read.asked[act.decided.AskID]; ask != nil && ask.OnIssue != "" {
				answers[index].Project, answers[index].Root = ask.Project, ask.Root
			}
			continue
		}
		through[index] = act.reviews[0].Actor.Act
		if artifact := read.artifacts[act.reviews[0].ArtifactID]; artifact.IssueKey != nil {
			answers[index].Project, answers[index].Root = artifact.Project, artifact.Root
		}
	}
	tokens, err := read.asks.Through(read.ctx, *read.mine, through)
	if err != nil {
		return err
	}
	for index := range answers {
		answers[index].ThroughToken = tokens[index]
	}
	return nil
}

func (read answerRead) queueAsks(b *pgx.Batch, ids []string) {
	wanted := []string{}
	for _, id := range ids {
		if _, held := read.asked[id]; !held {
			read.asked[id] = nil
			wanted = append(wanted, id)
		}
	}
	asks.QueueAsked(b, read.viewer, wanted, read.mine != nil, read.asked)
}

func (read answerRead) answer(act answerAct) GivenAnswer {
	answer := GivenAnswer{ID: act.id(), Type: typeReview, AskID: act.askID(), Kind: docs.ReviewKindPerson, Selected: []string{}, Artifacts: []AnsweredArtifact{}}
	if given := act.decided; given != nil {
		answer.Actor = given.By
		if given.Declined != nil {
			answer.Type, answer.Outcome, answer.Text = typeDecline, outcomeDeclined, notBlank(given.Declined.Reason)
		} else {
			answer.Type, answer.Outcome, answer.Selected, answer.Text = typeAnswer, outcomeAnswered, given.Answer.Selected, given.Answer.Text
		}
	}
	answer.CreatedAt = act.at()
	project := ""
	if len(act.reviews) > 0 {
		first := act.reviews[0]
		answer.Kind, answer.Outcome, answer.Actor = first.Kind, first.State, first.Actor
		answer.Carried, answer.ParentIssueKey = first.CarriesVersion != nil, core.ShownIssueKey(read.ctx, first.ParentIssueKey)
		project = read.artifacts[first.ArtifactID].Project
	}
	for _, review := range act.reviews {
		if document := read.artifacts[review.ArtifactID]; document.ID == act.about || document.Seen && (!document.Deleted || read.mine != nil) {
			answer.Artifacts = append(answer.Artifacts, answeredArtifact(document, review))
		}
	}
	answer.ByPerson = answer.Kind == docs.ReviewKindPerson && answer.Actor.Kind == "user" && answer.Actor.ID != ""
	if answer.AskID != nil {
		if ask := read.asked[*answer.AskID]; ask != nil {
			answer.Ask, project = answeredAsk(*ask, act.decided), cmp.Or(project, ask.Project)
		}
	}
	answer.Actor = core.VisibleActor(read.ctx, project, answer.Actor)
	return answer
}

func notBlank(text string) *string {
	if text == "" {
		return nil
	}
	return &text
}

func answeredAsk(ask asks.Asked, given *asks.Decided) *AnsweredAsk {
	read := &AnsweredAsk{
		ID: ask.ID, Question: ask.Question, Kind: ask.Kind, State: ask.State, EditedAt: apiform.TimestampPtr(ask.EditedAt),
		Current: given != nil && ask.Holds(*given), Ref: ask.Ref, WaitingOnPerson: ask.Person,
	}
	read.Owner.Document = ask.Document
	if ask.Issue != nil {
		read.Owner.Issue = &model.OpenAskIssue{Key: ask.Issue.Key, Title: ask.Issue.Title}
	}
	return read
}

func answeredArtifact(document answeredDocument, review placedReview) AnsweredArtifact {
	owner := strings.TrimSuffix(document.RefKey, "/"+document.Slug)
	return AnsweredArtifact{
		ID: document.ID, ReviewID: review.ID, EventSeq: review.EventSeq, Name: document.Name, Slug: document.Slug, Project: document.Project,
		Ref:     "dispatch://" + owner + "/artifact/" + url.PathEscape(document.Slug) + "@v" + strconv.Itoa(review.Version),
		Version: review.Version, CarriesVersion: review.CarriesVersion,
		ContentSHA256: review.ContentSHA256, ContentSHA256Source: review.ContentSHA256Source,
		Reason: review.Reason, Stands: document.standsBy(review),
	}
}
