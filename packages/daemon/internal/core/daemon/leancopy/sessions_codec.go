package leancopy

import (
	"github.com/sjawhar/legion/daemon/internal/core/daemon"
	"github.com/sjawhar/legion/daemon/internal/core/delivery"
	deliverycopy "github.com/sjawhar/legion/daemon/internal/core/delivery/leancopy"
	"github.com/sjawhar/legion/daemon/internal/core/leancodec"
	sessionscopy "github.com/sjawhar/legion/daemon/internal/core/sessions/leancopy"
)

// The type numbers of the composed step's round trip (Cores/Daemon/SessionsLink.lean).
const (
	KindSessionsLimits uint32 = iota
	KindSessionsState
	KindSessionsEvent
	KindSessionsEffect
)

// A field of the sessions core's types is written, read and marked by sessionscopy's functions, one
// of the delivery core's by deliverycopy's reflection, and one of the delivery core's place by this
// package's own, as Cores/Daemon/SessionsWire.lean reuses each instance.

// EncodeSessionsRun is the state the copy loads: the limits, then the composed state.
func EncodeSessionsRun(l daemon.SessionsLimits, s daemon.SessionsState) []byte {
	var w leancodec.Writer
	PutSessionsLimits(&w, l)
	PutSessionsState(&w, s)
	return w.Bytes()
}

func EncodeSessionsEvent(e daemon.SessionsEvent) []byte {
	var w leancodec.Writer
	PutSessionsEvent(&w, e)
	return w.Bytes()
}

// EncodeSessionsStep is what the copy's step answers: the next composed state, then the effects.
func EncodeSessionsStep(s daemon.SessionsState, effects []daemon.SessionsEffect) []byte {
	var w leancodec.Writer
	PutSessionsState(&w, s)
	leancodec.List(&w, effects, PutSessionsEffect)
	return w.Bytes()
}

func DecodeSessionsStep(b []byte) (daemon.SessionsState, []daemon.SessionsEffect, error) {
	r := leancodec.NewReader(b)
	s := GetSessionsState(r)
	effects := leancodec.ReadList(r, GetSessionsEffect)
	return s, effects, r.Done()
}

func PutSessionsLimits(w *leancodec.Writer, l daemon.SessionsLimits) {
	sessionscopy.PutLimits(w, l.Sessions)
	PutDeliveryLimits(w, l.Delivery)
	w.Int64(l.Requests)
}

func GetSessionsLimits(r *leancodec.Reader) daemon.SessionsLimits {
	return daemon.SessionsLimits{Sessions: sessionscopy.GetLimits(r), Delivery: GetDeliveryLimits(r), Requests: r.Int64()}
}

func MarkSessionsLimits(p int64, l daemon.SessionsLimits) daemon.SessionsLimits {
	return daemon.SessionsLimits{Sessions: sessionscopy.MarkLimits(p+1, l.Sessions), Delivery: MarkDeliveryLimits(p+2, l.Delivery),
		Requests: leancodec.MarkInt64(p+3, l.Requests)}
}

func PutSessionsState(w *leancodec.Writer, s daemon.SessionsState) {
	sessionscopy.PutState(w, s.Sessions)
	PutDeliveryState(w, s.Delivery)
}

func GetSessionsState(r *leancodec.Reader) daemon.SessionsState {
	return daemon.SessionsState{Sessions: sessionscopy.GetState(r), Delivery: GetDeliveryState(r)}
}

func MarkSessionsState(p int64, s daemon.SessionsState) daemon.SessionsState {
	return daemon.SessionsState{Sessions: sessionscopy.MarkState(p+1, s.Sessions), Delivery: MarkDeliveryState(p+2, s.Delivery)}
}

func PutSessionsEvent(w *leancodec.Writer, e daemon.SessionsEvent) {
	w.String(string(e.Kind))
	sessionscopy.PutEvent(w, e.Sessions)
	deliverycopy.Put(w, e.Delivery)
	PutTableEvent(w, e.Point)
}

func GetSessionsEvent(r *leancodec.Reader) daemon.SessionsEvent {
	return daemon.SessionsEvent{Kind: daemon.SessionsEventKind(r.String()), Sessions: sessionscopy.GetEvent(r),
		Delivery: deliverycopy.Get[delivery.Event](r), Point: GetTableEvent(r)}
}

func MarkSessionsEvent(p int64, e daemon.SessionsEvent) daemon.SessionsEvent {
	return daemon.SessionsEvent{Kind: daemon.SessionsEventKind(leancodec.MarkString(p+1, string(e.Kind))),
		Sessions: sessionscopy.MarkEvent(p+2, e.Sessions), Delivery: deliverycopy.Mark(p+3, e.Delivery).(delivery.Event),
		Point: MarkTableEvent(p+4, e.Point)}
}

func PutSessionsEffect(w *leancodec.Writer, e daemon.SessionsEffect) {
	w.String(e.Core)
	sessionscopy.PutEffect(w, e.Sessions)
	deliverycopy.Put(w, e.Delivery)
	PutTableEffect(w, e.Table)
	w.Int64(e.Overflow)
}

func GetSessionsEffect(r *leancodec.Reader) daemon.SessionsEffect {
	return daemon.SessionsEffect{Core: r.String(), Sessions: sessionscopy.GetEffect(r),
		Delivery: deliverycopy.Get[delivery.Effect](r), Table: GetTableEffect(r), Overflow: r.Int64()}
}

func MarkSessionsEffect(p int64, e daemon.SessionsEffect) daemon.SessionsEffect {
	return daemon.SessionsEffect{Core: leancodec.MarkString(p+1, e.Core), Sessions: sessionscopy.MarkEffect(p+2, e.Sessions),
		Delivery: deliverycopy.Mark(p+3, e.Delivery).(delivery.Effect), Table: MarkTableEffect(p+4, e.Table),
		Overflow: leancodec.MarkInt64(p+5, e.Overflow)}
}
