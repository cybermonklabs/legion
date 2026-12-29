//go:build catchupload

package loadrun

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"time"
)

const (
	// fullLookAgain lies between the two looks at what the leader names. A server that is still taking copies in differs
	// for a moment.
	fullLookAgain = 3 * time.Minute

	fullOneLost  = "one server lost it"
	fullOneHolds = "one server alone holds it"

	// The two ways in which the leader is made to miss a copy: it is asked under a name that no copy has, or its answer
	// is replaced by the copy before the one that it names.
	fullPlantNone  = "none"
	fullPlantOlder = "an older one"
)

// fullNames is one session's newest copy: the number that the leader names when it is asked for the last copy under
// subject, and the highest one in the files of each server. It is 0 where there is none.
type fullNames struct {
	session int
	subject string
	planted string
	named   uint64
	held    [3]uint64
}

// finding is what is wrong while server lead leads. The server that lost a copy would name an older one once it leads. A
// copy that one server alone holds can be lost by the two others or left over on that one, which the numbers cannot tell.
// Where all three differ, at least one of them has lost a copy as well.
func (n fullNames) finding(lead int) string {
	highest, holders := slices.Max(n.held[:]), 0
	for _, number := range n.held {
		if number == highest {
			holders++
		}
	}
	allDiffer := n.held[0] != n.held[1] && n.held[1] != n.held[2] && n.held[2] != n.held[0]
	switch {
	case n.held[lead] == highest && n.named < highest:
		return fullSearchWrong
	case holders == 2, allDiffer:
		return fullOneLost
	case holders == 1:
		return fullOneHolds
	}
	return ""
}

// askNames asks the leader for the last copy of every session. The copies of the servers can be the same, and no writer
// be refused, while the leader's search misses the newest copy of a session that gets no mail. With planted it is made
// to miss the newest copy of one session in each of the two ways, and both have to show.
func (r *fullRun) askNames(phase string, planted bool) {
	r.t.Helper()
	asked := make([]fullNames, r.c.sessions(), r.c.sessions()+2)
	for session := range asked {
		asked[session] = fullNames{session: session, subject: fullSubject(r.c.name(session), "*")}
	}
	if planted {
		none, older := fullBusySession, fullBusySession+1
		asked = append(asked, fullNames{session: none, subject: fullSubject(r.c.name(none), "nobody"), planted: fullPlantNone},
			fullNames{session: older, subject: asked[older].subject, planted: fullPlantOlder})
	}
	r.judgeNames(phase, asked, func() (leader string, last uint64) {
		info := r.mailboxInfo()
		return info.Cluster.Leader, info.State.LastSeq
	}, func(n fullNames) (uint64, error) {
		ctx, cancel := context.WithTimeout(r.ctx, time.Minute)
		defer cancel()
		found, err := fullAnswered(ctx, func(ctx context.Context) (fullCopy, error) {
			return fullGet(ctx, r.conns[0], r.c, map[string]any{"last_by_subj": n.subject})
		})
		if errors.Is(err, errPlainNoCopy) {
			return 0, nil
		}
		if n.planted == fullPlantOlder {
			return found.before, err
		}
		return found.number, err
	}, func(server int, last uint64) ([]uint64, error) {
		state, err := r.serverState(r.ctx, server, plainMail)
		if err != nil {
			return nil, err
		}
		if !r.comesTo(r.ctx, server, last) {
			return nil, fmt.Errorf("its files do not come to copy %d", last)
		}
		r.files[server].setBlind(true)
		defer r.files[server].setBlind(false)
		return r.newestIn(server, state.FirstSeq, last)
	})
}

// newestIn is the highest number of each session in the files of server from first to last: the files still hold copies
// that the mailbox has dropped.
func (r *fullRun) newestIn(server int, first, last uint64) ([]uint64, error) {
	newest := make([]uint64, r.c.sessions())
	_, err := r.scanStream(server, plainMail, first, func(record fullRecord) error {
		copied, err := r.c.stored(record)
		if err == nil && copied.number <= last {
			newest[copied.session] = max(newest[copied.session], copied.number)
		}
		return err
	})
	return newest, err
}

