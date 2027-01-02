package mailrules_test

func (s *St) steps(yield func(modelAction, St, fault)) (cut bool) {
	s.losses(yield)
	if s.owes() {
		t := *s
		if f := t.duty(); t != *s || f != "" {
			yield(modelAction{kind: actionDuty}, t, f)
		}
	}
	if s.Pl < s.Last {
		t := *s
		t.reads()
		yield(modelAction{kind: actionFanout}, t, "")
	}
	if s.Cl == 0 && int(s.Cs) < bound.closes {
		t := *s
		t.Cl, t.Cs = 1, 1
		yield(modelAction{kind: actionCloseTopic}, t, "")
	}
	for p := range s.P {
		s.host(p, yield)
		s.call(p, yield)
	}
	for i, r := range s.Q {
		if r == (Req{}) || !s.idle() {
			continue
		}
		t := *s
		t.Q[i] = Req{}
		if i == 0 {
			t.Q[0], t.Q[1] = t.Q[1], Req{}
		}
		did, _, _, f := t.calls(r, 0)
		yield(modelAction{kind: actionLateCall, program: r.Pr - 1, number: r.N, call: did}, t, f)
	}
	if s.Fl != (Send{}) {
		t := *s
		t.Fl = Send{}
		var f fault
		if s.top().S == s.Fl.A {
			_, f = t.store(s.Fl.E)
		}
		yield(modelAction{kind: actionLateSend, number: s.Fl.A}, t, f)
	}
	if s.idle() {
		s.service(yield)
		return false
	}
	if s.owes() || s.C.W.K == 0 {
		return false
	}
	return s.writing(yield)
}

func (s *St) losses(yield func(modelAction, St, fault)) {
	if int(s.Ml) < bound.mail {
		t := *s
		t.mail()
		t.Ml++
		yield(modelAction{kind: actionMail}, t, "")
	}
	if bound.expire && s.Expired == 0 && s.Ll == int8(bound.log) && s.Lc == int8(bound.rec) && s.idle() && s.C.E.I != 0 && s.top().S == s.C.E.S && s.Row.S == s.C.E.S && s.C.E.S > 1 {
		t := *s
		t.Expired, t.First = 1, s.C.E.S
		n := 0
		for _, entry := range t.Log[:t.N] {
			if entry.S >= t.First {
				t.Log[n] = entry
				n++
			}
		}
		clear(t.Log[n:])
		t.N = int8(n)
		yield(modelAction{kind: actionExpire}, t, "")
	}
	if bound.outlived && s.Expired == 0 && s.idle() && s.C.E.I != 0 && s.top().S == s.C.E.S && s.Row.S == s.C.E.S && s.Last > s.C.E.S {
		t := *s
		t.Expired, t.First = 1, s.C.E.S+1
		clear(t.Log[:t.N])
		t.N = 0
		yield(modelAction{kind: actionOutlived}, t, "")
	}
	if int(s.Ll) < bound.log {
		for k := int8(1); int(k) <= bound.deep && s.Last-k >= 1; k++ {
			t := *s
			t.Last -= k
			t.Ll++
			t.Nx = 0
			t.forgets()
			t.cuts()
			yield(modelAction{kind: actionLogLoss, number: k}, t, "")
		}
	}
	if int(s.Lc) < bound.rec {
		for k := range s.NH {
			for g := s.H[k].Ga; g <= s.H[k].Gb; g++ {
				t := *s
				t.C = s.H[k]
				t.C.Gb = 0
				t.Lc++
				t.Nx, t.Gap = 0, g
				if g == 0 {
					t.Gp = 0
				}
				if s.Gap != 0 && g == 0 && s.Ot[0]|s.Ot[1] != 0 {
					t.Ev = 1
				}
				t.H, t.NH, t.Rp = [8]Copy{}, 0, Ent{}
				yield(modelAction{kind: actionRecordLoss, number: k + 1}, t, "")
			}
		}
	}
	if s.G != 0 || bound.restorelog == 0 && bound.restores == 0 {
		return
	}
	for l := int8(1); l <= s.Last; l++ {
		t := *s
		t.Last, t.G, t.Rs, t.Gap, t.Nx = l, 1, 1, 0, 0
		t.Th = l
		if bound.lower {
			t.Th--
		}
		t.Pl = min(t.Pl, l)
		t.cuts()
		t.Gp = 0
		if bound.restorelog != 0 {
			yield(modelAction{kind: actionLogRestore, number: l}, t, "")
		}
		if bound.restores != 0 {
			t.R, t.Back, t.Ns = 1, l, 1
			t.C = firstState().C
			t.H, t.NH, t.Rp = [8]Copy{}, 0, Ent{}
			yield(modelAction{kind: actionBothRestore, number: l}, t, "")
		}
	}
}

