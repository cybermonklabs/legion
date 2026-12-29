package mailrules_test

import "fmt"

const lname = "?CDEFGHIJKLMNOPQ"

func told(gap int8) string { return []string{", no gap", ", and a gap"}[gap] }

func (s St) rest(still, who, off int) string {
	s.Rp, s.Q = Ent{}, [2]Req{}
	know, row, ahead, lc := s.P[0], s.Row.L, s.Pl > s.Last, s.Lc
	s.Lc = int8(bound.rec)
	for p := range s.P {
		q := &s.P[p]
		if q.N == 0 || who == 2 || who == 0 && p == 1 {
			if p == 1 {
				*q, s.Ot[1], s.Ow[1], s.Om[1] = Prog{}, 0, 0, 0
			}
			q.Up, q.C = 0, 0
		} else if q.Up == 0 {
			s.starts(p)
		}
	}
	const rounds = 76
	renewed, turn, made := 0, off, 0
	for round := range rounds {
		if round == bound.over {
			s.over(0)
			s.over(1)
		}
		before, w := s.Last, s.C.W
		s.mail()
		if s.NL > 14 {
			return "ROUND calls go round without end"
		}
		if s.C.W.K == 1 {
			made = round
		}
		switch {
		case s.owes():
			if f := s.duty(); f != "" {
				return string(f)
			}
		case w.K == 3 && w.Nt == 0:
			s.notes()
		case w.K != 0:
			send := s.sending()
			if !send.Send {
				break
			}
			if w.K == 3 && s.repair(nil, nil, s.mark(), false) {
				break
			}
			e := s.top()
			if e.S == s.C.W.A {
				if int(s.N) == len(s.Log) {
					copy(s.Log[:], s.Log[1:])
					s.N--
				}
				e = s.add(s.C.W.E)
				renewed = round
			}
			s.answer(e)
			if _, f := s.settles(w); f != "" {
				return string(f)
			}
		case round%2 == 0 && who != 2:
			p := 0
			if who == 1 {
				p = turn % 2
				turn++
			}
			q := &s.P[p]
			if q.Up == 0 || q.C == 0 && !s.beats(p) || s.signs(p) {
				break
			}
			r := s.req(p)
			s.sent(p, r)
			_, a, lacks, f := s.calls(r, int8(p+1))
			if a >= changed && f == "" {
				f = s.hears(p, a, lacks)
			}
			if f != "" {
				return string(f)
			}
		case round%16 == 15 && s.C.E.I != 0 && s.C.E.K != 1:
			if did, _, f := s.reconcile(Req{}); f != "" {
				return string(f)
			} else if !did {
				s.renews()
			}
		case s.closes():
		default:
			if _, _, f := s.reconcile(Req{}); f != "" {
				return string(f)
			}
		}
		if still != 2 {
			to := s.Last
			if still == 1 {
				to = before
			}
			for s.Pl < to {
				s.reads()
			}
		}
	}
	return s.judge(still, who, know, row, ahead, renewed > rounds-24, made > rounds-16, s.Ll > 0 && lc > 0)
}

