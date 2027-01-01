package mailrules_test

const (
	U = 1 << iota
	X
	Z
	R
	own0
)

const (
	again = iota
	changed
	noList
	stored
	ended
	unavailable
)

type fault string

type bounds struct {
	log, rec, deep, recdeep, restores, restorelog                               int
	mail, changes, ends, resumes, handovers, closes, renewals, late, unanswered int
	full, rights, taken, unseen, over, latesend                                 int
	stops, live, forever                                                        bool
	expire, outlived, lower                                                     bool
}

var bound bounds

// Ent keeps physical writing I separate from first writing J and a handover's list writing OJ.
type Ent struct{ S, F, I, J, OJ, C, L, B, K, O, D, V, CA, CR int8 }

// Wr is the entry E that is being written under log identity G, on condition A and above number Ab.
// K is 1 for a program's list, 2 for a renewal, 3 for a lost entry, 4 for a list without the closed
// topic, 5 for a handover and 6 for an own end. Nt says that the gap is noted, Pr whose call waits.
type Wr struct {
	E                       Ent
	K, G, A, Ab, Nt, Pr, Bn int8
	BaseLost, EndedMark     int8
	Tried                   int8
}

// Copy is the list in the records: the finished entry E under log identity G, the one before it, the
// highest running number LC that no entry shows, and the writing W. It counts under the records'
// identity R. Want is 1 for a mark with a lost number and 2 for one that asks every program; WAb and
// WG are that number and its log. Ga and Gb bound the gap when it was written, and Tg says that the
// new identity of the log was told before a further loss. Rl and Ra are the numbers that the session's
// record notes: the highest lost one of fan-out's row, and the highest one at which the list stood again.
type Copy struct {
	E, Prev      Ent
	G, PG, R, LC int8
	W            Wr
	Want         int8
	WAb, WG      int8
	Ga, Gb, Tg   int8
	Rl, Ra       int8
}

// Req is a call of program Pr: its base N under log identity G, its list L with list_id D, the
// topics that it adds and removes, and whether its rights V name project R.
type Req struct {
	N, G, L, D, J     int8
	LastWrite, Seen   int8
	Ad, Rm            int16
	Start, Whole, End int8
	Pr, V             int8
}

// Prog saves N, G and J with the host's list so equal-number replacements remain distinguishable.
// Seen is the own end that stood when its last no_list was made. No rule reads it.
type Prog struct {
	N, G, L, D, J int8
	LastWrite     int8
	Seen          int8
	Ad, Rm        int16
	Sa, Sm        int16
	Up, Si, C     int8
	Rg, Br, Nv    int8
	Fs, Wt        int8
	Wide, Over    int8
	AnswerGap     int8
	AddedAgain    int16
}

type Send struct {
	E Ent
	A int8
}

// St is one state: the log up to number Last under identity G, the records' copy C with its earlier
// forms H, fan-out's place Pl and row, late calls Q, and both programs. Top, Has, UT and By hold each
// list's topics, its ancestors, who changed U last, and who made it (3 is the service). Ot names the
// topics whose mail a program missed without a word, since list Ow and number Om. Ev says that the
// records lost the note of a gap, Ns that no program has stored a list since both stores came back,
// and Nx the highest number that was told as lost. The last line counts what was used up.
type St struct {
	Last, N, G, R, Th int8
	Log               [16]Ent
	C                 Copy
	H                 [8]Copy
	NH                int8
	Pl, RG, First     int8
	Back              int8
	Fl                Send
	Row, Rp           Ent
	Q                 [2]Req
	P                 [2]Prog
	Top               [16]int16
	Has               [16]uint16
	UT, By            [16]int8
	Writes            [16]int8
	NI, NL, NT        int8
	Cl, Tr            int8
	Gap, Ev, Gp       int8
	Ns, Nx            int8
	Ot                [2]int16
	Ow, Om            [2]int8
	Og, Ox, Oy, On    [2]int8
	Oq                [2]int16
	Ll, Lc, Rs, Ml    int8
	Ch, En, Re, Ho    int8
	Cs, Rn, Du, Lo    int8
	Fu, Ri, Ta, Un    int8
	Lf                int8
	Expired           int8
}

