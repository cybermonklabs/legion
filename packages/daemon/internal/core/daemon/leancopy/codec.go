package leancopy

import (
	"github.com/sjawhar/legion/daemon/internal/core"
	"github.com/sjawhar/legion/daemon/internal/core/daemon"
	"github.com/sjawhar/legion/daemon/internal/core/leancodec"
)

// The type numbers of the copy's round trip (Cores/Daemon/TableLink.lean).
const (
	KindLimits uint32 = iota
	KindID
	KindEntry
	KindTable
	KindTableEvent
	KindTableEffect
	KindHighest
)

// EncodeRun is the state the copy loads: the limits, then the table.
func EncodeRun(l daemon.Limits, t daemon.Table) []byte {
	var w leancodec.Writer
	PutLimits(&w, l)
	PutTable(&w, t)
	return w.Bytes()
}

func EncodeEvent(e daemon.TableEvent) []byte {
	var w leancodec.Writer
	PutTableEvent(&w, e)
	return w.Bytes()
}

// EncodeStep is what the copy's step answers: the next table, then the effects.
func EncodeStep(t daemon.Table, effects []daemon.TableEffect) []byte {
	var w leancodec.Writer
	PutTable(&w, t)
	leancodec.List(&w, effects, PutTableEffect)
	return w.Bytes()
}

func DecodeStep(b []byte) (daemon.Table, []daemon.TableEffect, error) {
	r := leancodec.NewReader(b)
	t := GetTable(r)
	effects := leancodec.ReadList(r, GetTableEffect)
	return t, effects, r.Done()
}

func PutLimits(w *leancodec.Writer, l daemon.Limits) {
	w.Int64(int64(l.Runner))
	w.Int64(int64(l.Turn))
	w.Int64(int64(l.Start))
	w.Int64(int64(l.WorkStart))
	w.Int64(int64(l.WorkDeliver))
	// S3's workReviewWait (INFRA-6532): the Lean Limits carries R7's review-round row first; the Go table gains it in
	// LEGION's lane, model first (s3-for-go.md). Until then the codec writes a zero and reads it past.
	w.Int64(0)
}

func GetLimits(r *leancodec.Reader) daemon.Limits {
	l := daemon.Limits{Runner: core.Time(r.Int64()), Turn: core.Time(r.Int64()), Start: core.Time(r.Int64()),
		WorkStart: core.Time(r.Int64()), WorkDeliver: core.Time(r.Int64())}
	r.Int64() // S3's workReviewWait
	return l
}

func MarkLimits(p int64, l daemon.Limits) daemon.Limits {
	return daemon.Limits{
		Runner: markTime(p+1, l.Runner), Turn: markTime(p+2, l.Turn), Start: markTime(p+3, l.Start),
		WorkStart: markTime(p+4, l.WorkStart), WorkDeliver: markTime(p+5, l.WorkDeliver),
	}
}

func PutID(w *leancodec.Writer, id daemon.ID) {
	w.String(id.Kind)
	w.String(id.Subject)
	w.Int64(id.Episode)
}

func GetID(r *leancodec.Reader) daemon.ID {
	return daemon.ID{Kind: r.String(), Subject: r.String(), Episode: r.Int64()}
}

func MarkID(p int64, id daemon.ID) daemon.ID {
	return daemon.ID{Kind: leancodec.MarkString(p+1, id.Kind), Subject: leancodec.MarkString(p+2, id.Subject),
		Episode: leancodec.MarkInt64(p+3, id.Episode)}
}

func PutEntry(w *leancodec.Writer, e daemon.Entry) {
	PutID(w, e.ID)
	w.String(e.Owner)
	w.Int64(int64(e.Created))
	w.Int64(int64(e.WorkPoint))
	w.Int64(int64(e.ControllerPoint))
	w.Int64(int64(e.OutagePoint))
	w.Int64(int64(e.Deadline))
	w.Bool(e.WorkDue)
	w.Bool(e.OwnerTold)
	w.Bool(e.ControllerTold)
	w.Int64(e.Outage)
}

func GetEntry(r *leancodec.Reader) daemon.Entry {
	return daemon.Entry{
		ID: GetID(r), Owner: r.String(), Created: core.Time(r.Int64()), WorkPoint: core.Time(r.Int64()),
		ControllerPoint: core.Time(r.Int64()), OutagePoint: core.Time(r.Int64()), Deadline: core.Time(r.Int64()),
		WorkDue: r.Bool(), OwnerTold: r.Bool(), ControllerTold: r.Bool(), Outage: r.Int64(),
	}
}

func MarkEntry(p int64, e daemon.Entry) daemon.Entry {
	return daemon.Entry{
		ID: MarkID(p+1, e.ID), Owner: leancodec.MarkString(p+2, e.Owner), Created: markTime(p+3, e.Created),
		WorkPoint: markTime(p+4, e.WorkPoint), ControllerPoint: markTime(p+5, e.ControllerPoint),
		OutagePoint: markTime(p+6, e.OutagePoint), Deadline: markTime(p+7, e.Deadline),
		WorkDue: leancodec.MarkBool(p+8, e.WorkDue), OwnerTold: leancodec.MarkBool(p+9, e.OwnerTold),
		ControllerTold: leancodec.MarkBool(p+10, e.ControllerTold), Outage: leancodec.MarkInt64(p+11, e.Outage),
	}
}