func (s *St) judge(still, who int, know Prog, row int8, ahead, renewed, made, both bool) string {
	t, c, p := s.top(), s.C, s.P[0]
	if !s.counts() && still == 2 {
		return ""
	}
	exact := p.L != c.E.L && p.G == s.C.G && p.N == c.E.num()
	silent := still != 2 && s.Gap == 0
	differ := !s.from(c.E.L, know.L) && (s.Top[c.E.L]^s.Top[know.L])&^(R|X) != 0
	there := p.Up != 0
	switch {
	case made:
		return "ROUND a program still writes at the end"
	case !s.counts() || c.W.K != 0 && !renewed:
		return "STUCK the list hangs"
	case c.E.I != 0 && c.W.K == 0 && (c.E.K != 1 || there) && (t.S != c.E.S || t.I != c.E.I || !s.same()):
		return "STUCK log and copy differ"
	case c.E.I != 0 && c.E.K != 1 && !renewed:
		return "STUCK the list is not renewed any more"
	case !there && c.E.K == 1 && s.Row.S > c.E.S && s.Gap != 0:
		return "LIMIT (a) nobody asks, an own end counts, and fan-out goes on by the lost list"
	case still != 2 && c.W.K == 0 && c.E.I != 0 && (s.Row.S != c.E.S || s.Row.I != c.E.I):
		return "STUCK fan-out has another list"
	case there && (c.E.none() || c.E.K >= 2):
		return "NOLIST a program runs, and no list of the session is in force"
	case there && p.C != 0:
		return "HANGS the program's call is never answered"
	case there && bound.forever && (p.Wide != 0) != (s.Top[c.E.L]&R != 0):
		return "LIMIT (c) two sign-ins that differ for good, the list has the rights of the other one"
	case there && p.Wide != 0 && s.Top[c.E.L]&R == 0 && exact:
		return "LIMIT (b) another list at exactly the lost number, with older rights"
	case there && p.Wide != 0 && s.Top[c.E.L]&R == 0:
		return "RIGHTS the list in force lacks the program's new rights"
	case there && s.Top[c.E.L]&Z == 0:
		return "EMPTY the list in force lacks a topic that nobody has ended"
	case there && s.all() && p.G != s.G:
		return "STUCK the mark stays although a program is there"
	case silent && s.G == 1 && c.Tg == 0:
		return "UNTOLD the log has a new identity, and nobody is told"
	case silent && c.Tg == 0 && row != 0 && !s.from(c.E.L, row) && s.En == 0:
		return "SILENT fan-out had " + lname[row:row+1] + ", in force is " + lname[c.E.L:c.E.L+1]
	case there && p.L != c.E.L && !exact:
		return "DEAF the program knows " + lname[p.L:p.L+1] + ", in force is " + lname[c.E.L:c.E.L+1]
	case !there && silent && s.Ot[0] != 0 && p.N != c.E.num() && s.Ot[0]&^(s.Top[p.L]^s.Top[c.E.L]) == 0:
		return "LIMIT (a) the program is stopped and hears the difference at its next start"
	case !there && silent && s.Ot[0] == R && p.N != c.E.num() && s.between(p):
		return "LIMIT (a) the program is stopped and hears of the stretch at its next start"
	case !both && silent && s.Ot[0] != 0 && ahead:
		return "LIMIT fan-out's place is above the end of the log, and its own sign tells the loss"
	case bound.forever && silent && s.Ot[0] == R:
		return "LIMIT (c) two sign-ins that differ for good, the list has the rights of the other one"
	case !both && silent && s.Ot[0] != 0:
		return "UNTOLD mail is missing, one store at most has lost something, and nobody is told"
	case !both && s.Rs == 0 && differ && s.En == 0:
		return "LESS a change is gone, and one store at most has lost something"
	case !there && silent && (s.Ot[0] != 0 || differ && s.En == 0):
		return "LIMIT (a) nobody asks"
	case !there:
		return ""
	case exact && (s.Top[p.L]^s.Top[c.E.L])&^R != 0:
		return "LIMIT (b) another list at exactly the lost number" + told(s.Gap)
	case silent && s.Ot[0] != 0 && exact:
		return "LIMIT (b) another list at exactly the lost number, the same topics, mail is missing"
	case silent && s.Ot[0] == R:
		return "LIMIT (b) a sign-in with wider rights was lost, and another one has followed"
	case silent && s.Ot[0] != 0 && s.from(c.E.L, s.Ow[0]):
		return "LIMIT (b) the lost list is in force again, the mail in between is missing" + []string{"", " (the records lost the note)"}[s.Ev]
	case silent && s.Ot[0]&^R == U && s.Top[c.E.L]&U != 0 && s.UT[c.E.L] != s.UT[s.Ow[0]]:
		return "LIMIT (b) the other program has followed the same topic itself, the mail in between is missing"
	case silent && s.Ot[0]&^R == U && s.Top[c.E.L]&U == 0 && p.L == c.E.L:
		return "LIMIT (b) the program has ended the topic itself since, the mail before its end is missing"
	case silent && s.Ot[0]&^R == U && s.Top[c.E.L]&U != 0:
		return "LIMIT (b) the program's own second call has followed the same topic again, the mail in between is missing"
	case silent && s.Ot[0] != 0 && s.Ot[0]&^(s.Top[c.E.L]|R) == 0 && s.shared(s.Ow[0], c.E.L, s.Ot[0]&^R):
		return "LIMIT (b) an older one of the lost lists has been finished again, the mail in between is missing"
	case silent && s.Ot[0]&^(s.Top[c.E.L]|R) == 0 && s.Ot[0]&^(U|X|Z|R) != 0 && s.En == 0:
		return "LIMIT (b) the program's own second call has followed the same topic again, the mail in between is missing"
	case silent && s.En > 0 && !s.from(c.E.L, s.Ow[0]) && s.Ot[0]&^(s.Top[c.E.L]|R) == 0:
		return "LIMIT (b) the resume after an own end was lost, and the other program has resumed with the same topics"
	case silent && s.Ot[0] != 0:
		return fmt.Sprintf("ELSE mail (topics %b) is missing, and nobody is told", s.Ot[0])
	case differ:
		return "LIMIT told: the program hears the difference" + told(s.Gap)
	}
	return ""
}