// judgeNames looks at what the leader names and what each server holds up to the last copy that the leader had before it
// was asked, and once more where they differ. A server can take a copy in late, so one that is lost has to be so both
// times. A search that misses a copy which the leader holds is wrong at once: the server's index of a block is built anew
// after minutes without use, so the fault can be gone at the second look.
func (r *fullRun) judgeNames(phase string, asked []fullNames, leads func() (leader string, last uint64), name func(n fullNames) (uint64, error), newest func(server int, last uint64) ([]uint64, error)) {
	r.t.Helper()
	planted := 0
	for _, n := range asked {
		if n.planted != "" {
			planted++
		}
	}
	question, sessions, missed := r.question("7"), len(asked)-planted, map[string]bool{}
	judgeMissed := func() {
		r.atMost(question, fmt.Sprintf("%s: of %d sessions those whose newest copy the leader holds and does not name, at one look or both", phase, sessions), float64(len(missed)), 0, "sessions")
	}
	noResult := func(format string, args ...any) {
		r.noResult("%s: %s", phase, fmt.Sprintf(format, args...))
		if len(missed) != 0 {
			judgeMissed()
		}
	}
	longest := 0.0
	for look := 1; look <= 2 && len(asked) != 0; look++ {
		if look == 2 {
			fullSleep(r.ctx, fullLookAgain)
		}
		leader, last := leads()
		if leader != plainMember(r.lead) {
			noResult("%s leads before look %d at the last copies by name, and not %s", leader, look, plainMember(r.lead))
			return
		}
		for i := range asked {
			n, sent := &asked[i], time.Now()
			var err error
			if n.named, err = name(*n); err != nil {
				noResult("the leader does not name the last copy of %s: %v", r.c.name(n.session), err)
				return
			}
			longest = max(longest, time.Since(sent).Seconds())
		}
		if leader, _ := leads(); leader != plainMember(r.lead) {
			noResult("%s leads after look %d at the last copies by name, and not %s", leader, look, plainMember(r.lead))
			return
		}
		for server := range 3 {
			held, err := newest(server, last)
			if err != nil {
				noResult("nobody knows the newest copies on %s: %v", plainMember(server), err)
				return
			}
			for i := range asked {
				asked[i].held[server] = held[asked[i].session]
			}
		}
		asked = slices.DeleteFunc(asked, func(n fullNames) bool {
			finding := n.finding(r.lead)
			r.currentRows().row("names", time.Now(), n.subject, n.planted, look, leader, n.named, n.held[0], n.held[1], n.held[2], finding)
			if finding == fullSearchWrong && n.planted == "" && !missed[n.subject] {
				if missed[n.subject] = true; len(missed) <= 10 {
					r.event("%s: %s, of %s, at look %d: %s, which leads, names %d, and n1, n2 and n3 hold %v", phase, finding, r.c.name(n.session), look, leader, n.named, n.held)
				}
			}
			return finding == ""
		})
	}

	count, shown := map[string]int{}, 0
	for _, n := range asked {
		finding := n.finding(r.lead)
		if n.planted != "" {
			if finding == fullSearchWrong {
				shown++
				r.event("%s: planted, and it shows: %s, of %s: %s names %d for %s, and n1, n2 and n3 hold %v", phase, finding, r.c.name(n.session), plainMember(r.lead), n.named, n.planted, n.held)
			}
			continue
		}
		if count[finding]++; finding != fullSearchWrong && count[finding] <= 10 {
			r.event("%s: %s, of %s: %s, which leads, names %d, and n1, n2 and n3 hold %v", phase, finding, r.c.name(n.session), plainMember(r.lead), n.named, n.held)
		}
	}
	judgeMissed()
	r.report(question, phase+": of those sessions the ones that show at the second look too", float64(count[fullSearchWrong]), "sessions")
	r.atMost(question, fmt.Sprintf("%s: of %d sessions those whose newest copy one server has lost", phase, sessions), float64(count[fullOneLost]), 0, "sessions")
	r.report(question, fmt.Sprintf("%s: of %d sessions those whose newest copy one server alone holds, which a person has to judge", phase, sessions), float64(count[fullOneHolds]), "sessions")
	r.report(question, phase+": longest search for a session's last copy by name", longest, "s")
	if planted != 0 {
		r.atLeast(question, fmt.Sprintf("%s: sessions that show, of the %d whose newest copy the leader is made to miss", phase, planted), float64(shown), float64(planted), "sessions")
	}
}