func PutHighest(w *leancodec.Writer, h daemon.Highest) {
	w.String(h.Kind)
	w.String(h.Subject)
	w.Int64(h.Episode)
}

func GetHighest(r *leancodec.Reader) daemon.Highest {
	return daemon.Highest{Kind: r.String(), Subject: r.String(), Episode: r.Int64()}
}

func MarkHighest(p int64, h daemon.Highest) daemon.Highest {
	return daemon.Highest{Kind: leancodec.MarkString(p+1, h.Kind), Subject: leancodec.MarkString(p+2, h.Subject),
		Episode: leancodec.MarkInt64(p+3, h.Episode)}
}

func PutTable(w *leancodec.Writer, t daemon.Table) {
	leancodec.List(w, t.Entries, PutEntry)
	leancodec.List(w, t.Highest, PutHighest)
	w.Int64(t.Outage)
	w.Int64(t.LastOutage)
	w.Int64(int64(t.LastEffect))
}

func GetTable(r *leancodec.Reader) daemon.Table {
	return daemon.Table{Entries: leancodec.ReadList(r, GetEntry), Highest: leancodec.ReadList(r, GetHighest),
		Outage: r.Int64(), LastOutage: r.Int64(), LastEffect: core.EffectID(r.Int64())}
}

func MarkTable(p int64, t daemon.Table) daemon.Table {
	return daemon.Table{Entries: leancodec.MarkList(p+1, t.Entries, MarkEntry), Highest: leancodec.MarkList(p+2, t.Highest, MarkHighest),
		Outage: leancodec.MarkInt64(p+3, t.Outage), LastOutage: leancodec.MarkInt64(p+4, t.LastOutage),
		LastEffect: core.EffectID(leancodec.MarkInt64(p+5, int64(t.LastEffect)))}
}

func PutTableEvent(w *leancodec.Writer, e daemon.TableEvent) {
	w.String(string(e.Kind))
	w.Int64(int64(e.At))
	leancodec.PutOpen(w, e.Open)
	leancodec.PutClose(w, e.Close)
	leancodec.PutMoot(w, e.Moot)
	PutID(w, e.Ref)
	w.String(string(e.Point))
}

func GetTableEvent(r *leancodec.Reader) daemon.TableEvent {
	return daemon.TableEvent{Kind: daemon.TableEventKind(r.String()), At: core.Time(r.Int64()), Open: leancodec.GetOpen(r),
		Close: leancodec.GetClose(r), Moot: leancodec.GetMoot(r), Ref: GetID(r), Point: daemon.Point(r.String())}
}

func MarkTableEvent(p int64, e daemon.TableEvent) daemon.TableEvent {
	return daemon.TableEvent{
		Kind: daemon.TableEventKind(leancodec.MarkString(p+1, string(e.Kind))), At: markTime(p+2, e.At),
		Open: leancodec.MarkOpen(p+3, e.Open), Close: leancodec.MarkClose(p+4, e.Close), Moot: leancodec.MarkMoot(p+5, e.Moot),
		Ref: MarkID(p+6, e.Ref), Point: daemon.Point(leancodec.MarkString(p+7, string(e.Point))),
	}
}

func PutTableEffect(w *leancodec.Writer, e daemon.TableEffect) {
	w.Int64(int64(e.ID))
	w.String(string(e.Kind))
	PutID(w, e.Ref)
	w.String(string(e.Point))
	w.Int64(int64(e.At))
	w.String(e.To)
	w.Int64(e.Item)
}

func GetTableEffect(r *leancodec.Reader) daemon.TableEffect {
	return daemon.TableEffect{ID: core.EffectID(r.Int64()), Kind: daemon.TableEffectKind(r.String()), Ref: GetID(r),
		Point: daemon.Point(r.String()), At: core.Time(r.Int64()), To: r.String(), Item: r.Int64()}
}

func MarkTableEffect(p int64, e daemon.TableEffect) daemon.TableEffect {
	return daemon.TableEffect{
		ID: core.EffectID(leancodec.MarkInt64(p+1, int64(e.ID))), Kind: daemon.TableEffectKind(leancodec.MarkString(p+2, string(e.Kind))),
		Ref: MarkID(p+3, e.Ref), Point: daemon.Point(leancodec.MarkString(p+4, string(e.Point))), At: markTime(p+5, e.At),
		To: leancodec.MarkString(p+6, e.To), Item: leancodec.MarkInt64(p+7, e.Item),
	}
}

func markTime(place int64, t core.Time) core.Time {
	return core.Time(leancodec.MarkInt64(place, int64(t)))
}
