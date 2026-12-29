package mailrules_test

import rules "github.com/sjawhar/envoy/internal/catchup/mailrules"

func (q *Prog) fresh() { q.Fs, q.Wt = 1, 0 }

func (q *Prog) narrows() {
	q.Wide = 0
	if q.Up == 0 {
		return
	}
	q.Rg = 1
	if q.C == 0 {
		q.C = 2
	}
	q.fresh()
}

func (s *St) sign(q *Prog) {
	old := q.Wide
	if q.Nv == 0 {
		q.Wide = s.Tr
	}
	if q.Wide != old {
		q.Rg = 1
	}
}

func (s *St) starts(p int) {
	q := &s.P[p]
	q.Up, q.C, q.Si = 1, 1, 0
	s.sign(q)
	q.fresh()
}

func (s *St) other(q *Prog) bool { return (s.Top[q.L]&R != 0) != (q.Wide != 0) }

func (s *St) signs(p int) bool {
	q := &s.P[p]
	if q.C == 0 || q.C == 4 || q.Fs != 0 || q.N == 0 || !s.other(q) {
		return false
	}
	s.sign(q)
	q.Fs = 1
	return true
}

func (s *St) over(p int) {
	q := &s.P[p]
	if q.Wt == 0 {
		return
	}
	q.Wt, q.Br = 0, 0
	if q.Up != 0 && q.C == 0 && s.other(q) {
		q.C = 2
	}
}

func (s *St) req(p int) Req {
	q := s.P[p]
	r := Req{N: q.N, G: q.G, L: q.L, D: q.D, J: q.J, Pr: int8(p + 1), V: q.Wide}
	switch q.C {
	case 1:
		r.Start, r.Ad, r.Rm = 1, q.Ad, q.Rm
	case 2:
		r.Ad, r.Rm = q.Ad, q.Rm
	case 3:
		r.Start, r.Whole = 1, 1
	case 4:
		r.End = 1
	}
	if q.Fs != 0 {
		r.Ad, r.Rm = 0, 0
	}
	return r
}

func (s *St) sent(p int, r Req) { s.P[p].Sa, s.P[p].Sm = r.Ad, r.Rm }

func (s *St) told(p int, topics int16) {
	if s.Ot[p] &^= topics; s.Ot[p] == 0 {
		s.Ow[p], s.Om[p] = 0, 0
	}
}

func (s *St) takes(p int, own int16) (f fault) {
	e, q := s.C.E, &s.P[p]
	if e.none() {
		f = "TAKEN an end is taken for a list"
	}
	differ := (s.Top[q.L] ^ s.Top[e.L]) &^ own &^ R
	if s.Cl != 0 {
		differ |= X
	}
	s.told(p, differ)
	q.N, q.G, q.L, q.D, q.J = e.num(), s.C.G, e.L, e.D, e.write()
	return f
}

func (s *St) hears(p int, a int, lacks bool) (f fault) {
	q, e := &s.P[p], s.C.E
	switch {
	case a == changed && s.Ns != 0:
		return "UNDONE a program hears changed after both stores came back, and no program has stored a list since"
	case a == changed && q.G == s.C.G && q.N > e.num() && !(s.marked() && s.C.WAb >= q.N):
		return "UNHEARD a number above the newest one is answered with changed, and no gap is noted"
	case (a == changed || a == stored) && s.Ll == 0 && s.same() && e.num() > s.Last:
		return "NUMBER the service names a number that this log has not reached"
	}
	if lacks || q.Op != 0 && (a == stored || a == changed) {
		s.told(p, R)
	}
	if a == stored || a == changed {
		q.Op = 0
	} else if lacks {
		q.Op = 1
	}
	was, sent, mine := q.C, *q, q.Ad|q.Rm
	pair := int8(1) << q.Wide
	q.Fs = 0
	switch a {
	case stored:
		f = s.takes(p, mine)
		q.Ad &^= q.Sa
		q.Rm &^= q.Sm
		q.Over, q.Si, q.C, q.Wt = 0, 1, 0, 0
		if !s.other(q) {
			q.Rg = 0
		}
		if q.Ad|q.Rm != 0 || q.Rg != 0 {
			q.C = 2
		}
	case changed:
		add := int16(0)
		if was == 3 && (sent.N == 0 || sent.G != s.C.G) {
			add = s.Top[sent.L] &^ s.Top[e.L] &^ (R | X)
		}
		f = s.takes(p, mine|add)
		q.Ad |= add
		q.C, q.Wt = 0, 0
		switch {
		case q.Ad|q.Rm != 0 || q.Rg != 0 || q.Si == 0:
			if q.C = 2; q.Si == 0 {
				q.C = 1
			}
			if s.other(q) {
				q.Br |= pair
			}
		case !s.other(q):
		case q.Br&pair == 0:
			q.C = 2
			q.Br |= pair
		default:
			q.Wt = 1
		}
	case noList:
		q.C = 3
	case unavailable:
		q.C = 1
	case ended:
		q.C, q.Up, q.Si, q.Ad, q.Rm, q.Over, q.Wt = 0, 0, 0, 0, 0, 1, 0
	}
	q.Sa, q.Sm = 0, 0
	return f
}

func (s *St) beats(p int) bool {
	q, e := &s.P[p], s.C.E
	list := rules.List{Name: uint64(e.first()), Kind: modelKinds[e.K], OfList: uint64(e.O), WriteID: modelID(e.write()), OfWrite: modelID(e.write())}
	switch {
	case e.none(), int8(*rules.HeartbeatListSequence(&list, nil)) != q.N || s.C.G != q.G || rules.HeartbeatListWrite(&list) != modelID(q.J):
		q.C = 2
	case e.K >= 2:
		q.C = 1
	default:
		return false
	}
	return true
}

func (s *St) settles(w Wr) (bool, fault) {
	if w.Pr == 0 || s.C.W.K != 0 || s.C.E.I != w.E.I {
		return false, ""
	}
	if w.K == 6 {
		return true, s.hears(int(w.Pr-1), ended, false)
	}
	return true, s.hears(int(w.Pr-1), stored, false)
}

func (s *St) between(q Prog) bool {
	if s.Top[q.L]&R == 0 {
		return false
	}
	for _, e := range s.Log[:s.N] {
		if e.K != 1 && e.first() > q.N && e.first() < s.C.E.num() && s.Top[e.L]&R == 0 {
			return true
		}
	}
	return false
}