func firstState() St {
	e := Ent{S: 1, I: 1, C: 1, L: 1, D: 1}
	s := St{Last: 1, N: 1, Pl: 1, NI: 1, NL: 1, Row: e}
	s.Log[0], s.C.E = e, e
	s.Has[1], s.Top[1] = 2, X|Z
	s.Writes[1] = 1
	program := Prog{N: 1, L: 1, D: 1, J: 1, Up: 1, Si: 1}
	s.P = [2]Prog{program, program}
	if bound.forever {
		s.P[1].Nv = 1
	}
	return s
}

func (e Ent) first() int8 {
	if e.F != 0 {
		return e.F
	}
	return e.S
}

func (e Ent) num() int8 {
	if e.K >= 2 && e.O != 0 {
		return e.O
	}
	return e.first()
}

func (e Ent) write() int8 {
	if e.K >= 2 && e.OJ != 0 {
		return e.OJ
	}
	if e.J != 0 {
		return e.J
	}
	return e.I
}

func (e Ent) none() bool { return e.I == 0 || e.K == 1 || e.K == 3 }

func (s *St) both() bool   { return s.Ll > 0 && s.Lc > 0 }
func (s *St) counts() bool { return s.C.R == s.R }
func (s *St) same() bool   { return s.C.G == s.G }
func (s *St) idle() bool   { return s.counts() && s.C.W.K == 0 && (s.same() || s.C.E.I == 0) }
func (s *St) marked() bool { return s.C.Want != 0 && s.C.WAb != 0 && s.C.WG == s.G }
func (s *St) all() bool    { return s.C.Want == 2 || s.C.Want != 0 && !s.marked() }

func (s *St) top() Ent {
	if s.N == 0 {
		return Ent{}
	}
	return s.Log[s.N-1]
}

func (s *St) at(n int8) Ent {
	for _, e := range s.Log[:s.N] {
		if e.S == n {
			return e
		}
	}
	return Ent{}
}

func (s *St) add(e Ent) Ent {
	if int(s.N) == len(s.Log) {
		copy(s.Log[:], s.Log[1:])
		s.N--
	}
	s.Last++
	e.S = s.Last
	s.Log[s.N] = e
	s.N++
	if e.K == 0 && s.By[e.L] != 3 && e.F == 0 && e.I == s.C.W.E.I && s.C.W.K == 1 {
		s.Ns = 0
	}
	return e
}

func (s *St) store(e Ent) (Ent, fault) {
	e = s.add(e)
	if e.K < 2 && e.F != 0 && (e.J == 0 || e.J == e.I) || e.K == 1 && e.F|e.J != 0 || e.K >= 2 && e.J != 0 && e.J == e.OJ {
		return e, "NAMED an entry that is its own first writing carries the number or the id of a first writing"
	}
	return e, ""
}

func (e Ent) ownEnd() int8 {
	switch e.K {
	case 1:
		return e.I
	case 3:
		return e.OJ
	}
	return 0
}

func (s *St) cuts() {
	for s.N > 0 && s.Log[s.N-1].S > s.Last {
		s.N--
		s.Log[s.N] = Ent{}
	}
	for i := range s.Og {
		if s.Og[i] > s.Last {
			s.Og[i], s.Oq[i], s.Ox[i], s.Oy[i] = 0, 0, 0, 0
		}
	}
}

func (s *St) put(c Copy) {
	if int(s.Lc) < bound.rec {
		copy(s.H[1:], s.H[:len(s.H)-1])
		s.H[0] = s.C
		s.H[0].Gb = s.Gap
		s.NH = min(s.NH+1, int8(bound.recdeep))
		clear(s.H[s.NH:])
	}
	c.Ga, c.Gb = s.Gap, 0
	s.C, s.Rp = c, Ent{}
}

func (s *St) forgets() {
	open := func(c Copy) bool { return c.W.K == 3 && c.W.Nt != 0 }
	if s.G == 1 {
		s.C.Tg |= s.Gap
		for i := range s.H {
			s.H[i].Tg |= s.H[i].Ga
		}
	}
	for i := range s.Ot {
		if s.Gap != 0 || s.Om[i] > s.Last && s.Om[i] > s.Pl {
			s.Ot[i], s.Ow[i], s.Om[i], s.On[i] = 0, 0, 0, 0
		}
	}
	if !open(s.C) {
		s.Gap, s.C.Ga, s.Gp = 0, 0, 0
	}
	for i := range s.H {
		if !open(s.H[i]) {
			s.H[i].Ga, s.H[i].Gb = 0, 0
		}
	}
}

