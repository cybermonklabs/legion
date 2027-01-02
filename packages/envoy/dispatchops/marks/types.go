package marks

import (
	"encoding/json"
	"maps"
	"net/http"
	"reflect"
	"slices"

	"github.com/danielgtaylor/huma/v2"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
)

// Kinds are the kinds of a mark, in the order of the list.
var Kinds = []string{"issue", "agent", "artifact", "thread", "message", "ask", "answer"}

// Arms are the fields that the mark of each kind takes at /me/marks/{kind}/{id}.
var Arms = map[string]reflect.Type{
	"issue":    reflect.TypeFor[IssueMarkV2Input](),
	"agent":    reflect.TypeFor[AgentMarkV2Input](),
	"artifact": reflect.TypeFor[ArtifactMarkV2Input](),
	"thread":   reflect.TypeFor[ThreadMarkV2Input](),
	"message":  reflect.TypeFor[MessageMarkV2Input](),
	"ask":      reflect.TypeFor[AskMarkV2Input](),
}

// ItemArms are Arms with the kinds that an item alone names.
var ItemArms = func() map[string]reflect.Type {
	arms := maps.Clone(Arms)
	arms["answer"] = reflect.TypeFor[AnswerMarkV2Input]()
	return arms
}()

// MarkV2 is the caller's own state on one object. A field that the mark does not hold is left out.
type MarkV2 struct {
	Kind          string                  `json:"kind" enum:"issue,agent,artifact,thread,message,ask,answer"`
	ID            string                  `json:"id"`
	Pinned        *bool                   `json:"pinned,omitempty"`
	LastReadSeq   *int                    `json:"last_read_seq,omitempty"`
	PinnedItems   *[]PinnedItemV2         `json:"pinned_items,omitempty"`
	Seq           *int64                  `json:"seq,omitempty"`
	ClearedBefore *string                 `json:"cleared_before,omitempty"`
	UnreadReplies *int                    `json:"unread_replies,omitempty"`
	PinnedAt      *string                 `json:"pinned_at,omitempty"`
	ReadThrough   *string                 `json:"read_through,omitempty"`
	ReadVersion   *int                    `json:"read_version,omitempty"`
	ReadAt        *string                 `json:"read_at,omitempty"`
	Dismissed     *bool                   `json:"dismissed,omitempty"`
	DismissedAt   *string                 `json:"dismissed_at,omitempty"`
	Version       *int64                  `json:"version,omitempty"`
	SnoozedUntil  *string                 `json:"snoozed_until,omitempty"`
	Agreed        *bool                   `json:"agreed,omitempty"`
	AgreedAt      *string                 `json:"agreed_at,omitempty"`
	AnswerAt      *string                 `json:"answer_at,omitempty"`
	AskID         *string                 `json:"ask_id,omitempty"`
	Current       *bool                   `json:"current,omitempty"`
	ThroughToken  *model.MyAgreementToken `json:"through_token,omitempty"`
}

type PinnedItemV2 struct {
	Kind string `json:"kind" required:"true" enum:"ask,comment,event,handoff"`
	ID   string `json:"id" required:"true"`
}

// MarkStaleV2 is the refusal of a write over a newer mark, with the mark that is stored.
type MarkStaleV2 struct {
	Code  string `json:"code"`
	Error string `json:"error"`
	State MarkV2 `json:"state"`
}

// MarkUpdatesV2 is how many marks a request wrote. Kept names the agreements that it left as the person made them.
type MarkUpdatesV2 struct {
	Updated int               `json:"updated"`
	Kept    []KeptAgreementV2 `json:"kept,omitempty"`
}

type KeptAgreementV2 struct {
	Kind string `json:"kind" enum:"answer"`
	ID   string `json:"id"`
}

