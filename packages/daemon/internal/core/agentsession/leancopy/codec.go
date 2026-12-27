package leancopy

import (
	"github.com/sjawhar/legion/daemon/internal/core/agentsession"
	"github.com/sjawhar/legion/daemon/internal/core/agentsession/leancopy/leancodec"
)

const (
	KindState uint32 = iota
	KindCall
	KindToolCall
	KindEvent
	KindEffect
	KindAccept
	KindAdmit
)



func EncodeEvent(e agentsession.Event) []byte {
	var w leancodec.Writer
	PutEvent(&w, e)
	return w.Bytes()
}

func EncodeStep(s agentsession.State, effects []agentsession.Effect) []byte {
	var w leancodec.Writer
	PutState(&w, s)
	leancodec.List(&w, effects, PutEffect)
	return w.Bytes()
}

func DecodeStep(b []byte) (agentsession.State, []agentsession.Effect, error) {
	r := leancodec.NewReader(b)
	s := GetState(r)
	effects := leancodec.ReadList(r, GetEffect)
	return s, effects, r.Done()
}




type AcceptCase struct {
	Head agentsession.Head
	W    agentsession.Write
	Now  int64
}

func PutAcceptCase(w *leancodec.Writer, c AcceptCase) {
	w.Int64(c.Head.Epoch)
	w.Int64(c.Head.ExpiresAt)
	w.Int64(c.W.Epoch)
	w.Int64(c.Now)
}

func PutEntry(w *leancodec.Writer, e agentsession.Entry) {
	w.Int64(e.Seq)
	w.Bool(e.Dup)
}

func GetAck(r *leancodec.Reader) agentsession.Ack {
	return agentsession.Ack{Seq: r.Int64(), Dup: r.Bool()}
}
