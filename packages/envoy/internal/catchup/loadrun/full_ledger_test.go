//go:build catchupload

package loadrun

import (
	"fmt"
	"slices"
	"strconv"
	"strings"
	"time"
)

// fullLedger compares the copies that the mailbox stores with the messages that the log stores. It takes
// both from the files of a server, so it knows nothing of what a writer meant to do or said that it did.
type fullLedger struct {
	c     fullConfig
	logID string
	// owed is each session's messages in the order of the log, and got its copies in the order of the
	// mailbox.
	owed [][]uint64
	got  [][]fullStored
	// newest is the number of each session's last copy before the first one that the ledger looks at, last
	// that of the last one, and lastMessage the last message of the log. sessionOf is the session of each
	// copy from the first one on.
	newest            []uint64
	last, lastMessage uint64
	sessionOf         []int32
}

// fullFaults is what is wrong with the mailbox, by its kind.
type fullFaults struct {
	Twice, Disordered, Missing, Strange, Unchained int
	Told                                           []string
}

func (f fullFaults) any() int { return f.Twice + f.Disordered + f.Missing + f.Strange + f.Unchained }

func newFullLedger(c fullConfig, logID string, newest []uint64) *fullLedger {
	return &fullLedger{c: c, logID: logID, owed: make([][]uint64, c.sessions()), got: make([][]fullStored, c.sessions()), newest: slices.Clone(newest)}
}

// message adds a message of the log with its recipients.
func (l *fullLedger) message(sequence uint64, to string) error {
	recipients, err := l.c.recipients(to)
	if err != nil {
		return fmt.Errorf("message %d: %w", sequence, err)
	}
	for _, each := range recipients {
		l.owed[each.session] = append(l.owed[each.session], sequence)
	}
	return nil
}

func (l *fullLedger) copied(copied fullStored) {
	l.got[copied.session] = append(l.got[copied.session], copied)
}

// keep writes the copies as rows, and with owed also what the messages ask for.
func (l *fullLedger) keep(rows *fullRows, server string, owed bool) {
	for session, got := range l.got {
		name := l.c.name(session)
		for _, copied := range got {
			message := strconv.FormatUint(copied.message, 10)
			if copied.log != l.logID {
				message = fullFrom(copied.log, copied.message)
			}
			rows.row("mailbox", server, copied.number, name, copied.before, message, copied.at)
		}
		if owed {
			for _, message := range l.owed[session] {
				rows.row("owed", name, message)
			}
		}
	}
}

// between is the copies that were stored from from until until.
func (l *fullLedger) between(from, until time.Time) *fullLedger {
	part := *l
	part.got = make([][]fullStored, len(l.got))
	for session, got := range l.got {
		for _, copied := range got {
			if copied.at >= from.UnixNano() && copied.at <= until.UnixNano() {
				part.got[session] = append(part.got[session], copied)
			}
		}
	}
	return &part
}

// faults looks at each session alone: its copies have to be its messages, each once and in the order of
// the log, and each names the one before it.
func (l *fullLedger) faults() (f fullFaults) {
	tell := func(count *int, format string, args ...any) {
		*count++
		if len(f.Told) < 40 {
			f.Told = append(f.Told, fmt.Sprintf(format, args...))
		}
	}
	for session := range l.owed {
		name := l.c.name(session)
		owed := make(map[uint64]bool, len(l.owed[session]))
		for _, message := range l.owed[session] {
			owed[message] = true
		}
		seen := map[uint64]uint64{}
		before, highest := l.newest[session], uint64(0)
		for _, copied := range l.got[session] {
			if copied.log != l.logID || !owed[copied.message] {
				tell(&f.Strange, "copy %d of %s comes from message %s, which is none of its own", copied.number, name, fullFrom(copied.log, copied.message))
			}
			switch first, twice := seen[copied.message]; {
			case twice:
				tell(&f.Twice, "message %d of %s is stored at %d and at %d", copied.message, name, first, copied.number)
			case copied.message < highest:
				tell(&f.Disordered, "copy %d of %s comes from message %d, and one before it from %d", copied.number, name, copied.message, highest)
			}
			if copied.before != before {
				tell(&f.Unchained, "copy %d of %s names %d as the one before it, and %d is", copied.number, name, copied.before, before)
			}
			if _, twice := seen[copied.message]; !twice {
				seen[copied.message] = copied.number
			}
			before, highest = copied.number, max(highest, copied.message)
		}
		for _, message := range l.owed[session] {
			if _, ok := seen[message]; !ok {
				tell(&f.Missing, "message %d of %s has no copy", message, name)
			}
		}
	}
	return f
}

// fullRecipient is a session that gets a message, under the rights that it has then.
type fullRecipient struct {
	session int
	rights  string
}

func (c fullConfig) recipients(to string) ([]fullRecipient, error) {
	if to == "" {
		return nil, nil
	}
	parts := strings.Split(to, ",")
	recipients := make([]fullRecipient, len(parts))
	for i, part := range parts {
		name, rights, ok := strings.Cut(part, ".")
		if !ok {
			return nil, fmt.Errorf("a recipient is named as %q", part)
		}
		session, err := c.index(name)
		if err != nil {
			return nil, err
		}
		recipients[i] = fullRecipient{session, rights}
	}
	return recipients, nil
}

// readLedger reads the messages of the log and the copies of the mailbox that were stored since the ledger
// was last set to begin anew, or since the filling, from the files of server.
func (r *fullRun) readLedger(server int) (*fullLedger, error) {
	ledger := newFullLedger(r.c, r.logID, r.newest)
	ledger.last, ledger.lastMessage = r.filled, r.logFrom-1
	if _, err := r.scanStream(server, plainMessages, r.logFrom, func(record fullRecord) error {
		ledger.lastMessage = record.number
		return ledger.message(record.number, fullHeaderValue(record.header, fullToHeader))
	}); err != nil {
		return nil, err
	}
	blocks, err := r.scanStream(server, plainMail, r.filled+1, func(record fullRecord) error {
		if record.number != ledger.last+1 {
			return fmt.Errorf("copy %d follows %d", record.number, ledger.last)
		}
		ledger.last = record.number
		copied, err := r.c.stored(record)
		if err == nil {
			ledger.copied(copied)
			ledger.sessionOf = append(ledger.sessionOf, copied.session)
		}
		return err
	})
	if err != nil {
		return nil, err
	}
	if server == r.lead {
		r.blocks = blocks
	}
	return ledger, nil
}

// judgeLedger compares the mailbox with the log on each server.
func (r *fullRun) judgeLedger(part, label string) {
	r.t.Helper()
	for server := range 3 {
		ledger, err := r.readLedger(server)
		if err != nil {
			r.t.Fatalf("%s: read what %s stores: %v", label, plainMember(server), err)
		}
		r.judgeFaults(part, label+" on "+plainMember(server), ledger)
	}
}
