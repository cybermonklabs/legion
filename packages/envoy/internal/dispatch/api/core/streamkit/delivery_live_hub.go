package streamkit

import (
	"time"

	"github.com/sjawhar/envoy/dispatchwire"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/apirefusal"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

type DeliveryLiveConn interface {
	Send(frame any) bool
}

type DeliverySubscription struct {
	Sub         string
	View        DeliveryLiveView
	Resume      *DeliveryLiveResume
	Visible     []string
	Caller      model.Actor
	ReaderEpoch <-chan struct{} `json:"-" dispatch:"private"`
}

type HubClock interface {
	Now() time.Time
	At(at time.Time, f func()) HubTimer
}

type HubTimer interface{ Stop() bool }

const SubViewerReads = 3

type DeliveryHubNote struct {
	What             string `json:"-" dispatch:"private"`
	View             string `json:"-" dispatch:"private"`
	Cause            string `json:"-" dispatch:"private"`
	Through          int64  `json:"-" dispatch:"private"`
	EventID          int64  `json:"-" dispatch:"private"`
	Channel, Payload string `json:"-" dispatch:"private"`
}

const (
	ViewQuiet         = 250 * time.Millisecond
	ViewMaxWait       = 2 * time.Second
	DeliveryLiveRetry = 5 * time.Second
	DeliveryLivePage  = 1000
	ViewReadsAtOnce   = 3

	DeliveryCauseSubscribe = "subscribe"
	DeliveryCauseChange    = "change"
)

const (
	DeliveryMarkEvent       = "event"
	DeliveryMarkLegionState = "legion_state"
	DeliveryMarkLegionRun   = "legion_run"
	DeliveryMarkConnected   = "connected"
	DeliveryMarkEventsReset = "events_reset"
	DeliveryMarkRetry       = "retry"
)

func LiveRefusal(sub string, code apicode.Code, message string) dispatchwire.LiveError {
	return apirefusal.LiveError(sub, code, message)
}

func EqualStringPointers(a, b *string) bool {
	return (a == nil) == (b == nil) && (a == nil || *a == *b)
}
