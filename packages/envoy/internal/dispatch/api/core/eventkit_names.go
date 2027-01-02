package core

import (
	"context"
	"encoding/json"
	"net/http"
	"time"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/core/eventkit"
	"github.com/sjawhar/envoy/internal/dispatch/api/core/sightkit"
	"github.com/sjawhar/envoy/internal/dispatch/api/core/wirekit"
	"github.com/sjawhar/envoy/internal/dispatch/asof"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// These names go when their last user names them in core/eventkit.
type (
	AcceptedDelivery           = eventkit.AcceptedDelivery
	DeliveryWrite              = eventkit.DeliveryWrite
	EventListOptions           = eventkit.EventListOptions
	InboxCountRow              = eventkit.InboxCountRow
	MyHistoryQuery             = eventkit.MyHistoryQuery
	OwnerEventsRead            = eventkit.OwnerEventsRead
	OwnerEventsV2Query         = eventkit.OwnerEventsV2Query
	ReadShape                  = eventkit.ReadShape
	ReadShapeMember            = eventkit.ReadShapeMember
	RecordedUnsubscribeRequest = eventkit.RecordedUnsubscribeRequest
	ReplyRead                  = eventkit.ReplyRead
	ScopedEvent                = eventkit.ScopedEvent
	SettleNotices              = eventkit.SettleNotices
	UndecodablePlanError       = eventkit.UndecodablePlanError
	eventReads                 = eventkit.EventReads
	eventRows                  = eventkit.EventRows
	recordedPlan               = eventkit.RecordedPlan
)

const (
	AdvancesIssueNotFoundText = eventkit.AdvancesIssueNotFoundText
	AsOfParameter             = eventkit.AsOfParameter
	CheckDefectSettleBound    = eventkit.CheckDefectSettleBound
	ConversationPostSQL       = eventkit.ConversationPostSQL
	EventLogSelect            = eventkit.EventLogSelect
	EventSelect               = eventkit.EventSelect
	MaxEventIDs               = eventkit.MaxEventIDs
	MaxEventPage              = eventkit.MaxEventPage
	MaxEventReplay            = eventkit.MaxEventReplay
	MaxIntegerColumn          = eventkit.MaxIntegerColumn
	NoRecordVisibility        = eventkit.NoRecordVisibility
	OwnerLogText              = eventkit.OwnerLogText
	PlainEventRows            = eventkit.PlainEventRows
	PossiblySentReplacedText  = eventkit.PossiblySentReplacedText
	TaskTesterUntracedPrefix  = eventkit.TaskTesterUntracedPrefix
	UntriedReplacedText       = eventkit.UntriedReplacedText
	eventFrom                 = eventkit.EventFrom
	eventLogRows              = eventkit.EventLogRows
	resultSuperseded          = eventkit.ResultSuperseded
	scopedEventRows           = eventkit.ScopedEventRows
)

var (
	ErrMessageMissing        = eventkit.ErrMessageMissing
	EventIDsPastCapRefusal   = eventkit.EventIDsPastCapRefusal
	EventTypesInvalidRefusal = eventkit.EventTypesInvalidRefusal
	LimitRefusal             = eventkit.LimitRefusal
	OffsetRefusal            = eventkit.OffsetRefusal
	PositionRefusal          = eventkit.PositionRefusal
	PriorityRefusals         = eventkit.PriorityRefusals
	SeqPosition              = eventkit.SeqPosition
	ThreadList               = eventkit.ThreadList
	ThreadPosition           = eventkit.ThreadPosition
	UndeclaredKeyRefusal     = eventkit.UndeclaredKeyRefusal
	WithheldEventActor       = eventkit.WithheldEventActor
	askEventKinds            = eventkit.AskEventKinds
	eventScopedSelect        = eventkit.EventScopedSelect
	unreadPriorities         = eventkit.UnreadPriorities
)

func AnswerEvents(events []model.Event, err error) ([]model.Event, error) {
	return eventkit.AnswerEvents(events, err)
}

func BoolOrder(left bool, right bool) int {
	return eventkit.BoolOrder(left, right)
}

func CommentThread(comment model.Comment) string {
	return eventkit.CommentThread(comment)
}

func DeletedSinceTheCut(deletedAt *time.Time, cut asof.Cut) bool {
	return eventkit.DeletedSinceTheCut(deletedAt, cut)
}

func DirectThreadLogins(root model.Actor) []string {
	return eventkit.DirectThreadLogins(root)
}

func EventActorHidden(kind string, actor model.Actor, source string, viewer model.Viewer) bool {
	return eventkit.EventActorHidden(kind, actor, source, viewer)
}

func EventAnswerPayload(event model.Event) (any, error) {
	return eventkit.EventAnswerPayload(event)
}

func EventLogSightSQL(viewerParam string, conversation string) string {
	return eventkit.EventLogSightSQL(viewerParam, conversation)
}

func EventPage(ctx context.Context, owner sightkit.Owner, options eventkit.EventListOptions) (string, []any, error) {
	return eventkit.EventPage(ctx, owner, options)
}

func EventPageAtTheCut(ctx context.Context, events []model.Event) error {
	return eventkit.EventPageAtTheCut(ctx, events)
}

func EventQuotesAsk(alias string) string {
	return eventkit.EventQuotesAsk(alias)
}

func EventSourceKind(alias string) string {
	return eventkit.EventSourceKind(alias)
}

func EventsAfterIDSQL(prefix string, condition string) string {
	return eventkit.EventsAfterIDSQL(prefix, condition)
}

func FitsIntegerColumn[N int | int64](number N) bool {
	return eventkit.FitsIntegerColumn[N](number)
}

func HasLiveViewMessageSource(r *http.Request) bool {
	return eventkit.HasLiveViewMessageSource(r)
}

func IntegerPositions(after *string, before *string, field string, last func() (int64, error)) (eventkit.LogPositions, error) {
	return eventkit.IntegerPositions(after, before, field, last)
}

func ListRefusals(more ...apicode.Refusal) []apicode.Refusal {
	return eventkit.ListRefusals(more...)
}

func LogOrder(r *http.Request, sort routing.QuerySort, field string, positions eventkit.LogPositions) routing.QuerySort {
	return eventkit.LogOrder(r, sort, field, positions)
}

func MessageListedSQL(row string) string {
	return eventkit.MessageListedSQL(row)
}

func NoThreadText(id string) string {
	return eventkit.NoThreadText(id)
}

func NoteReadShape(ctx context.Context, shape eventkit.ReadShape) {
	eventkit.NoteReadShape(ctx, shape)
}

func OwnerEventsPage(ctx context.Context, owner sightkit.Owner, read eventkit.OwnerEventsRead) (string, string, []any, []any, error) {
	return eventkit.OwnerEventsPage(ctx, owner, read)
}

func OwnerEventsReadOf(r *http.Request, query eventkit.OwnerEventsV2Query, last int64) (eventkit.OwnerEventsRead, error) {
	return eventkit.OwnerEventsReadOf(r, query, last)
}

func ParseEventLimit(raw string, most int) (int, error) {
	return eventkit.ParseEventLimit(raw, most)
}

func ParseEventListOptions(r *http.Request) (eventkit.EventListOptions, error) {
	return eventkit.ParseEventListOptions(r)
}

func ParseNonNegativeInt(raw string, field string) (int64, error) {
	return eventkit.ParseNonNegativeInt(raw, field)
}

func ProjectHandoffIdentities(ctx context.Context, q wirekit.Queryer, issue string, rows []*model.HandoffSummary) error {
	return eventkit.ProjectHandoffIdentities(ctx, q, issue, rows)
}

func ReadAskSeen(ctx context.Context, q wirekit.Queryer, id string, viewer model.Viewer) (bool, bool, error) {
	return eventkit.ReadAskSeen(ctx, q, id, viewer)
}

func ReadsReceipt(viewer model.Viewer, event model.Event) bool {
	return eventkit.ReadsReceipt(viewer, event)
}

func RunSeen(ctx context.Context) func(model.Actor) bool {
	return eventkit.RunSeen(ctx)
}

func ScopedEventPage(events wirekit.Page[model.Event]) wirekit.Page[eventkit.ScopedEvent] {
	return eventkit.ScopedEventPage(events)
}

func ScopedEvents(events []model.Event) []eventkit.ScopedEvent {
	return eventkit.ScopedEvents(events)
}

func ShownEventTypeSQL(ctx context.Context, arguments []any) (string, []any) {
	return eventkit.ShownEventTypeSQL(ctx, arguments)
}

func Signal(wake chan (struct{})) {
	eventkit.Signal(wake)
}

func SqlDirection(sort routing.QuerySort) string {
	return eventkit.SqlDirection(sort)
}

func ThreadLogText(entries string, filters string, limit string) string {
	return eventkit.ThreadLogText(entries, filters, limit)
}

func UnreadDirectRepliesArgs(actorID string, sessionID *string) []any {
	return eventkit.UnreadDirectRepliesArgs(actorID, sessionID)
}

func UnreadDirectRepliesCTE(viewer string) string {
	return eventkit.UnreadDirectRepliesCTE(viewer)
}

func UnsubscribeRequests(ctx context.Context, q wirekit.Queryer, column string, value any) ([]eventkit.RecordedUnsubscribeRequest, error) {
	return eventkit.UnsubscribeRequests(ctx, q, column, value)
}

func VisibleActor(ctx context.Context, source string, actor model.Actor) model.Actor {
	return eventkit.VisibleActor(ctx, source, actor)
}

func VisibleArtifactAttribution(ctx context.Context, artifact model.Artifact) model.Artifact {
	return eventkit.VisibleArtifactAttribution(ctx, artifact)
}

func VisibleArtifactVersion(ctx context.Context, project string, version model.Version) model.Version {
	return eventkit.VisibleArtifactVersion(ctx, project, version)
}

func VisibleVersionAuthors(ctx context.Context, source string, authors []model.Actor) []model.Actor {
	return eventkit.VisibleVersionAuthors(ctx, source, authors)
}

func actingAgent(actor *model.Actor) (contracts.DispatchWorkflowActor, bool) {
	return eventkit.ActingAgent(actor)
}

func blockPasserWithin(w http.ResponseWriter) eventkit.BlockPasser {
	return eventkit.BlockPasserWithin(w)
}

func decodeRecordedPlan(event *model.Event) (eventkit.RecordedPlan, error) {
	return eventkit.DecodeRecordedPlan(event)
}

func decodeStoredPlan(payload json.RawMessage) (eventkit.StoredPlan, error) {
	return eventkit.DecodeStoredPlan(payload)
}

func dropIssueEligibility(events []model.Event) error {
	return eventkit.DropIssueEligibility(events)
}

func hideDaemon(actor *model.Actor, hides func(contracts.DispatchWorkflowActor) bool, names func(string) bool) error {
	return eventkit.HideDaemon(actor, hides, names)
}

func hidePriorities(kind string, payload map[string]json.RawMessage) bool {
	return eventkit.HidePriorities(kind, payload)
}

func hideWorkflowEventActor(event *model.Event, viewer model.Viewer) bool {
	return eventkit.HideWorkflowEventActor(event, viewer)
}

func placedAgent(actor *model.Actor) (contracts.DispatchWorkflowActor, bool) {
	return eventkit.PlacedAgent(actor)
}

func projectChildEventParent(event *model.Event, viewer model.Viewer) bool {
	return eventkit.ProjectChildEventParent(event, viewer)
}

func readStoredEvents(ctx context.Context, q store.Queryer, kind eventkit.EventRows, log *string, query string, arguments ...any) ([]model.Event, *model.Viewer, error) {
	return eventkit.ReadStoredEvents(ctx, q, kind, log, query, arguments...)
}

func withhold(event *model.Event) {
	eventkit.Withhold(event)
}

func withholdHiddenChild(event *model.Event, sees func(string) bool) (bool, error) {
	return eventkit.WithholdHiddenChild(event, sees)
}

func withoutIssueEligibility(stored []byte) ([]byte, error) {
	return eventkit.WithoutIssueEligibility(stored)
}

func withoutToken(act *model.ActorAct) {
	eventkit.WithoutToken(act)
}
