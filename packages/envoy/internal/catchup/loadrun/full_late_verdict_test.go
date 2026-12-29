//go:build catchupload

package loadrun

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"time"
)

type fullLateState struct {
	verdict            fullLateVerdict
	speeds             []float64
	excused, unexposed int
	short              bool
	speed              float64
	measured           time.Duration
	stopped            bool
}

func (s *fullLateState) repeat(verdict fullLateVerdict, speed float64) bool {
	if verdict.verdict() == "missed" || verdict.verdict() == "held" {
		s.excused, s.unexposed, s.speeds = 0, 0, nil
		return false
	}
	if verdict.excused != 0 {
		s.excused++
		s.unexposed = 0
		if !s.short {
			s.speeds = append(s.speeds, speed)
			if s.excused == 3 && !slices.ContainsFunc(s.speeds, func(speed float64) bool { return speed <= 0 }) {
				s.short = true
			}
		}
		return s.excused < 6
	}
	s.unexposed++
	return s.unexposed < 3
}

func (r *fullRun) recordLate(question, phase, what string, got float64, unit string) {
	if r.lateJudge.verdict.verdict() == "not judged" {
		r.report(question, phase+": "+what+" (NOT JUDGED)", got, unit)
		return
	}
	r.atMost(question, phase+": "+what, got, 0, unit)
}

func (r *fullRun) judgeLargeLate(question, phase string, from time.Time) {
	r.t.Helper()
	r.currentRows().flush()
	each := func(table, at string, visit func(fullCells)) {
		if err := fullEachRow(r.rowsDir, table, func(_ string, row fullCells) {
			if !row.time(at).Before(from) {
				visit(row)
			}
		}); err != nil {
			r.t.Fatal(err)
		}
	}
	var looks []fullLateLook
	each("late-looks", "at", func(row fullCells) {
		looks = append(looks, fullLateLook{row.time("at"), row.time("read"), row.number("server_last"), row.number("mailbox_last")})
	})
	slices.SortFunc(looks, func(a, b fullLateLook) int { return a.at.Compare(b.at) })
	var made []fullLateMade
	each("consumers", "at", func(row fullCells) {
		made = append(made, fullLateMade{fullLateConsumer{row.time("at"), row.time("made"), row.number("from")}, row.text("server"), 0})
	})
	for i := range made {
		if made[i].server == plainMember(fullLate) {
			made[i].last = fullLanded(looks, []fullLateConsumer{made[i].fullLateConsumer})[0].server
		}
	}
	var stretches []fullLateStretch
	each("stretches", "asked", func(row fullCells) {
		stretches = append(stretches, fullLateStretch{row.time("asked"), row.time("answered"), row.number("from"), row.number("until"), row.number("copies")})
	})
	var ends []fullLateEnd
	each("accepted-ends", "at", func(row fullCells) {
		ends = append(ends, fullLateEnd{row.time("at"), row.number("through"), row.number("until")})
	})
	var gets []fullLateGet
	each("old-gets", "asked", func(row fullCells) {
		gets = append(gets, fullLateGet{row.time("asked"), row.number("number")})
	})
	verdict := fullJudgeLate(made, stretches, ends, gets)
	r.lateJudge.verdict = verdict
	measured, speed, caught := fullLateCatchup(looks, r.c.Near)
	r.lateJudge.measured, r.lateJudge.speed = measured, speed
	r.report(question, phase+": consumers made on n2 while it lacked their first number", float64(verdict.behind), "consumers")
	r.report(question, phase+": accepted empty tails excused by six known-behind consumers", float64(verdict.excused), "stretches")
	if caught {
		r.report(question, phase+": measured n2 catch-up to the reader's newest number", measured.Seconds(), "s")
		r.report(question, phase+": measured n2 catch-up speed", speed, "copies/s")
	} else {
		r.event("LARGE_LATE_CATCHUP never caught up to mailbox_last minus %d; speed not used", r.c.Near)
	}
	r.recordLate(question, phase, "numbers that the reader took for read without a copy, while a server was behind", float64(verdict.without), "numbers")
	r.recordLate(question, phase, "copies that the reader asked the leader for one by one, while a server was behind", float64(verdict.gets), "copies")
	r.event("LARGE_LATE phase=%q verdict=%s exposed=%d excused=%d without=%d gets=%d", phase, strings.ReplaceAll(verdict.verdict(), " ", "_"), verdict.behind, verdict.excused, verdict.without, verdict.gets)
}

func (r *fullRun) repeatLargeLate() bool {
	if !r.c.ServerLate || r.lateJudge.stopped {
		return false
	}
	s := &r.lateJudge
	again := s.repeat(s.verdict, s.speed)
	if s.unexposed >= 3 {
		r.noResult("three consecutive late passes had no consumer known to be behind on n2")
		return false
	}
	if s.excused >= 3 && !s.short {
		r.noResult("three excused late passes did not measure three positive catch-up speeds: %v", s.speeds)
		return false
	}
	if s.excused >= 6 {
		r.noResult("three further late passes were excused after shortening n2's lag; speeds %v", s.speeds)
		return false
	}
	if s.verdict.verdict() == "not judged" {
		r.event("LARGE_LATE_REPEAT excused=%d unexposed=%d shorter=%t catchup=%.3fs", s.excused, s.unexposed, s.short, s.measured.Seconds())
	}
	return again
}

func fullLateWait(ctx context.Context, observe func(context.Context) (bool, error)) error {
	ctx, stop := context.WithTimeout(ctx, 5*time.Minute)
	defer stop()
	var last error
	for ctx.Err() == nil {
		ready, err := observe(ctx)
		if err != nil {
			last = err
		} else if ready {
			return nil
		}
		fullSleep(ctx, fullLateAgain)
	}
	return fmt.Errorf("%w; last observation error: %v", ctx.Err(), last)
}

func (r *fullRun) waitLargeLate(phase string) bool {
	err := fullLateWait(r.ctx, func(ctx context.Context) (bool, error) {
		_, last, err := fullFirst(ctx, r.conns[2])
		if err != nil {
			return false, err
		}
		state, err := r.serverState(ctx, fullLate, plainMail)
		if err != nil {
			return false, err
		}
		if state.LastSeq < last {
			return false, fmt.Errorf("n2 has copy %d, mailbox ends at %d", state.LastSeq, last)
		}
		r.event("%s: n2 has copy %d before the shortened lag", phase, last)
		return true, nil
	})
	if err != nil {
		r.noResult("%s: n2 did not catch up within five minutes before the shortened lag: %v", phase, err)
		r.lateJudge.stopped = true
		return false
	}
	return true
}
