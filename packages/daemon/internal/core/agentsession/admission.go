package agentsession

func Admit(e Entry) Ack {
	return Ack{Seq: e.Seq, Dup: e.Dup}
}

func Accept(h Head, w Write, now int64) bool {
	return w.Epoch == h.Epoch && now < h.ExpiresAt
}

type Head struct{ Epoch, ExpiresAt int64 }

type Write struct{ Epoch int64 }

type Entry struct {
	Seq int64
	Dup bool
}

type Ack struct {
	Seq int64
	Dup bool
}