func (s *St) host(p int, yield func(modelAction, St, fault)) {
	q := s.P[p]
	if q.Up == 0 {
		if q.N != 0 && int(s.Re) < bound.resumes {
			t := *s
			t.Re++
			t.starts(p)
			yield(modelAction{kind: actionStart, program: int8(p), number: q.N}, t, "")
		}
		return
	}
	quiet := q.C == 0 || q.C == 2
	if int(s.Ch) < bound.changes && q.Ad|q.Rm == 0 && quiet {
		t := *s
		t.Ch++
		t.P[p].Ad, t.P[p].C = own0<<t.NT, 2
		t.NT++
		yield(modelAction{kind: actionFollowNew, program: int8(p)}, t, "")
		t = *s
		t.Ch++
		t.P[p].C = 2
		if s.Top[q.L]&U != 0 {
			t.P[p].Rm = U
			yield(modelAction{kind: actionEndU, program: int8(p)}, t, "")
		} else {
			t.P[p].Ad = U
			yield(modelAction{kind: actionFollowU, program: int8(p)}, t, "")
		}
	}
	if q.Wide == 0 && q.Nv == 0 && int(s.Ri) < bound.rights && quiet {
		t := *s
		t.Ri++
		t.P[p].C, t.P[p].Wide, t.P[p].Rg, t.Tr = 2, 1, 1, 1
		t.P[p].fresh()
		yield(modelAction{kind: actionRightsGrow, program: int8(p)}, t, "")
	}
	if p == 0 && s.Tr != 0 && int(s.Ta) < bound.taken {
		t := *s
		t.Ta++
		t.Tr = 0
		for i := range t.P {
			if t.P[i].Wide != 0 {
				t.P[i].narrows()
			}
		}
		yield(modelAction{kind: actionRightsTaken}, t, "")
	}
	if q.Wide != 0 && s.Tr != 0 && int(s.Un) < bound.unseen && q.C != 4 {
		t := *s
		t.Un++
		t.P[p].narrows()
		yield(modelAction{kind: actionRightsReturn, program: int8(p)}, t, "")
	}
	if q.C == 0 && int(s.En) < bound.ends {
		t := *s
		t.En++
		t.P[p].C, t.P[p].Over = 4, 1
		yield(modelAction{kind: actionEndSession, program: int8(p)}, t, "")
	}
	if bound.stops && int(s.Re) < bound.resumes {
		t := *s
		t.P[p].Up, t.P[p].C, t.P[p].Si, t.P[p].LastWrite, t.P[p].Seen = 0, 0, 0, 0, 0
		yield(modelAction{kind: actionStop, program: int8(p)}, t, "")
	}
	if q.C == 0 && s.idle() {
		t := *s
		if t.beats(p) {
			yield(modelAction{kind: actionHeartbeat, program: int8(p)}, t, "")
		}
	}
}

