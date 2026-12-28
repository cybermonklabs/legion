//go:build catchupload

package loadrun

import (
	"fmt"
	"math"
	"math/rand/v2"
	"slices"
	"sort"
)

// fullRecipients says which session gets each copy, so that the shares of fullShares hold for the copies
// of the filling and of the load. A session of a group gets its next copy once its last one lies far
// copies back, and then with some chance at each copy. Of a fixed number of sessions only few can wait
// longer than they must: their mean distances, each times its share of the copies, add up to the number
// of sessions.
type fullRecipients struct {
	c      fullConfig
	random *rand.Rand
	groups []*fullGroup
	last   []int64
	n      int64
	// deck is every unread copy of the sessions that are away, one card for each, in the order in which
	// they are stored.
	deck []int32
	card int
	// wide says that a third of the group that waits an hour is drawn from sessions that would wait for
	// hours, so that the blocks of its last copies lie further apart. The last group runs out of sessions
	// after some two million copies.
	wide bool
	// missed counts the copies whose group had no session far enough back, which then waited.
	missed int
}

type fullGroup struct {
	share, credit float64
	far           int64
	members       int
	waiting       []int32
	ready         []int32
}

// plannedLate is the share of the copies that come late because of the texts and the answers that the run
// loses on purpose, where copies are stored a second. One lost answer holds up what the session gets in the
// two seconds until it sends its receipt again, and few sessions get most of the copies.
func (r *fullRecipients) plannedLate(copies float64) float64 {
	often := r.groups[fullOften]
	each := copies * often.share / float64(often.members)
	return (2 + each*plainAskWait.Seconds()) / float64(r.c.Lose)
}

const (
	fullOften = iota
	fullAfterMinutes
	fullAfterAnHour
	fullAfterHours
	fullAbsent
)

// newFullRecipients gives the recipients of a mailbox that holds held copies, starting ahead copies
// before the first one that it keeps.
func newFullRecipients(c fullConfig, held, ahead int) (*fullRecipients, error) {
	r := &fullRecipients{c: c, random: rand.New(rand.NewPCG(c.Seed, 8632)), last: make([]int64, c.sessions())}
	for i := range c.Away + c.Long {
		unread := fullAwayUnread
		if i >= c.Away {
			unread = fullLongUnread
		}
		for range unread {
			r.deck = append(r.deck, int32(c.Present+i))
		}
	}
	// A session that is away gets its copies at random places, so its distances fall off evenly.
	awayTail := func(back float64) float64 {
		tail := 0.0
		for _, group := range []struct{ sessions, unread float64 }{{float64(c.Away), fullAwayUnread}, {float64(c.Long), fullLongUnread}} {
			rate := group.unread / float64(held)
			tail += group.sessions * rate * math.Exp(-back*rate)
		}
		return tail
	}
	absent := float64(len(r.deck)) / float64(held)
	// The order in the mailbox can differ from the order here by what is under way at one time.
	var far [3]float64
	for i, each := range fullShares {
		far[i] = each.back*c.Scale*1.004 + min(60*c.Rate, 0.02*each.back*c.Scale)
	}
	back := func(i int) float64 { return fullShares[i].back * c.Scale }
	hours := fullShares[2].share - awayTail(back(2))
	hour := fullShares[1].share - fullShares[2].share - (awayTail(back(1)) - awayTail(back(2)))
	minutes := fullShares[0].share - fullShares[1].share - (awayTail(back(0)) - awayTail(back(1)))
	often := 1 - minutes - hour - hours - absent
	members := [4]int{
		fullOften:        max(3, int(often*200*c.Scale)),
		fullAfterMinutes: int(math.Ceil(minutes*far[0])) + 2,
		fullAfterHours:   int(math.Ceil(hours * (far[2] + 0.03*back(2)))),
	}
	if c.Often != 0 {
		members[fullOften] = c.Often
	}
	members[fullAfterAnHour] = c.Present - members[fullOften] - members[fullAfterMinutes] - members[fullAfterHours]
	if least := hour * far[1]; hours <= 0 || hour <= 0 || minutes <= 0 || float64(members[fullAfterAnHour]) < least {
		return nil, fmt.Errorf("%d sessions cannot carry these shares: %d wait an hour, and it takes at least %.0f", c.Present, members[fullAfterAnHour], least)
	}
	next := int32(0)
	for i, share := range []float64{often, minutes, hour, hours, absent} {
		group := &fullGroup{share: share}
		if i != fullAbsent {
			group.members = members[i]
		}
		if i != fullOften && i != fullAbsent {
			group.far = int64(math.Ceil(far[i-1]))
		}
		order := make([]int32, group.members)
		for k := range order {
			order[k] = next
			next++
		}
		if group.far == 0 {
			group.ready = order
		} else {
			// The group starts as it stays: one session leaves the waiting ones for each that gets a copy.
			for k, session := range order {
				r.last[session] = int64(float64(k)/share) - int64(float64(len(order))/share)
			}
			group.waiting = order
		}
		r.groups = append(r.groups, group)
	}
	r.random.Shuffle(len(r.deck), func(i, k int) { r.deck[i], r.deck[k] = r.deck[k], r.deck[i] })
	r.card = len(r.deck) - int(math.Round(absent*float64(ahead)))%len(r.deck)
	return r, nil
}

