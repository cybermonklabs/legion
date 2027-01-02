package legion

import (
	"bytes"
	"encoding/json"
	"fmt"
	"net/http"

	"github.com/danielgtaylor/huma/v2"

	"github.com/sjawhar/envoy/dispatchbody"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
)

// NoticeBodyMax is the most bytes of the body that holds one notice.
const NoticeBodyMax = 1048748

// PostNotice posts one notice of the daemon's outbox as a comment. Its handler checks the values of the
// body, since Huma would answer each wrong one INVALID_INPUT in the place of the code that the daemon reads.
var PostNotice = routing.Declare(Operations, routing.Operation[NoticeRequest, NoticeAnswer]{
	Huma: huma.Operation{
		Method: http.MethodPost,
		Path:   "/issues/{key}/notices",
		Description: "Post one raw queued notice as an ordinary root issue comment, including on a closed issue. " +
			"Only a credential proving legion-daemon:<PROJECT> for the issue's project may call it, with that exact actor; legion-status is not required. " +
			"body ends with \\n\\n<!-- legion-outbox:N --> for a positive int64 N. Normalize line endings once, then apply ordinary raw block count, 32000 UTF-16 units per block and decision-block rules. " +
			"The default Go JSON encoding of only normalized body and actor is at most 1048576 bytes; alternate spelling and additive members buy no base room. " +
			"Optional artifact_refusal has only status (400..599) and code ([A-Z][A-Z0-9_]{0,127}), at most 172 canonical bytes of overhead; the physical request ceiling is 1048748 bytes. " +
			"Malformed metadata is 400 NOTICE_ARTIFACT_REFUSAL_INVALID in the decoder before key claim. Placement, mentions, delivery, turn, suggestion and visibility members are refused, including null. " +
			"Dispatch adds only required party-address backslashes and the fixed bounded artifact-refusal sentence before the marker, without reapplying ordinary source bounds to that generated growth. " +
			"A delivering party or decision in final source is 500 NOTICE_RENDER_FAILED and writes nothing; a caller that is no proven daemon is 403 NOTICE_DAEMON_REQUIRED, whatever issue the path names, but a limited token is refused before that with its own code, such as 403 READ_ONLY_TOKEN; another project's daemon, a missing issue and an issue that the caller does not see are 403 PROJECT_SCOPE; and a wrong supplied actor is 403 ACTOR_SESSION_MISMATCH. " +
			"Returns 201 with the ordinary comment response and keyed comment recovery under the original row key. A receiver without this route leaves the sender's row pending; no ordinary-route fallback is permitted.",
		DefaultStatus:    http.StatusCreated,
		SkipValidateBody: true,
	},
	Policy: routing.Policy{
		Versions:         routing.OnlyInternal,
		Internal:         routing.InternalAddress{Programs: []routing.Program{routing.LegionDaemon}},
		Caller:           routing.Caller{Kind: routing.CallerNoticeDaemon},
		Sight:            routing.SightPath,
		FullMembersOnly:  true,
		OwnProjectOnly:   true,
		TargetsPathIssue: true,
		Resource:         "comments",
		Kind:             routing.KindCollection,
		Key:              "{id}",
		Scope:            routing.ScopeProject,
		ProjectOf:        routing.ProjectPathIssue,
		NoCommand:        "program-only:daemon notices",
		SharedKeysOf:     "POST /api/v2/issues/{key}/notice-comments",
		BodyLimit: routing.BodyLimit{
			Bytes: NoticeBodyMax, Code: apicode.RequestTooLarge, Message: fmt.Sprintf("request body exceeds %d bytes", NoticeBodyMax),
		},
		Refusals: []apicode.Refusal{
			{Condition: apicode.OwnerBusy, Code: apicode.EditQueueFull},
			{Condition: apicode.IssueMissing, Code: apicode.IssueNotFound},
			{Condition: apicode.CommentInvalid, Code: apicode.InvalidComment},
			{Condition: apicode.ValuePastBound, Code: apicode.CapExceeded},
			{Condition: apicode.BodyHoldsDecisionBlock, Code: apicode.DecisionBlockInBody},
			{Condition: apicode.PostWithdrawn, Code: apicode.PostDeleted},
			{Condition: apicode.MentionInvalid, Code: apicode.MentionInput},
			{Condition: apicode.AskIDShort, Code: apicode.AskIDInput},
			{Condition: apicode.RouteMoved, Code: apicode.RouteChanged},
			{Condition: apicode.TurnWithoutAsk, Code: apicode.TurnRequiresAsk},
			{Condition: apicode.VisibilityNotAdmittedForKind, Code: apicode.VisibilityNotAdmitted},
			{Condition: apicode.AuthorProvedByNobody, Code: apicode.AuthorNamesNobody},
			{Condition: apicode.BodyTooLarge, Code: apicode.RequestTooLarge},
			{Condition: apicode.NoticeCallerNotDaemon, Code: apicode.NoticeDaemonRequired},
			{Condition: apicode.NoticeRefusalMalformed, Code: apicode.NoticeArtifactRefusalInvalid},
			{Condition: apicode.NoticeRenderingFailed, Code: apicode.NoticeRenderFailed},
		},
	},
})