type (
	IssueMarkV2Input struct {
		Pinned      *bool           `json:"pinned"`
		LastReadSeq *int            `json:"last_read_seq"`
		PinnedItems *[]PinnedItemV2 `json:"pinned_items"`
		Seq         *int64          `json:"seq"`
		Actor       *model.Actor    `json:"actor"`
	}
	AgentMarkV2Input struct {
		ClearedBefore *string  `json:"cleared_before"`
		ReadThrough   *string  `json:"read_through"`
		ReadReplies   []string `json:"read_replies"`
		Pinned        *bool    `json:"pinned"`
	}
	ArtifactMarkV2Input struct {
		ReadVersion *int `json:"read_version"`
	}
	ThreadMarkV2Input struct {
		ReadThrough *string `json:"read_through"`
		Dismissed   *bool   `json:"dismissed"`
		Version     *int64  `json:"version"`
	}
	MessageMarkV2Input struct {
		Dismissed     *bool     `json:"dismissed"`
		NewestReply   *string   `json:"newest_reply"`
		UnreadReplies *[]string `json:"unread_replies"`
	}
	AskMarkV2Input struct {
		SnoozedUntil json.RawMessage `json:"snoozed_until" required:"true"`
	}
	AnswerMarkV2Input struct {
		Agreed *bool `json:"agreed" required:"true" nullable:"false"`
	}
)

// TransformSchema states the time that the undecoded member holds.
func (AskMarkV2Input) TransformSchema(_ huma.Registry, s *huma.Schema) *huma.Schema {
	s.Properties["snoozed_until"] = &huma.Schema{AnyOf: []*huma.Schema{
		{Type: huma.TypeString, Format: "date-time", Description: "an RFC3339 timestamp"},
		{Type: huma.TypeNull},
	}}
	return s
}

var _ routing.SessionAddressing = AgentMarkV2Input{}

func (AgentMarkV2Input) SessionsAddressed(r *http.Request) []string {
	return []string{r.PathValue("id")}
}

// MarksPatchV2Input is the body of Write: Items, or Filter with Set.
type MarksPatchV2Input struct {
	Items  []MarkItemV2        `json:"items" nullable:"false"`
	Filter *InboxThreadFilters `json:"filter"`
	Set    *MarkSetV2          `json:"set"`
}

var _ routing.SessionAddressing = MarksPatchV2Input{}

func (body MarksPatchV2Input) SessionsAddressed(*http.Request) []string {
	var sessions []string
	for _, item := range body.Items {
		if item.Kind == "agent" && item.ID != "" {
			sessions = append(sessions, item.ID)
		}
	}
	return sessions
}

// MarkItemV2 is one mark of a write, with the fields of its kind beside the two that name it (Members).
type MarkItemV2 struct {
	Kind    string `json:"kind" required:"true" enum:"issue,agent,artifact,thread,message,ask,answer"`
	ID      string `json:"id" required:"true"`
	members json.RawMessage
}

func (item *MarkItemV2) UnmarshalJSON(data []byte) error {
	var head struct {
		Kind string `json:"kind"`
		ID   string `json:"id"`
	}
	if err := json.Unmarshal(data, &head); err != nil {
		return err
	}
	item.Kind, item.ID, item.members = head.Kind, head.ID, slices.Clone(data)
	return nil
}

// Members are the item's fields as the request sent them.
func (item MarkItemV2) Members() json.RawMessage { return item.members }

// TransformSchema states the item as one of the kinds' own fields, chosen by kind.
func (MarkItemV2) TransformSchema(r huma.Registry, s *huma.Schema) *huma.Schema {
	arms, mapping, err := routing.GroupArms(slices.Sorted(maps.Keys(ItemArms)),
		func(kind string) reflect.Type { return ItemArms[kind] },
		func(kind string) (map[string]any, error) {
			return map[string]any{"$ref": r.Schema(ItemArms[kind], true, "").Ref}, nil
		})
	if err != nil {
		panic(err)
	}
	stated, err := json.Marshal(routing.KeyedMembers(arms, "kind"))
	if err != nil {
		panic(err)
	}
	if err := json.Unmarshal(stated, &s.OneOf); err != nil {
		panic(err)
	}
	s.Extensions = map[string]any{"x-discriminator": map[string]any{"propertyName": "kind", "mapping": mapping}}
	return s
}

type MarkSetV2 struct {
	ReadThrough      *string `json:"read_through"`
	DismissedThrough *string `json:"dismissed_through"`
	Dismissed        *bool   `json:"dismissed"`
}

// InboxScopeFilters narrow the threads of the Inbox by what they belong to.
type InboxScopeFilters struct {
	Priority []string `json:"priority"`
	Urgency  []string `json:"urgency" closedset:"urgency_filter"`
	Project  []string `json:"project"`
	Issue    string   `json:"issue"`
	Artifact string   `json:"artifact"`
}

// InboxThreadFilters narrow the threads of the Inbox by their kind too.
type InboxThreadFilters struct {
	Kind []string `json:"kind"`
	InboxScopeFilters
}
