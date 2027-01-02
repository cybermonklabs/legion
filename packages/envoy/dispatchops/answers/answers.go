// Package answers declares Dispatch's answers: what people and agents decided, each act of one giver once.
package answers

import (
	"net/http"
	"slices"
	"time"

	"github.com/danielgtaylor/huma/v2"

	"github.com/sjawhar/envoy/dispatchwire"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/platform/keyset"
	"github.com/sjawhar/envoy/internal/dispatch/platform/resource"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
)

// Operations is the module's set.
var Operations = routing.NewSet("answers", routing.Policy{})

// ByEvent is the order of docs.ReviewOrder, read backwards.
var ByEvent = keyset.Order{Name: "event_seq", Fixed: true, Columns: []keyset.Column{
	{SQL: "artifact_reviews.event_seq", Type: keyset.Integer, Empty: keyset.EmptyFirst},
	{SQL: "artifact_reviews.created_at", Type: keyset.Time},
	{SQL: "artifact_reviews.id", Type: keyset.UUID},
}}

// Oldest and Newest are the paging of List in its one order, in each direction.
var Oldest, Newest = resource.PagedBy(ByEvent), resource.PagedBy(ByEvent.Reversed())

// List is the answers about one artifact.
var List = routing.Declare(Operations, routing.Operation[ListInput, ListOutput]{
	Huma: huma.Operation{Method: http.MethodGet, Path: "/answers", Description: "The answers that recorded a review of one artifact: each act once, " +
		"with every artifact that it reviewed. A carried approval is an act of its own. The order event_seq goes with exactly one artifact alone."},
	Policy: routing.Policy{
		Caller: routing.Caller{Kind: routing.CallerSignedIn}, Sight: routing.SightFiltered, Kind: routing.KindCollection, Key: "{id}", Resource: "answers",
		Versions: routing.OnlyV2, Read: routing.Read{Writes: routing.ReadWritesNothing, AsOf: routing.AsOfNoHistory}, CrossProject: true, OnRequestPool: true,
		List: resource.Bounds, Orders: Oldest.Orders(),
		Refusals: slices.Concat(Oldest.Refusals(), resource.ListRefusals, []apicode.Refusal{
			{Condition: apicode.DocumentMissing, Code: apicode.ArtifactNotFound},
		}),
	},
})

type ListInput struct {
	routing.Chain
	resource.TokenPage
	Trees    string `header:"Dispatch-Trees" doc:"1 adds the display tree of each text."`
	Artifact string `query:"artifact" required:"true" doc:"The id of an artifact."`
	Sort     string `query:"sort" required:"true" enum:"event_seq,-event_seq" doc:"event_seq is the number of a review in the log that the artifact's events go to. -event_seq gives the newest review first, and a review that is older than the numbers after all others. Reviews of one place follow by created_at and then by review_id. event_seq gives the exact reverse, so a review without a number comes first."`
}

type ListOutput struct{ Body GivenAnswers }

// GivenAnswers is one page of a list of answers.
type GivenAnswers = dispatchwire.List[GivenAnswer]

// GivenAnswer is one act of one giver: an answer to an ask, or a review of one or more artifacts. Artifacts names those
// that the act recorded a review of, and never what a request named besides.
type GivenAnswer struct {
	ID             string                     `json:"id"`
	Type           string                     `json:"type" enum:"answer,review"`
	Kind           string                     `json:"kind"`
	Outcome        string                     `json:"outcome"`
	Actor          model.Actor                `json:"actor"`
	ByPerson       bool                       `json:"by_person"`
	Carried        bool                       `json:"carried"`
	CreatedAt      time.Time                  `json:"created_at"`
	Selected       []string                   `json:"selected" nullable:"false"`
	SelectedTrees  []displaymodel.DisplayTree `json:"selected_trees,omitempty"`
	Text           *string                    `json:"text"`
	TextTree       displaymodel.DisplayTree   `json:"text_tree,omitempty"`
	AskID          *string                    `json:"ask_id"`
	Ask            *AnsweredAsk               `json:"ask,omitempty"`
	ParentIssueKey *string                    `json:"parent_issue_key,omitempty"`
	Artifacts      []AnsweredArtifact         `json:"artifacts" nullable:"false"`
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
