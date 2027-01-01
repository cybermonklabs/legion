package documents

import (
	"cmp"
	"context"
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
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/core/legionkit"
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
// decides now whether the artifact is approved, with any open request for its approval left aside.
type AnsweredArtifact struct {
	ID                  string                   `json:"id"`
	ReviewID            string                   `json:"review_id"`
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
	Project      []string   `query:"project"`
	Root         *string    `query:"root"`
	ThroughToken *bool      `query:"through_token"`
	TokenName    *string    `query:"token_name"`
	From         *time.Time `query:"from"`
	To           *time.Time `query:"to"`
}

func (query myAnswersV2Query) filters() (ownhistory.Filters, error) {
	return ownhistory.V2Query{
		Project: query.Project, Root: query.Root, ThroughToken: query.ThroughToken, TokenName: query.TokenName, From: query.From, To: query.To,
	}.Filters()
}

func (s *Server) listArtifactAnswersV2(w http.ResponseWriter, r *http.Request) {
	limit := core.V2Query[answersOfV2Query](r).Limit
	s.writeAnswers(w, r, nil, func(read answerRead) ([]answerAct, int, error) {
		artifact, err := core.LoadArtifactRowByID(read.ctx, read.tx, r.PathValue("id"))
		if err != nil {
			return nil, 0, err
		}
		var total int
		if err := read.tx.QueryRow(read.ctx, `select count(*) from artifact_reviews where artifact_id = $1`, artifact.ID).Scan(&total); err != nil {
			return nil, 0, fmt.Errorf("count the reviews of an artifact: %w", err)
		}
		listed, err := read.reviews(`where artifact_id = $1 order by `+docs.ReviewOrder+` limit $2`, artifact.ID, limit)
		if err != nil {
			return nil, 0, err
		}
		acts, err := read.actsOf(listed, artifact)
		return acts, total, err
	})
}

func (s *Server) listAskAnswersV2(w http.ResponseWriter, r *http.Request) {
	limit, id := core.V2Query[answersOfV2Query](r).Limit, r.PathValue("id")
	s.writeAnswers(w, r, nil, func(read answerRead) ([]answerAct, int, error) {
		if _, err := uuid.Parse(id); err != nil {
			return nil, 0, askroutes.NoAsk(id)
		}
		if err := read.loadAsks([]string{id}); err != nil {
			return nil, 0, err
		}
		if read.asked[id] == nil {
			return nil, 0, askroutes.NoAsk(id)
		}
		decided, err := read.asks.DecidedUnchecked(read.ctx, []string{id})
		if err != nil {
			return nil, 0, err
		}
		acts, err := read.withReviews(newest(groupActs(nil, decided), limit))
		return acts, len(decided), err
	})
}

func (s *Server) listIssueAnswersV2(w http.ResponseWriter, r *http.Request) {
	limit, key := core.V2Query[answersOfV2Query](r).Limit, r.PathValue("key")
	s.writeAnswers(w, r, nil, func(read answerRead) ([]answerAct, int, error) {
		if err := core.RefuseMissingIssue(read.ctx, read.tx, key); err != nil {
			return nil, 0, core.IssueNotFoundOf(err, key)
		}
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
	s.writeAnswers(w, r, &caller, func(read answerRead) ([]answerAct, int, error) {
		answered, total, err := read.asks.AnsweredBy(read.ctx, caller, read.viewer, filters, query.Limit)
		if err != nil {
			return nil, 0, err
		}
		declined, declines, err := read.asks.DeclinedBy(read.ctx, caller, read.viewer, filters, query.Limit)
		if err != nil {
			return nil, 0, err
		}
		reviewed, reviews, err := read.reviewedFor(caller, filters, query.Limit)
		if err != nil {
			return nil, 0, err
		}
		carried, err := read.carriedUnderARequestBy(caller, filters)
		if err != nil {
			return nil, 0, err
		}
		acts := slices.Concat(groupActs(nil, answered), groupActs(nil, declined), groupActs(reviewed, nil), carried)
		acts, err = read.withReviews(newest(acts, query.Limit))
		return acts, total + declines + reviews + len(carried), err
	})
}

func (read answerRead) reviewedFor(person model.Actor, filters ownhistory.Filters, limit int) ([]placedReview, int, error) {
	args := []any{model.CanonicalLogin(person.ID)}
	where := read.ownReviews(&args, filters)
	mine := func(columns, since string) string {
		return `select ` + columns + ` from artifact_reviews review join artifacts ar on ar.id = review.artifact_id
			where review.ask_id is null and review.kind = 'person' and review.actor->>'kind' = 'user'
			  and user_threads_login(review.actor->>'id') = $1` + where + since + `
			union all
			select ` + columns + ` from artifact_reviews review join artifacts ar on ar.id = review.artifact_id
			left join issues child on child.key = ar.issue_key
			left join projects p on p.key = ar.project_key
			where review.kind = 'parent_owner' and user_threads_login(coalesce(child.assignee, p.default_assignee)) = $1` + where + since
	}
	var total int
	var oldest *time.Time
	if err := read.tx.QueryRow(read.ctx, `
		with mine as materialized (`+mine(`review.created_at, review.kind, review.actor->>'kind' as giver_kind, review.actor->>'id' as giver,
			review.parent_issue_key, coalesce(ar.issue_key, ar.id::text) as place, review.artifact_id, review.carries_version`, "")+`),
		recorded as materialized (select distinct created_at, kind, giver_kind, giver, parent_issue_key, place, artifact_id from mine where carries_version is null)
		select (select count(*) from mine) - (select count(*) from recorded) +
		       (select count(*) from (select distinct created_at, kind, giver_kind, giver, parent_issue_key, place from recorded) acts),
		       (select min(created_at) from (select distinct created_at from mine order by created_at desc limit `+strconv.Itoa(limit)+`) page)`,
		args...).Scan(&total, &oldest); err != nil {
		return nil, 0, fmt.Errorf("count the reviews of a person: %w", err)
	}
	if oldest == nil {
		return nil, total, nil
	}
	args = append(args, *oldest)
	listed, err := read.reviews(`where artifact_reviews.id in (`+mine(`review.id`, ` and review.created_at >= $`+strconv.Itoa(len(args)))+`
		) order by `+recordedOrder, args...)
	return listed, total, err
}

func (read answerRead) carriedUnderARequestBy(person model.Actor, filters ownhistory.Filters) ([]answerAct, error) {
	args := []any{model.CanonicalLogin(person.ID)}
	where := read.ownReviews(&args, filters)
	carried, err := read.reviews(`where artifact_reviews.id in (
			select review.id from artifact_reviews review join artifacts ar on ar.id = review.artifact_id
			where review.ask_id is not null and review.carries_version is not null and review.kind = 'person'
			  and review.actor->>'kind' = 'user' and user_threads_login(review.actor->>'id') = $1`+where+`
		) order by `+recordedOrder, args...)
	if err != nil {
		return nil, err
	}
	requests := make([]string, len(carried))
	for index, review := range carried {
		requests[index] = *review.AskID
	}
	decided, err := read.asks.DecidedUnchecked(read.ctx, requests)
	if err != nil {
		return nil, err
	}
	return groupActs(carried, decided)[len(decided):], nil
}

func (read answerRead) ownReviews(args *[]any, filters ownhistory.Filters) string {
	_, under := refs.IssueWalks(read.viewer, "$2")
	seen := ""
	if !access.SeesEveryRow(read.viewer) {
		*args = append(*args, access.VisibilityArgument(read.viewer))
		seen = " and " + access.DocumentClause("ar", "$2")
	}
	return seen + filters.Where(args, ownhistory.Columns{
		Project: "ar.project_key", Issue: "ar.issue_key",
		ActRecorded: "coalesce(review.actor->'act', 'null'::jsonb) <> 'null'::jsonb", TokenName: "review.actor->'act'->>'token_name'",
		At: "review.created_at",
	}, under)
}

func newest(acts []answerAct, limit int) []answerAct {
	slices.SortFunc(acts, func(one, other answerAct) int {
		return cmp.Or(other.at().Compare(one.at()), strings.Compare(other.id(), one.id()))
	})
	return acts[:min(limit, len(acts))]
}

func (read answerRead) withReviews(acts []answerAct) ([]answerAct, error) {
	var decided []asks.Decided
	var askIDs []string
	var times []time.Time
	for _, act := range acts {
		if act.decided != nil {
			decided, askIDs, times = append(decided, *act.decided), append(askIDs, act.decided.AskID), append(times, act.decided.At)
		}
	}
	if err := read.loadAsks(askIDs); err != nil {
		return nil, err
	}
	artifacts, issues := []string{}, []string{}
	for _, ask := range read.asked {
		if ask == nil {
			continue
		}
		if ask.ArtifactID != "" {
			artifacts = append(artifacts, ask.ArtifactID)
		}
		if ask.OnIssue != "" {
			issues = append(issues, ask.OnIssue)
		}
	}
	recorded, err := read.recordedAt(times, artifacts, issues)
	if err != nil {
		return nil, err
	}
	grouped := groupActs(recorded, decided)
	for index, at := 0, 0; index < len(acts); index++ {
		if acts[index].decided != nil {
			acts[index], at = grouped[at], at+1
		}
	}
	return acts, nil
}

func (s *Server) writeAnswers(w http.ResponseWriter, r *http.Request, mine *model.Actor, list func(read answerRead) ([]answerAct, int, error)) {
	var answers []GivenAnswer
	var total int
	err := legionkit.Of(s.Server).InReadSnapshot(r.Context(), func(tx pgx.Tx) error {
		ctx, viewer, err := core.SnapshotViewerOf(r.Context(), tx)
		if err != nil {
			return err
		}
		read := answerRead{ctx: ctx, tx: tx, viewer: viewer, asks: s.AskReads().InRead(tx), artifacts: map[string]answeredDocument{},
			asked: map[string]*asks.Asked{}, mine: mine}
		acts, all, err := list(read)
		if err != nil {
			return err
		}
		total = all
		answers, err = read.answers(acts)
		return err
	})
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	reader := s.ReadDisplayTrees(r.Context(), texttrees.Wanted(r))
	for index := range answers {
		answers[index].shape(reader)
	}
	reader.Resolve()
	core.WriteJSON(w, http.StatusOK, GivenAnswers{Items: answers, Total: total})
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
	tx        pgx.Tx
	viewer    model.Viewer
	asks      *asks.Reads
	artifacts map[string]answeredDocument
	asked     map[string]*asks.Asked
	mine      *model.Actor
}

type answeredDocument struct {
	model.Artifact `dispatch:"private"`
	seen           bool
	latest         int
	standing       string
	standsAt       *int
	changesAsked   bool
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

type decidedKey struct {
	ask string
	at  int64
}

type actKey struct {
	decidedKey
	kind, giverKind, giver, parent, place string
}

const recordedOrder = `event_seq nulls first, created_at, artifact_reviews.id`

func (read answerRead) reviews(which string, args ...any) ([]placedReview, error) {
	rows, err := read.tx.Query(read.ctx, `select `+docs.ReviewColumns+`,
		(select coalesce(placed.issue_key, placed.id::text) from artifacts placed where placed.id = artifact_reviews.artifact_id),
		exists (select 1 from artifact_deletions gone where gone.artifact_id = artifact_reviews.artifact_id and gone.deleted_at is not null)
		from artifact_reviews `+which, args...)
	if err != nil {
		return nil, fmt.Errorf("read the reviews of answers: %w", err)
	}
	return pgx.CollectRows(rows, func(row pgx.CollectableRow) (placedReview, error) {
		var review placedReview
		var err error
		review.ArtifactReview, err = docs.ScanReview(row, &review.place, &review.deleted)
		return review, err
	})
}

func (read answerRead) actsOf(listed []placedReview, artifact model.Artifact) ([]answerAct, error) {
	var asked []string
	times := make([]time.Time, len(listed))
	for index, review := range listed {
		times[index] = review.CreatedAt
		if review.AskID != nil && !slices.Contains(asked, *review.AskID) {
			asked = append(asked, *review.AskID)
		}
	}
	decided, err := read.asks.DecidedUnchecked(read.ctx, asked)
	if err != nil {
		return nil, err
	}
	recorded, err := read.recordedAt(times, []string{artifact.ID}, []string{core.Deref(artifact.IssueKey)})
	if err != nil {
		return nil, err
	}
	of := make(map[string]answerAct, len(recorded))
	for _, act := range groupActs(recorded, decided) {
		act.about = artifact.ID
		for _, review := range act.reviews {
			of[review.ID] = act
		}
	}
	acts := make([]answerAct, len(listed))
	for index, review := range listed {
		acts[index] = of[review.ID]
	}
	return acts, nil
}

func (read answerRead) recordedAt(times []time.Time, artifacts, issues []string) ([]placedReview, error) {
	if len(times) == 0 {
		return nil, nil
	}
	return read.reviews(`where artifact_id in (
			select unnest($1::uuid[]) union select placed.id from artifacts placed where placed.issue_key = any($2::text[])
		) and created_at = any($3::timestamptz[])
		order by `+recordedOrder, artifacts, issues, times)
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

func (read answerRead) loadArtifacts(acts []answerAct) error {
	var ids []string
	for _, act := range acts {
		for _, review := range act.reviews {
			if !slices.Contains(ids, review.ArtifactID) {
				ids = append(ids, review.ArtifactID)
			}
		}
	}
	if len(ids) == 0 {
		return nil
	}
	args, seen := []any{ids}, "true"
	if !access.SeesEveryRow(read.viewer) {
		args, seen = append(args, access.VisibilityArgument(read.viewer)), access.DocumentClause("artifacts", "$2")
	}
	rows, err := read.tx.Query(read.ctx, `select `+docs.ArtifactColumns+`, `+seen+`,
			coalesce((select max(version.number) from artifact_versions version where version.artifact_id = artifacts.id), 0),
			standing_review, standing_version, standing_state
		from artifacts`+docs.ArtifactDeletionJoin+`
		left join lateral (
			select artifact_reviews.id::text as standing_review, version as standing_version, state as standing_state
			from artifact_reviews
			where artifact_id = artifacts.id and `+docs.CurrentReviewAuthoritySQL+`
			order by `+docs.ReviewOrder+`
			limit 1
		) standing on true
		where artifacts.id = any($1::uuid[])`, args...)
	if err != nil {
		return fmt.Errorf("read the artifacts of answers: %w", err)
	}
	defer rows.Close()
	for rows.Next() {
		var document answeredDocument
		var standing, state *string
		if document.Artifact, err = docs.ScanArtifact(rows, &document.seen, &document.latest, &standing, &document.standsAt, &state); err != nil {
			return fmt.Errorf("scan an artifact of an answer: %w", err)
		}
		document.standing, document.changesAsked = core.Deref(standing), core.Deref(state) == "changes_requested"
		read.artifacts[document.ID] = document
	}
	if err := rows.Err(); err != nil {
		return fmt.Errorf("read the artifacts of answers: %w", err)
	}
	return nil
}

func (document answeredDocument) standsBy(review placedReview) bool {
	return document.standing == review.ID && (document.changesAsked || *document.standsAt == document.latest && !document.Retired)
}

func (read answerRead) answers(acts []answerAct) ([]GivenAnswer, error) {
	var askIDs []string
	for _, act := range acts {
		if id := act.askID(); id != nil {
			askIDs = append(askIDs, *id)
		}
	}
	if err := read.loadAsks(askIDs); err != nil {
		return nil, err
	}
	if err := read.loadArtifacts(acts); err != nil {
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
	through, issues := make([]*model.ActorAct, len(acts)), make([]string, len(acts))
	for index, act := range acts {
		if act.decided != nil {
			through[index] = act.decided.Act()
			if ask := read.asked[act.decided.AskID]; ask != nil {
				issues[index] = ask.OnIssue
			}
			continue
		}
		through[index] = act.reviews[0].Actor.Act
		issues[index] = core.Deref(read.artifacts[act.reviews[0].ArtifactID].IssueKey)
	}
	tokens, err := read.asks.Through(read.ctx, *read.mine, through)
	if err != nil {
		return err
	}
	args := []any{issues}
	topIssue, _ := refs.IssueWalks(read.viewer, "$2")
	if !access.SeesEveryRow(read.viewer) {
		args = append(args, access.VisibilityArgument(read.viewer))
	}
	rows, err := read.tx.Query(read.ctx, `select named.nth, held.project_key, `+topIssue("named.key")+`
		from unnest($1::text[]) with ordinality as named(key, nth) join issues held on held.key = named.key`, args...)
	if err != nil {
		return fmt.Errorf("read the top issue of answers: %w", err)
	}
	var nth int
	var project string
	var root *string
	if _, err := pgx.ForEachRow(rows, []any{&nth, &project, &root}, func() error {
		answers[nth-1].Project, answers[nth-1].Root = project, core.Deref(root)
		return nil
	}); err != nil {
		return fmt.Errorf("read the top issue of answers: %w", err)
	}
	for index := range answers {
		answers[index].ThroughToken = tokens[index]
	}
	return nil
}

func (read answerRead) loadAsks(ids []string) error {
	wanted := []string{}
	for _, id := range ids {
		if _, held := read.asked[id]; !held {
			read.asked[id] = nil
			wanted = append(wanted, id)
		}
	}
	found, err := read.asks.Asked(read.ctx, read.viewer, wanted)
	for id, ask := range found {
		read.asked[id] = &ask
	}
	return err
}

func (read answerRead) answer(act answerAct) GivenAnswer {
	answer := GivenAnswer{ID: act.id(), AskID: act.askID(), Kind: docs.ReviewKindPerson, Selected: []string{}, Artifacts: []AnsweredArtifact{}}
	if given := act.decided; given != nil {
		answer.Actor, answer.CreatedAt = given.By, given.At
		if given.Declined != nil {
			answer.Outcome, answer.Text = outcomeDeclined, notBlank(given.Declined.Reason)
		} else {
			answer.Outcome, answer.Selected, answer.Text = outcomeAnswered, given.Answer.Selected, given.Answer.Text
		}
	}
	project := ""
	if len(act.reviews) > 0 {
		first := act.reviews[0]
		answer.Kind, answer.Outcome, answer.Actor, answer.CreatedAt = first.Kind, first.State, first.Actor, first.CreatedAt
		answer.Carried, answer.ParentIssueKey = first.CarriesVersion != nil, core.ShownIssueKey(read.ctx, first.ParentIssueKey)
		project = read.artifacts[first.ArtifactID].Project
	}
	for _, review := range act.reviews {
		if document := read.artifacts[review.ArtifactID]; document.ID == act.about || document.seen && (document.DeletedAt == nil || read.mine != nil) {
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
		ID: document.ID, ReviewID: review.ID, Name: document.Name, Slug: document.Slug, Project: document.Project,
		Ref:     "dispatch://" + owner + "/artifact/" + url.PathEscape(document.Slug) + "@v" + strconv.Itoa(review.Version),
		Version: review.Version, CarriesVersion: review.CarriesVersion,
		ContentSHA256: review.ContentSHA256, ContentSHA256Source: review.ContentSHA256Source,
		Reason: review.Reason, Stands: document.standsBy(review),
	}
}