func (s *St) call(p int, yield func(modelAction, St, fault)) {
	q := s.P[p]
	if q.C == 0 || !s.idle() {
		return
	}
	if t := *s; t.signs(p) {
		yield(modelAction{kind: actionSign, program: int8(p)}, t, "")
		return
	}
	do := func(t St, waiting int8, how int8) {
		start := t
		r := t.req(p)
		t.sent(p, r)
		did, a, lacks, f := t.calls(r, waiting)
		if waiting != 0 && a >= changed && f == "" {
			f = t.hears(p, a, lacks)
		}
		if t != start || f != "" {
			yield(modelAction{kind: actionCall, program: int8(p), form: q.C, number: q.N, call: did, how: how}, t, f)
		}
	}
	do(*s, int8(p+1), 0)
	if int(s.Lo) < bound.unanswered {
		t := *s
		t.Lo++
		do(t, 0, 1)
	}
	if int(s.Du) < bound.late && s.Q[1] == (Req{}) {
		t := *s
		t.Du++
		if t.Q[0] == (Req{}) {
			t.Q[0] = s.req(p)
		} else {
			t.Q[1] = s.req(p)
		}
		do(t, int8(p+1), 2)
	}
}

func (s *St) service(yield func(modelAction, St, fault)) {
	t := *s
	moved, d, f := t.reconcile(Req{})
	if f == "" && !moved && d.Gap {
		later := t
		if _, next, _ := later.reconcile(Req{}); next.Gap {
			f = "AGAIN each reading tells one gap anew"
		}
	}
	if t != *s || f != "" {
		yield(modelAction{kind: actionRow}, t, f)
	}
	t = *s
	if t.closes() {
		yield(modelAction{kind: actionServiceList}, t, "")
	}
	if int(s.Rn) < bound.renewals && s.C.E.I != 0 && s.C.E.K != 1 {
		t = *s
		t.Rn++
		t.renews()
		yield(modelAction{kind: actionRenew}, t, "")
	}
	if int(s.Ho) < bound.handovers && s.C.E.I != 0 && s.C.E.K < 2 && (bound.live || s.P[0].Up|s.P[1].Up == 0) {
		t = *s
		t.Ho++
		t.replaced()
		yield(modelAction{kind: actionReplace}, t, "")
	}
}

func (s *St) writing(yield func(modelAction, St, fault)) (cut bool) {
	w := s.C.W
	if s.Rp.I != 0 {
		t := *s
		t.answer(s.Rp)
		unheard := t
		did, f := t.settles(w)
		yield(modelAction{kind: actionAnswer}, t, f)
		if did && int(s.Lo) < bound.unanswered {
			unheard.Lo++
			yield(modelAction{kind: actionLostAnswer}, unheard, "")
		}
		return false
	}
	send := s.sending()
	if send.NoteGap {
		t := *s
		t.notes()
		yield(modelAction{kind: actionNote}, t, "")
		return false
	}
	if int(s.Fu) < bound.full && w.K != 3 && w.Tried == 0 {
		t := *s
		t.Fu++
		c := t.C
		c.W = Wr{}
		t.put(c)
		yield(modelAction{kind: actionFull}, t, "")
	}
	if !send.Send {
		return false
	}
	t := *s
	if w.K == 3 && t.repair(nil, nil, t.mark(), false) {
		yield(modelAction{kind: actionTakeover}, t, "")
		return false
	}
	if int(s.Lf) < bound.latesend && s.Fl == (Send{}) {
		late := t
		late.Lf++
		late.Fl = Send{E: late.C.W.E, A: late.C.W.A}
		late.C.W.Tried = 1
		yield(modelAction{kind: actionSendDelayed, number: late.C.W.A}, late, "")
	}
	t.C.W.Tried = 1
	var f fault
	if t.top().S != t.C.W.A {
		t.Rp = t.top()
	} else if int(t.N) == len(t.Log) {
		return true
	} else {
		t.Rp, f = t.store(t.C.W.E)
	}
	yield(modelAction{kind: actionWrite, number: t.C.W.A, other: t.Rp.S}, t, f)
	return false
}

func (s *St) notes() {
	c := s.C
	c.W.Nt = 1
	s.noteGap()
	s.put(c)
}