// next is the session that gets the next copy.
func (r *fullRecipients) next() int {
	r.n++
	best := fullOften
	for i, group := range r.groups {
		group.credit += group.share
		for len(group.waiting) != 0 && r.n-r.last[group.waiting[0]] >= group.far {
			group.ready = append(group.ready, group.waiting[0])
			group.waiting = group.waiting[1:]
		}
		if group.credit <= r.groups[best].credit {
			continue
		}
		if i != fullAbsent && len(group.ready) == 0 {
			r.missed++
			continue
		}
		best = i
	}
	group := r.groups[best]
	if best == fullAbsent {
		group.credit--
		if r.card >= len(r.deck) {
			r.card = 0
			r.random.Shuffle(len(r.deck), func(i, k int) { r.deck[i], r.deck[k] = r.deck[k], r.deck[i] })
		}
		session := r.deck[r.card]
		r.card++
		r.last[session] = r.n
		return int(session)
	}
	if best == fullAfterAnHour && r.wide && r.random.IntN(3) == 0 {
		if session, ok := r.early(); ok {
			group.credit--
			r.last[session] = r.n
			group.waiting = append(group.waiting, session)
			return int(session)
		}
	}
	group.credit--
	k := r.random.IntN(len(group.ready))
	session := group.ready[k]
	r.last[session] = r.n
	if group.far != 0 {
		group.ready[k] = group.ready[len(group.ready)-1]
		group.ready = group.ready[:len(group.ready)-1]
		group.waiting = append(group.waiting, session)
	}
	return int(session)
}

// early takes a session of the last group that has waited for 27 to 64 hundredths of its distance, and puts
// the one that waited longest in the group before it in its place.
func (r *fullRecipients) early() (int32, bool) {
	hours, hour := r.groups[fullAfterHours], r.groups[fullAfterAnHour]
	waited := func(k int) int64 { return r.n - r.last[hours.waiting[k]] }
	from := sort.Search(len(hours.waiting), func(k int) bool { return waited(k) <= hours.far*64/100 })
	until := sort.Search(len(hours.waiting), func(k int) bool { return waited(k) < hours.far*27/100 })
	if until <= from || len(hour.ready) == 0 {
		return 0, false
	}
	k := from + r.random.IntN(until-from)
	taken := hours.waiting[k]
	hours.waiting = slices.Delete(hours.waiting, k, k+1)
	oldest := 0
	for i := range hour.ready {
		if r.last[hour.ready[i]] < r.last[hour.ready[oldest]] {
			oldest = i
		}
	}
	other := hour.ready[oldest]
	hour.ready = slices.Delete(hour.ready, oldest, oldest+1)
	at := sort.Search(len(hours.waiting), func(k int) bool { return r.last[hours.waiting[k]] > r.last[other] })
	hours.waiting = slices.Insert(hours.waiting, at, other)
	return taken, true
}

// fullDistances counts how far back the last copy of a copy's session lies.
type fullDistances struct {
	c      fullConfig
	copies int
	far    [3]int
	first  int
}

// add counts one copy, whose session's last one lies back copies back, or 0 where there is none.
func (d *fullDistances) add(back uint64) {
	d.copies++
	if back == 0 {
		d.first++
		return
	}
	for i, each := range fullShares {
		if float64(back) >= each.back*d.c.Scale {
			d.far[i]++
		}
	}
}

func (d fullDistances) share(i int) float64 { return float64(d.far[i]) / float64(max(1, d.copies)) }

// allowed is how far share i of the copies counted may lie from fullShares: a twentieth of it, or three
// times what chance makes in so few copies.
func (d fullDistances) allowed(i int) float64 {
	want := fullShares[i].share
	return max(want/20, 3*math.Sqrt(want/float64(max(1, d.copies))))
}

func (d fullDistances) held(i int) bool {
	return d.copies != 0 && math.Abs(d.share(i)-fullShares[i].share) <= d.allowed(i)
}
