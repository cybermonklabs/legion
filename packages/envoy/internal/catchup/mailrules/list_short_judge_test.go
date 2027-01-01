package mailrules_test

import (
	"fmt"
	"strings"
	"testing"
)

const lname = "?CDEFGHIJKLMNOPQ"

func told(gap int8) string { return []string{", no gap", ", and a gap"}[gap] }

type shortEnding struct {
	result    string
	exception string
	rejected  bool
}

func (s St) rest(still, who, off int) shortEnding {
	s.Rp, s.Fl, s.Q = Ent{}, Send{}, [2]Req{}
	know, row, ahead, lc := s.P[0], s.Row.L, s.Pl > s.Last, s.Lc
	s.Lc = int8(bound.rec)
	for p := range s.P {
		q := &s.P[p]
		if q.N == 0 || who == 2 || who == 0 && p == 1 {
			if p == 1 {
				*q, s.Ot[1], s.Ow[1], s.Om[1], s.Og[1], s.Oq[1], s.On[1], s.Ox[1], s.Oy[1] = Prog{}, 0, 0, 0, 0, 0, 0, 0, 0
			}
			q.Up, q.C, q.LastWrite, q.Seen = 0, 0, 0, 0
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
			return shortEnding{result: "ROUND calls go round without end"}
		}
		if s.C.W.K == 1 {
			made = round
		}
		switch {
		case s.owes():
			if f := s.duty(); f != "" {
				return shortEnding{result: string(f)}
			}
		case w.K == 3 && w.Nt == 0:
			s.notes()
		case w.K != 0:
			if !s.sending().Send {
				break
			}
			if w.K == 3 && s.repair(nil, nil, s.mark(), false) {
				break
			}
			e := s.top()
			if e.S == s.C.W.A {
				var f fault
				e, f = s.store(s.C.W.E)
				if f != "" {
					return shortEnding{result: string(f)}
				}
				renewed = round
			}
			s.answer(e)
			if _, f := s.settles(w); f != "" {
				return shortEnding{result: string(f)}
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
				return shortEnding{result: string(f)}
			}
		case round%16 == 15 && s.C.E.I != 0 && s.C.E.K != 1:
			if did, _, f := s.reconcile(Req{}); f != "" {
				return shortEnding{result: string(f)}
			} else if !did {
				s.renews()
			}
		case s.closes():
		default:
			if _, _, f := s.reconcile(Req{}); f != "" {
				return shortEnding{result: string(f)}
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
	both := s.Ll > 0 && lc > 0 || bound.outlived && s.Expired != 0
	return s.judge(still, who, know, row, ahead, renewed > rounds-24, made > rounds-16, both)
}

func (s *St) judge(still, who int, know Prog, row int8, ahead, renewed, made, both bool) shortEnding {
	later := still != 2 && s.Gap != 0 && s.Oq[0] != 0
	if later {
		s.Ot[0], s.On[0], s.Ow[0], s.Om[0] = s.Oq[0], s.Ox[0], s.Oy[0], s.Og[0]
	}
	result := s.judgeEnding(still, who, know, row, ahead, renewed, made, both)
	out := shortEnding{result: result}
	if later && strings.HasPrefix(result, "LIMIT") {
		out.result += ", after a gap"
	}
	mute := still != 2 && (s.Gap == 0 || later)
	if s.P[0].Up != 0 && mute && s.Ot[0] != 0 {
		switch {
		case strings.HasPrefix(result, "LIMIT (e)"):
			out.exception = "same_list_at_old_number"
		case s.Expired != 0 && s.On[0] != 0 && s.On[0] < s.First:
			out.exception = "expired_base"
		default:
			out.rejected = true
		}
	}
	return out
}

func (s *St) judgeEnding(still, who int, know Prog, row int8, ahead, renewed, made, both bool) string {
	t, c, p := s.top(), s.C, s.P[0]
	if !s.counts() && still == 2 {
		return ""
	}
	exact := p.L != c.E.L && p.G == s.C.G && p.N == c.E.num()
	silent := still != 2 && s.Gap == 0
	later := still != 2 && s.Gap != 0 && s.Oq[0] != 0
	mute := silent || later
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
	case !there && mute && s.Ot[0] != 0 && (p.N != c.E.num() || p.G != s.C.G) && s.Ot[0]&^(s.Top[p.L]^s.Top[c.E.L]) == 0:
		return "LIMIT (a) the program is stopped and hears the difference at its next start"
	case !there && mute && s.Ot[0] == R && (p.N != c.E.num() || p.G != s.C.G) && s.between(p):
		return "LIMIT (a) the program is stopped and hears of the stretch at its next start"
	case !there && mute && s.Ot[0]&^p.AddedAgain == 0 && s.Ot[0] != 0:
		return "LIMIT (a) the program is stopped and has saved which topics it adds again and must tell of"
	case !both && mute && s.Ot[0] != 0 && ahead:
		return "LIMIT fan-out's place is above the end of the log, and its own sign tells the loss"
	case bound.forever && mute && s.Ot[0] == R:
		return "LIMIT (c) two sign-ins that differ for good, the list has the rights of the other one"
	case !there && mute && p.G == s.C.G && (s.gone(p.N, p.L) || p.N > c.E.num() || p.N == c.E.num() && p.J != c.E.write()):
		return "LIMIT (a) the program is stopped and hears of the loss at its next start"
	case !there && mute && p.G != s.C.G && s.G == 1 && p.N > s.Th:
		return "LIMIT (a) the program is stopped and hears of the loss at its next start"
	case mute && s.Ot[0] != 0 && s.Rs == 0 && s.On[0] > s.Om[0] && s.at(s.On[0]).I != 0 && s.at(s.On[0]).L == s.Ow[0]:
		return "LIMIT (e) the very same list stands again at exactly its old number, " + []string{"and the program is stopped", "and the program runs"}[p.Up]
	case later && s.Rs != 0:
		return fmt.Sprintf("NEWID mail (topics %b) is missing after the gap of a new identity, and nobody is told", s.Ot[0])
	case !both && later:
		return fmt.Sprintf("LATER mail (topics %b) is missing after the gap, and nobody is told", s.Ot[0])
	case !both && mute && s.Ot[0] != 0:
		return "UNTOLD mail is missing, one store at most has lost something, and nobody is told"
	case !both && s.Rs == 0 && differ && s.En == 0:
		return "LESS a change is gone, and one store at most has lost something"
	case !there && mute && s.Ot[0] == 0 && differ && s.En == 0:
		return "LIMIT (a) the program is stopped, nothing is missing, and it hears the difference at its next start"
	case !there && mute && s.Ot[0] != 0:
		return "LIMIT (a) nobody asks"
	case !there:
		return ""
	case exact && (s.Top[p.L]^s.Top[c.E.L])&^R != 0:
		return "LIMIT (b) another list at exactly the lost number" + told(s.Gap)
	case mute && s.Ot[0] != 0 && exact:
		return "LIMIT (b) another list at exactly the lost number, the same topics, mail is missing"
	case mute && s.Ot[0] == R:
		return "LIMIT (b) a sign-in with wider rights was lost, and another one has followed"
	case mute && s.Ot[0] != 0 && s.from(c.E.L, s.Ow[0]):
		return "LIMIT (b) the lost list is in force again, the mail in between is missing" + []string{"", " (the records lost the note)"}[s.Ev]
	case mute && s.Ot[0]&^R == U && s.Top[c.E.L]&U != 0 && s.UT[c.E.L] != s.UT[s.Ow[0]]:
		return "LIMIT (b) the other program has followed the same topic itself, the mail in between is missing"
	case mute && s.Ot[0]&^R == U && s.Top[c.E.L]&U == 0 && p.L == c.E.L:
		return "LIMIT (b) the program has ended the topic itself since, the mail before its end is missing"
	case mute && s.Ot[0]&^R == U && s.Top[c.E.L]&U != 0:
		return "LIMIT (b) the program's own second call has followed the same topic again, the mail in between is missing"
	case mute && s.Ot[0] != 0 && s.Ot[0]&^(s.Top[c.E.L]|R) == 0 && s.shared(s.Ow[0], c.E.L, s.Ot[0]&^R):
		return "LIMIT (b) an older one of the lost lists has been finished again, the mail in between is missing"
	case mute && s.Ot[0]&^(s.Top[c.E.L]|R) == 0 && s.Ot[0]&^(U|X|Z|R) != 0 && s.En == 0:
		return "LIMIT (b) the program's own second call has followed the same topic again, the mail in between is missing"
	case mute && s.En > 0 && !s.from(c.E.L, s.Ow[0]) && s.Ot[0]&^(s.Top[c.E.L]|R) == 0:
		return "LIMIT (b) the resume after an own end was lost, and the other program has resumed with the same topics"
	case mute && s.Ot[0] != 0:
		return fmt.Sprintf("ELSE mail (topics %b) is missing, and nobody is told", s.Ot[0])
	case differ:
		return "LIMIT told: the program hears the difference" + told(s.Gap)
	}
	return ""
}

func (s *St) gone(number, list int8) bool {
	entry, current := s.at(number), s.C.E
	if number == 0 || current.I == 0 || number < s.First {
		return false
	}
	write := s.Writes[list]
	if number == current.num() {
		return current.write() != write
	}
	return number < current.num() && (entry.I == 0 || entry.K == 1) || number <= current.num() && entry.I != 0 && entry.write() != write
}

func TestShortRuleJudgeSeparatesLabelsFromAcceptance(t *testing.T) {
	old := bound
	bound = bounds{}
	t.Cleanup(func() { bound = old })
	state := func() St {
		s := firstState()
		s.Ll, s.Lc = 1, 1
		s.Ot[0], s.Ow[0], s.Om[0], s.On[0] = U, 1, 3, 1
		s.Top[1] |= U
		return s
	}
	t.Run("raw_v3_limit_b_is_rejected", func(t *testing.T) {
		s := state()
		got := s.judge(0, 0, s.P[0], 1, false, true, false, true)
		if !strings.HasPrefix(got.result, "LIMIT (b)") || !got.rejected || got.exception != "" {
			t.Fatalf("a limit silently accepted untold running mail: %+v", got)
		}
	})
	t.Run("same_list_at_old_number", func(t *testing.T) {
		s := state()
		s.Last, s.C.E.S, s.Row.S, s.Log[0].S = 5, 5, 5, 5
		s.P[0].N, s.On[0], s.Om[0] = 5, 5, 3
		got := s.judge(0, 0, s.P[0], 1, false, true, false, true)
		if !strings.HasPrefix(got.result, "LIMIT (e)") || got.rejected || got.exception != "same_list_at_old_number" {
			t.Fatalf("the named same-list exception was changed: %+v", got)
		}
	})
	for _, changed := range []bool{false, true} {
		t.Run(fmt.Sprintf("expired_base/topics_changed=%t", changed), func(t *testing.T) {
			s := state()
			s.Expired, s.First, s.Ow[0] = 1, 2, 2
			s.Top[2] = s.Top[s.C.E.L]
			if changed {
				s.Top[2] ^= X
			}
			got := s.judge(0, 0, s.P[0], 1, false, true, false, true)
			if !strings.HasPrefix(got.result, "LIMIT (b)") || got.rejected || got.exception != "expired_base" {
				t.Fatalf("expired-base mail was rejected: %+v", got)
			}
		})
	}
	t.Run("missed_mail_after_a_gap", func(t *testing.T) {
		s := state()
		s.Gap, s.Oq[0], s.Oy[0], s.Og[0], s.Ox[0] = 1, U, 1, 3, 1
		got := s.judge(0, 0, s.P[0], 1, false, true, false, true)
		if !strings.HasSuffix(got.result, ", after a gap") || !got.rejected || s.Ot[0] != U {
			t.Fatalf("post-gap bookkeeping hid new missing mail: %+v", got)
		}
	})
}

func TestShortRuleGapBookkeepingKeepsNewUntoldMail(t *testing.T) {
	old := bound
	bound = bounds{}
	t.Cleanup(func() { bound = old })
	s := firstState()
	s.Top[1] |= U
	s.C.E.L = s.list(0, X|Z, 2)
	s.Row = s.C.E
	s.Ot[0], s.Ow[0], s.Om[0], s.On[0] = U, 1, 1, 1
	s.Oq[0], s.Og[0], s.Ox[0], s.Oy[0] = U, 1, 1, 1
	s.noteGap()
	if s.Gap != 1 || s.Gp != 1 || s.Ot[0] != U || s.Oq[0] != 0 {
		t.Fatalf("noting a gap changed the frozen bookkeeping: %+v", s)
	}
	s.mail()
	if s.Gp != 0 || s.Oq[0] != U || s.Og[0] != s.Last || s.Ox[0] != 1 || s.Oy[0] != 1 {
		t.Fatalf("mail after a possible page was hidden by the gap: %+v", s)
	}
	s.hear(0, U)
	if s.Oq[0] != 0 || s.Og[0] != 0 || s.Ox[0] != 0 || s.Oy[0] != 0 || s.Ot[0] != U {
		t.Fatalf("the outside-mail notice changed the earlier loss: %+v", s)
	}
	s.told(0, U)
	if s.Ot[0] != 0 || s.Ow[0] != 0 || s.Om[0] != 0 || s.On[0] != 0 {
		t.Fatalf("the delivered notice left its old miss: %+v", s)
	}
}