type NoticeRequest struct {
	routing.Chain
	Issue string `path:"key"`
	Body  NoticeCommentInput
}

// NoticeCommentInput is one raw notice and the daemon that sends it. The members after ArtifactRefusal are
// those of a comment that a notice does not take. They are read so that each is refused by its name.
type NoticeCommentInput struct {
	Body            string          `json:"body" required:"true"`
	Actor           *model.Actor    `json:"actor" required:"true"`
	ArtifactRefusal json.RawMessage `json:"artifact_refusal,omitempty"`
	Anchor          json.RawMessage `json:"anchor,omitempty"`
	ReplyTo         json.RawMessage `json:"reply_to,omitempty"`
	ReplyToBlock    json.RawMessage `json:"reply_to_block,omitempty"`
	Quote           json.RawMessage `json:"quote,omitempty"`
	Occurrence      json.RawMessage `json:"occurrence,omitempty"`
	AskID           json.RawMessage `json:"ask_id,omitempty"`
	Mentions        json.RawMessage `json:"mentions,omitempty"`
	Delivery        json.RawMessage `json:"delivery,omitempty"`
	Turn            json.RawMessage `json:"turn,omitempty"`
	Suggestion      json.RawMessage `json:"suggestion,omitempty"`
	Visibility      json.RawMessage `json:"visibility,omitempty"`
}

var _ routing.JSONBodyValidator = (*NoticeCommentInput)(nil)

// ValidateJSONBody refuses a malformed artifact_refusal before the server claims the request's key.
func (input *NoticeCommentInput) ValidateJSONBody([]byte) error {
	_, err := input.Refusal()
	return err
}

// Refusal is the artifact refusal that the notice adds to its text, or nil where it names none.
func (input *NoticeCommentInput) Refusal() (*dispatchbody.ArtifactRefusal, error) {
	if input.ArtifactRefusal == nil {
		return nil, nil
	}
	if bytes.Equal(bytes.TrimSpace(input.ArtifactRefusal), []byte("null")) {
		return nil, apicode.Refuse(apicode.NoticeArtifactRefusalInvalid, "artifact_refusal must hold only status and code")
	}
	var refusal dispatchbody.ArtifactRefusal
	decoder := json.NewDecoder(bytes.NewReader(input.ArtifactRefusal))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&refusal); err != nil {
		return nil, apicode.Refuse(apicode.NoticeArtifactRefusalInvalid, "invalid artifact_refusal: %s", routing.JSONFaultText(err))
	}
	if err := refusal.Validate(); err != nil {
		return nil, apicode.Refuse(apicode.NoticeArtifactRefusalInvalid, "invalid artifact_refusal: %v", err)
	}
	return &refusal, nil
}

// Untaken is the name of the first member that a notice does not take and the body holds, or "".
func (input *NoticeCommentInput) Untaken() string {
	for _, member := range []struct {
		name  string
		value json.RawMessage
	}{
		{"anchor", input.Anchor}, {"reply_to", input.ReplyTo}, {"reply_to_block", input.ReplyToBlock}, {"quote", input.Quote}, {"occurrence", input.Occurrence}, {"ask_id", input.AskID}, {"mentions", input.Mentions}, {"delivery", input.Delivery}, {"turn", input.Turn}, {"suggestion", input.Suggestion}, {"visibility", input.Visibility},
	} {
		if member.value != nil {
			return member.name
		}
	}
	return ""
}

// NoticeAnswer is the comment that the notice became.
type NoticeAnswer struct{ Body NoticeComment }

// NoticeComment is the comment, the thread that the daemon's session follows by it, and what the server
// advises its writer.
type NoticeComment struct {
	displaymodel.ShapedComment
	JoinedThread string                    `json:"joined_thread,omitempty" description:"The first comment of a thread this write made the calling session follow, so a person's later replies there reach it: the new comment where it starts a thread, else the thread's first comment where the session had neither written in it nor followed it, or had left it since. Absent otherwise, on a reply to an ask, on the answer to a mention's delivery and for a person's write."`
	Advice       *displaymodel.WriteAdvice `json:"advice,omitempty"`
}
