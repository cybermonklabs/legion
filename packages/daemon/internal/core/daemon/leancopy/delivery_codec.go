package leancopy

import (
	"github.com/sjawhar/legion/daemon/internal/core/daemon"
	"github.com/sjawhar/legion/daemon/internal/core/delivery"
	deliverycopy "github.com/sjawhar/legion/daemon/internal/core/delivery/leancopy"
	"github.com/sjawhar/legion/daemon/internal/core/leancodec"
)

// The type numbers of the routed step's round trip (Cores/Daemon/DeliveryLink.lean).
const (
	KindDeliveryLimits uint32 = iota
	KindTelling
	KindDeliveryState
	KindDeliveryEvent
	KindDeliveryEffect
)

// A field of the delivery core's types is written, read and marked by deliverycopy's reflection, and
// one of the table's types by this package's own functions, as Cores/Daemon/DeliveryWire.lean reuses
// both cores' instances.

// EncodeDeliveryRun is the state the copy loads: the limits of both cores, then the routed state.
func EncodeDeliveryRun(l daemon.DeliveryLimits, s daemon.DeliveryState) []byte {
	var w leancodec.Writer
	PutDeliveryLimits(&w, l)
	PutDeliveryState(&w, s)
	return w.Bytes()
}

func EncodeDeliveryEvent(e daemon.DeliveryEvent) []byte {
	var w leancodec.Writer
	PutDeliveryEvent(&w, e)
	return w.Bytes()
}

// EncodeDeliveryStep is what the copy's step answers: the next routed state, then the effects.
func EncodeDeliveryStep(s daemon.DeliveryState, effects []daemon.DeliveryEffect) []byte {
	var w leancodec.Writer
	PutDeliveryState(&w, s)
	leancodec.List(&w, effects, PutDeliveryEffect)
	return w.Bytes()
}

func DecodeDeliveryStep(b []byte) (daemon.DeliveryState, []daemon.DeliveryEffect, error) {
	r := leancodec.NewReader(b)
	s := GetDeliveryState(r)
	effects := leancodec.ReadList(r, GetDeliveryEffect)
	return s, effects, r.Done()
}

func PutDeliveryLimits(w *leancodec.Writer, l daemon.DeliveryLimits) {
	deliverycopy.Put(w, l.Delivery)
	PutLimits(w, l.Table)
}

func GetDeliveryLimits(r *leancodec.Reader) daemon.DeliveryLimits {
	return daemon.DeliveryLimits{Delivery: deliverycopy.Get[delivery.Limits](r), Table: GetLimits(r)}
}

func MarkDeliveryLimits(p int64, l daemon.DeliveryLimits) daemon.DeliveryLimits {
	return daemon.DeliveryLimits{Delivery: deliverycopy.Mark(p+1, l.Delivery).(delivery.Limits), Table: MarkLimits(p+2, l.Table)}
}

func PutTelling(w *leancodec.Writer, t daemon.Telling) {
	w.String(t.Notice)
	PutID(w, t.Ref)
}

func GetTelling(r *leancodec.Reader) daemon.Telling {
	return daemon.Telling{Notice: r.String(), Ref: GetID(r)}
}

func MarkTelling(p int64, t daemon.Telling) daemon.Telling {
	return daemon.Telling{Notice: leancodec.MarkString(p+1, t.Notice), Ref: MarkID(p+2, t.Ref)}
}

func PutDeliveryState(w *leancodec.Writer, s daemon.DeliveryState) {
	deliverycopy.Put(w, s.Delivery)
	PutTable(w, s.Table)
	leancodec.List(w, s.Tellings, PutTelling)
}

func GetDeliveryState(r *leancodec.Reader) daemon.DeliveryState {
	return daemon.DeliveryState{Delivery: deliverycopy.Get[delivery.State](r), Table: GetTable(r),
		Tellings: leancodec.ReadList(r, GetTelling)}
}

func MarkDeliveryState(p int64, s daemon.DeliveryState) daemon.DeliveryState {
	return daemon.DeliveryState{Delivery: deliverycopy.Mark(p+1, s.Delivery).(delivery.State), Table: MarkTable(p+2, s.Table),
		Tellings: leancodec.MarkList(p+3, s.Tellings, MarkTelling)}
}

func PutDeliveryEvent(w *leancodec.Writer, e daemon.DeliveryEvent) {
	w.String(string(e.Kind))
	deliverycopy.Put(w, e.Delivery)
	PutTableEvent(w, e.Point)
}

func GetDeliveryEvent(r *leancodec.Reader) daemon.DeliveryEvent {
	return daemon.DeliveryEvent{Kind: daemon.DeliveryEventKind(r.String()), Delivery: deliverycopy.Get[delivery.Event](r),
		Point: GetTableEvent(r)}
}

func MarkDeliveryEvent(p int64, e daemon.DeliveryEvent) daemon.DeliveryEvent {
	return daemon.DeliveryEvent{Kind: daemon.DeliveryEventKind(leancodec.MarkString(p+1, string(e.Kind))),
		Delivery: deliverycopy.Mark(p+2, e.Delivery).(delivery.Event), Point: MarkTableEvent(p+3, e.Point)}
}

func PutDeliveryEffect(w *leancodec.Writer, e daemon.DeliveryEffect) {
	w.String(e.Core)
	deliverycopy.Put(w, e.Delivery)
	PutTableEffect(w, e.Table)
}

func GetDeliveryEffect(r *leancodec.Reader) daemon.DeliveryEffect {
	return daemon.DeliveryEffect{Core: r.String(), Delivery: deliverycopy.Get[delivery.Effect](r), Table: GetTableEffect(r)}
}

func MarkDeliveryEffect(p int64, e daemon.DeliveryEffect) daemon.DeliveryEffect {
	return daemon.DeliveryEffect{Core: leancodec.MarkString(p+1, e.Core), Delivery: deliverycopy.Mark(p+2, e.Delivery).(delivery.Effect),
		Table: MarkTableEffect(p+3, e.Table)}
}
