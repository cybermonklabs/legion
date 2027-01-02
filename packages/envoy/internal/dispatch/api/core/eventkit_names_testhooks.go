//go:build testhooks

package core

import (
	"github.com/sjawhar/envoy/internal/dispatch/api/core/eventkit"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

// These names go when their last user names them in core/eventkit.
type (
	AcceptedDeliveryForTest       = eventkit.AcceptedDeliveryForTest
	DeliveryWriteForTest          = eventkit.DeliveryWriteForTest
	EventListOptionsFieldsForTest = eventkit.EventListOptionsFieldsForTest
	InboxCountRowForTest          = eventkit.InboxCountRowForTest
)

const (
	AsOfParameterForTest    = eventkit.AsOfParameterForTest
	EventFromForTest        = eventkit.EventFromForTest
	EventSelectForTest      = eventkit.EventSelectForTest
	MaxEventIDsForTest      = eventkit.MaxEventIDsForTest
	MaxEventPageForTest     = eventkit.MaxEventPageForTest
	MaxEventReplayForTest   = eventkit.MaxEventReplayForTest
	MaxIntegerColumnForTest = eventkit.MaxIntegerColumnForTest
)

var (
	AskEventKindsForTest              = eventkit.AskEventKindsForTest
	ChildEventIssueKeyPatternForTest  = eventkit.ChildEventIssueKeyPatternForTest
	EventPageForTest                  = eventkit.EventPageForTest
	InboxCountRowWaitsOnForTest       = eventkit.InboxCountRowWaitsOnForTest
	ParseEventListOptionsForTest      = eventkit.ParseEventListOptionsForTest
	SignalForTest                     = eventkit.SignalForTest
	UnreadDirectRepliesArgsForTest    = eventkit.UnreadDirectRepliesArgsForTest
	UnreadDirectRepliesCTEOfForTest   = eventkit.UnreadDirectRepliesCTEOfForTest
	UnsubscribeRequestsForTest        = eventkit.UnsubscribeRequestsForTest
	VisibleArtifactAttributionForTest = eventkit.VisibleArtifactAttributionForTest
)

func EventAnswerPayload(event model.Event) (any, error) {
	return eventkit.EventAnswerPayload(event)
}

func NewEventListOptionsForTest(f eventkit.EventListOptionsFieldsForTest) *eventkit.EventListOptions {
	return eventkit.NewEventListOptionsForTest(f)
}
