package agents

import (
	"net/http"
	"slices"
	"time"

	"github.com/danielgtaylor/huma/v2"

	"github.com/sjawhar/envoy/dispatchwire"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/asof"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/platform/resource"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
)

// AnswersReadAccess is what both versions of the read say of who reads what.
const AnswersReadAccess = "Items from a project are included only if the caller may read that project. " +
	"An agent gets what a limited member wrote only if its credential names the project in which that stands or, where it stands in no project, one that its writer sees; this holds also while no project is private. " +
	"The same holds for an answer, a decline or a comment on another session's question that a limited member asked. " +
	"A session that its recorded projects, the projects it reached or the projects of a credential it used place in a private project the caller may not read " +
	"answers as a session Dispatch holds nothing for, to every caller but that session. " +
	"A limited member gets the same of every session that is not their own agent. " +
	"While a project is private, so does a session of which Dispatch has no record, to every caller but that session and a personal token. " +
	"Every other session answers every caller, also where an agent reads its own with a personal token: an answer, a decline or a comment on a conversation's file " +
	"is left out only where that conversation's session itself answers the caller as one Dispatch holds nothing for, " +
	"and, while a project is private or the caller is a limited member, a message with no issue is left out where the caller may not read it. " +
	"The answers carry the session's direct messages, so a credential without the person scope that names a person, a personal token, is refused " +
	"a session that now acts for another person (403 ACTOR_SESSION_MISMATCH), unless that session answers the caller " +
	"as one Dispatch holds nothing for, and every Legion daemon's session, known or not; the deployment's shared token and a " +
	"service-account token name no person and are not judged so."

// AnswersAtACut is what both versions say of a read at a past time; start is the version's name
// for the start of the window.
func AnswersAtACut(start string) string {
	return "At a cut the window counts from the cut: " + start + " defaults to 72 hours before the cut, a " + start +
		" more than 7 days before the cut is 400 INVALID_QUERY, and a " + start + " after the cut answers no items. Each item has its words at the cut. " +
		"A recipient that a write recorded at its commit counts where its event was written by the cut; any other recipient counts only where its event's published_at is at or before the cut, whenever it was recorded. " +
		"A delivery that a post's own write committed counts where it was committed by the cut and had by the cut no receipt, or none but those of attempts that a Retry of the message in another mode replaced, whatever it ended in; a delivery the listener took counts where its receipt is at or before the cut, and a delivery that any other Retry or an older build opened counts only so; with command_outcomes=true, an accepted command whose attempt had failed by the cut with a recorded outcome or a recognized stopped receipt counts too."
}

var ListAnswers = routing.Declare(Operations, routing.Operation[AnswersInput, AnswersAnswer]{
	Huma: huma.Operation{
		Method: http.MethodGet,
		Path:   "/agents/{session_id}/answers",
		Description: "What people wrote that Dispatch addressed to one session, newest first by at, then by id: " +
			"each ask's current answer (replaced when it changed an earlier answer), each comment at its current body " +
			"(edited_at when edited; a resolved comment stays), each message at its current body (edited_at when " +
			"edited), a deleted comment or message in its place with deleted_at and deleted_by and an empty text, " +
			"and each ask a person declined to answer, once however it arrived, each naming " +
			"its words (text, " +
			"and on declined_your_ask alone dispatch_words, the sentences Dispatch wrote for the asking agent)" +
			". A " +
			"session owns an ask when it wrote the ask or follows it, and only an owner is told that an ask is its " +
			"own: answered_your_ask, declined_your_ask and replied_on_your_ask (which outranks mentioned_you) for an " +
			"owner, answered_an_ask and declined_an_ask for any other session, which reads a reply in an ask's thread " +
			"by the reason that addressed it. It never lists an agent's or the system's words. from and to window " +
			"at, RFC3339, from inclusive and to exclusive: from defaults to 72 " +
			"hours ago, and one older than 7 days or in the future is 400 INVALID_QUERY, as is a to not after from. " +
			"limit 1 to 200 (default 50) and offset page the window; max_chars (1 to 100000) then stops the page " +
			"after the item whose words take the running sum past it, counting the UTF-16 units of text and of " +
			"dispatch_words, while total counts every item in the window. " +
			"command_outcomes=true also includes failed accepted commands with a recorded outcome or a recognized stopped receipt. " +
			"Without it, an accepted command whose attempt failed is left out unless its message reached the session another way. " +
			"Each item that the session's own attempt reached, sent or queued to the session or, with command_outcomes, a failed accepted " +
			"command, or that its own write's delivery to the session lists until that delivery's receipt, comes marked targeted. to is null " +
			"where the request names none. A session_id that is not a session id is 400 " +
			"INVALID_SESSION_ID; a session Dispatch holds nothing for answers an empty page. " +
			"This route returns full pages and takes no after cursor. " + AnswersReadAccess,
	},
	Policy: routing.Policy{
		Versions:     routing.OnlyV2,
		Resource:     "answers",
		Kind:         routing.KindCollection,
		TimeFields:   []string{"at"},
		Caller:       routing.Caller{Kind: routing.CallerSignedIn},
		Sight:        routing.SightOpenOnly,
		Read:         routing.Read{Writes: routing.ReadWritesNothing, AsOf: routing.AsOfAnswers, AtACut: AnswersAtACut("from")},
		AbsentFields: asof.SessionAnswersFields(),
		Refusals: append(slices.Clone(resource.DecodedOffsetRefusals), sessionIDMalformed, actingSessionMismatch,
			apicode.Refusal{Condition: apicode.SessionAnswersWindowInvalid, Code: apicode.InvalidQuery}),
	},
	Answers: routing.AnswerForm{
		NoETag: "This read has no conditional read, since the server would run the same query for a 304, " +
			"and its window's from defaults to 72 hours before the time of the read, the clock's or the cut.",
	},
})

type AnswersInput struct {
	routing.Chain
	routing.PastTime
	SessionID       string                      `path:"session_id"`
	Limit           int                         `query:"limit" minimum:"1" maximum:"200" default:"50"`
	Offset          int                         `query:"offset" minimum:"0"`
	From            routing.Optional[time.Time] `query:"from"`
	To              routing.Optional[time.Time] `query:"to"`
	MaxChars        routing.Optional[int]       `query:"max_chars" minimum:"1" maximum:"100000"`
	CommandOutcomes bool                        `query:"command_outcomes"`
}

type AnswersAnswer struct{ Body SessionAnswersV2 }

type SessionAnswersV2 struct {
	SessionID                                              string     `json:"session_id"`
	From                                                   time.Time  `json:"from"`
	To                                                     *time.Time `json:"to"`
	dispatchwire.Page[displaymodel.SessionAnswerWithTrees] `dispatch:"private"`
}