func (s *St) noteGap() {
	s.Gap, s.Gp = 1, 1
	s.Og, s.Oq, s.Ox, s.Oy = [2]int8{}, [2]int16{}, [2]int8{}, [2]int8{}
}

func (s *St) stands() bool {
	return s.counts() && s.C.E.I != 0 && s.C.W.K != 3 && s.same() && (s.Gp == 0 || !s.C.E.none())
}

func (s *St) miss(i int, topics int16) {
	if topics != 0 && s.Oq[i] == 0 {
		s.Og[i], s.Ox[i], s.Oy[i] = s.Last, s.P[i].N, s.P[i].L
	}
	s.Oq[i] |= topics
}

func (s *St) hear(i int, topics int16) {
	if s.Oq[i] &^= topics; s.Oq[i] == 0 {
		s.Og[i], s.Ox[i], s.Oy[i] = 0, 0, 0
	}
}

func (s *St) from(l, k int8) bool { return k == 0 || s.Has[l]&(1<<k) != 0 }

func (s *St) shared(a, b int8, m int16) bool {
	for l := int8(2); l <= s.NL; l++ {
		if s.from(a, l) && s.from(b, l) && m&^s.Top[l] == 0 {
			return true
		}
	}
	return false
}

func (s *St) list(parent int8, top int16, by int8) int8 {
	s.NL++
	l := s.NL
	s.Top[l], s.By[l], s.UT[l], s.Has[l] = top, by, s.UT[parent], s.Has[parent]|1<<l
	if by != 3 && (top^s.Top[parent])&U != 0 {
		s.UT[l] = by
	}
	return l
}

func (s *St) mail() {
	if s.Last++; s.stands() && s.C.E.K == 0 {
		s.Gp = 0
	}
	in := s.Row.L
	if t := s.top(); t.I != 0 && t.S > s.Pl {
		in = t.L
	}
	for i, p := range s.P {
		if p.N != 0 && p.G == s.G && p.Over == 0 && p.Wide != 0 && p.Rg == 0 && s.Top[p.L]&R != 0 && s.Top[in]&R == 0 && !(in > p.L && s.Top[in] == 0 && s.By[in] == 3) {
			if s.Ot[i] == 0 {
				s.Ow[i], s.Om[i], s.On[i] = p.L, s.Last, p.N
			}
			s.Ot[i] |= R
		}
		if p.N != 0 && p.Over == 0 && p.Wide != 0 && p.Rg == 0 && s.Top[p.L]&R != 0 && s.Top[in]&R == 0 && !(in > p.L && s.Top[in] == 0 && s.By[in] == 3) && s.stands() {
			s.miss(i, R)
		}
		if p.N != 0 && p.Over == 0 && p.AddedAgain != 0 && s.stands() {
			s.miss(i, p.AddedAgain&^s.Top[in])
			if topics := p.AddedAgain &^ s.Top[in]; topics != 0 {
				if s.Ot[i] == 0 {
					s.Ow[i], s.Om[i], s.On[i] = p.L, s.Last, p.N
				}
				s.Ot[i] |= topics
			}
		}
		if p.N != 0 && p.Over == 0 && !s.from(in, p.L) && !(in > p.L && s.Top[in] == 0 && s.By[in] == 3) && s.stands() {
			topics := s.Top[p.L] &^ s.Top[in] &^ R &^ (p.Ad &^ p.AddedAgain)
			if s.UT[in] == int8(i+1) {
				topics &^= U
			}
			if s.Cl != 0 {
				topics &^= X
			}
			s.miss(i, topics)
		}
		if p.N == 0 || p.G != s.G || p.Over != 0 || s.from(in, p.L) {
			continue
		}
		if in > p.L && s.Top[in] == 0 && s.By[in] == 3 {
			continue
		}
		topics := s.Top[p.L] &^ s.Top[in] &^ (p.Ad &^ p.AddedAgain)
		if s.UT[in] == int8(i+1) {
			topics &^= U
		}
		if topics != 0 {
			if s.Ot[i] == 0 {
				s.Ow[i], s.Om[i], s.On[i] = p.L, s.Last, p.N
			}
			s.Ot[i] |= topics
		}
	}
}
