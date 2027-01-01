package backlog

// EndsAtMost is how often in a row a stretch may end at one place before the reader goes on there all the same.
const EndsAtMost = 5

// Feed judges what the consumer brings, one stretch after the other. Each delivery number is one above the last, and the
// first after a reset is 1. A copy with another one ends the stretch: neither it nor any copy after it counts, and the
// next stretch begins with a reset behind the last copy that fitted.
//
// Where five stretches in a row have ended at one place, the next one there is taken whatever its delivery numbers are,
// so that one place never holds up the reader for good. The chain then shows what is missing, as it does for a jump in
// the copies' own numbers, which ends no stretch.
type Feed struct {
	through, until, delivered uint64
	count, came               int
	stands, ended, trusts     bool
	place                     uint64
	ends, shorts              int
}

// Begins opens a stretch of at most count copies from the number from on. It says whether the consumer has to be reset
// to from first, which its caller does only while no pull is open.
func (f *Feed) Begins(from, until uint64, count int) (reset bool) {
	reset = !f.stands || f.through+1 != from
	if reset {
		f.through, f.delivered = from-1, 0
	}
	f.until, f.count, f.came = until, count, 0
	f.stands, f.ended, f.trusts = true, false, false
	return reset
}

// Fails says that a reset or a pull has failed, so nobody knows where the consumer stands. It returns the number of the
// last copy that fitted.
func (f *Feed) Fails() (through uint64) {
	f.stands = false
	return f.through
}

// Takes says whether the copy with this number and this delivery number counts.
func (f *Feed) Takes(number, delivery uint64) bool {
	switch {
	case f.ended:
		return false
	case number <= f.through, delivery != f.delivered+1 && !f.trusts && !f.goesOnAt(f.through+1):
		f.ended, f.stands = true, false
		return false
	}
	f.through, f.delivered = number, delivery
	f.came++
	if number >= f.place {
		f.place, f.ends = 0, 0
	}
	return true
}

func (f *Feed) goesOnAt(place uint64) bool {
	if place != f.place {
		f.place, f.ends = place, 0
	}
	f.trusts = f.ends == EndsAtMost
	f.ends++
	return f.trusts
}

// Ends closes the stretch. It returns what Mail.Brought takes as the highest examined number, and whether the reader has
// to wait a moment and begin anew behind it.
//
// last is the last number of the mailboxes, read after the stretch. A consumer that stops short of it stands on a server
// that lacks the rest, so the reader asks again, five times in a row at most. After that, or where nothing more stands
// in the mailboxes, all up to the end of the stretch counts as examined.
func (f *Feed) Ends(last uint64) (through uint64, again bool) {
	switch {
	case f.ended:
		return f.through, true
	case f.came == f.count || f.through >= f.until:
		f.shorts = 0
		return f.through, false
	case last > f.through && f.shorts < EndsAtMost:
		f.shorts++
		f.stands = false
		return f.through, true
	}
	f.shorts = 0
	return f.until, false
}
