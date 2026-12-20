package leancodec

import "github.com/sjawhar/legion/daemon/internal/core"

func PutOpen(w *Writer, o core.Open) {
	w.String(o.Kind)
	w.String(o.Subject)
	w.Int64(o.Episode)
	w.String(o.Owner)
	w.String(string(o.WorkLimit))
	w.Int64(int64(o.Until))
}

func GetOpen(r *Reader) core.Open {
	return core.Open{Kind: r.String(), Subject: r.String(), Episode: r.Int64(), Owner: r.String(),
		WorkLimit: core.Bound(r.String()), Until: core.Time(r.Int64())}
}

func PutClose(w *Writer, c core.Close) {
	w.String(c.Kind)
	w.String(c.Subject)
	w.Int64(c.Episode)
	w.String(string(c.Outcome))
}

func GetClose(r *Reader) core.Close {
	return core.Close{Kind: r.String(), Subject: r.String(), Episode: r.Int64(), Outcome: core.Outcome(r.String())}
}

func PutMoot(w *Writer, m core.Moot) {
	w.String(m.Kind)
	w.String(m.Subject)
	w.Int64(m.Episode)
	w.String(string(m.By))
}

func GetMoot(r *Reader) core.Moot {
	return core.Moot{Kind: r.String(), Subject: r.String(), Episode: r.Int64(), By: core.Withdrawal(r.String())}
}

func MarkOpen(p int64, o core.Open) core.Open {
	return core.Open{Kind: MarkString(p+1, o.Kind), Subject: MarkString(p+2, o.Subject), Episode: MarkInt64(p+3, o.Episode),
		Owner: MarkString(p+4, o.Owner), WorkLimit: core.Bound(MarkString(p+5, string(o.WorkLimit))),
		Until: core.Time(MarkInt64(p+6, int64(o.Until)))}
}

func MarkClose(p int64, c core.Close) core.Close {
	return core.Close{Kind: MarkString(p+1, c.Kind), Subject: MarkString(p+2, c.Subject), Episode: MarkInt64(p+3, c.Episode),
		Outcome: core.Outcome(MarkString(p+4, string(c.Outcome)))}
}

func MarkMoot(p int64, m core.Moot) core.Moot {
	return core.Moot{Kind: MarkString(p+1, m.Kind), Subject: MarkString(p+2, m.Subject), Episode: MarkInt64(p+3, m.Episode),
		By: core.Withdrawal(MarkString(p+4, string(m.By)))}
}
