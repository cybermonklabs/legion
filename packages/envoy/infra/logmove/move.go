package logmove

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync"
	"time"

	"golang.org/x/sync/errgroup"
)

const (
	firstMessages = 1000
	shortAge      = 12 * time.Hour
	quiet         = 500 * time.Millisecond
	slowWrite     = 3 * time.Second
	fewMessages   = 1000
	copiesWait    = 30 * time.Second
	healthWait    = 5 * time.Minute
	backLimit     = 2 * time.Minute
	readPause     = 100 * time.Millisecond
	lateFor       = 5 * time.Second
)

// Store is a stream that goes over. To is the new servers, in the account where it stands there, and MaxBytes
// its byte limit on them, 0 for the one of the old servers. Log says that it is the message log: on the new servers
// that one takes batches, and nobody can delete or purge a message of it.
type Store struct {
	Stream   string
	To       Asker
	MaxBytes int64
	Log      bool
}

// World is what the move turns outside the stores. Each of them can be called again. Healthy refuses where one
// of the new servers is not healthy. Listener starts the webhook listener or stops it, and returns once it is
// so. Name leads the log's name to the new servers, or back to the old ones. Leave ends the connections to the
// old servers until no program that the move takes comes back.
type World interface {
	Healthy(ctx context.Context) error
	Listener(ctx context.Context, on bool) error
	Name(ctx context.Context, toNew bool) error
	Leave(ctx context.Context) error
}

// Move is one move of a log from Old to the servers of its stores. API and Deliver are the names under which
// the new servers reach the old ones' JetStream API, and under which that one delivers to the mirror of a
// stream. Limit is how long the stores may take nothing: a switch that needs longer goes back.
type Move struct {
	Old     Asker
	Stores  []Store
	World   World
	API     string
	Deliver func(stream string) string
	Limit   time.Duration
	Say     func(format string, args ...any)
}

const (
	takesBatches = "allow_batched"
	noDelete     = "deny_delete"
	noPurge      = "deny_purge"
)

var logTerms = []string{takesBatches, noDelete, noPurge}

type place int

const (
	absent place = iota
	mirror
	held
	open
)

func (p place) String() string {
	return [...]string{"is not there", "is a mirror", "is held", "is open"}[p]
}

type pair struct {
	Store
	old, new *streamInfo
}

func (p *pair) oldHeld() bool { return p.old.Config.isHeld() }

func (p *pair) at() place {
	switch {
	case p.new == nil:
		return absent
	case p.new.Config.isMirror():
		return mirror
	case p.new.Config.isHeld():
		return held
	}
	return open
}

func (p *pair) became() bool { return p.at() == held || p.at() == open }

func (p *pair) taken() bool { return p.became() && p.new.State.LastSeq > p.old.State.LastSeq }

func (m *Move) each(ctx context.Context, pairs []*pair, do func(ctx context.Context, p *pair) error) error {
	group, ctx := errgroup.WithContext(ctx)
	for _, p := range pairs {
		group.Go(func() error {
			if err := do(ctx, p); err != nil {
				return fmt.Errorf("%s: %w", p.Stream, err)
			}
			return nil
		})
	}
	return group.Wait()
}

func (m *Move) read(ctx context.Context, p *pair) (err error) {
	if p.old, err = readStream(ctx, m.Old, p.Stream); err != nil {
		return err
	}
	if p.old == nil {
		return errors.New("the old servers do not have it")
	}
	p.new, err = readStream(ctx, p.To, p.Stream)
	return err
}

func (m *Move) look(ctx context.Context) ([]*pair, error) {
	pairs := make([]*pair, len(m.Stores))
	for i, store := range m.Stores {
		pairs[i] = &pair{Store: store}
	}
	return pairs, m.each(ctx, pairs, m.read)
}

func are(pairs []*pair, is func(p *pair) bool) (some, all bool) {
	n := 0
	for _, p := range pairs {
		if is(p) {
			n++
		}
	}
	return n > 0, n == len(pairs)
}

func (p *pair) theirs() (settings, error) {
	next, err := p.old.Config.opened()
	if err != nil {
		return nil, err
	}
	if p.MaxBytes > 0 {
		next["max_bytes"] = p.MaxBytes
	}
	if p.Log {
		for _, term := range logTerms {
			next[term] = true
		}
	}
	return next, nil
}

func (p *pair) copies() int { return int(p.old.Config.number("num_replicas")) }

func (p *pair) short() bool {
	age := time.Duration(p.old.Config.number("max_age"))
	return age > 0 && age < shortAge
}

// Copy makes the mirror of each store that has none and returns once each has what the old store has. The
// programs do not notice it. again names a store whose mirror is made anew.
func (m *Move) Copy(ctx context.Context, again string) error {
	pairs, err := m.look(ctx)
	if err != nil {
		return err
	}
	return m.each(ctx, pairs, func(ctx context.Context, p *pair) error {
		switch at := p.at(); {
		case p.oldHeld():
			return errors.New("the old store is held, so a switch has begun: end it with switch or back")
		case at == open:
			return errors.New("the new servers have it already, and it is no mirror")
		case at == held, at == mirror && p.Stream == again:
			if err := deleteStream(ctx, p.To, p.Stream); err != nil {
				return err
			}
			p.new = nil
		}
		return m.fill(ctx, p)
	})
}

func (m *Move) fill(ctx context.Context, p *pair) error {
	if p.new == nil {
		if err := createStream(ctx, p.To, p.old.Config.mirrored(m.API, m.Deliver(p.Stream))); err != nil {
			return err
		}
		m.Say("%s: the mirror is made", p.Stream)
	}
	for {
		if err := m.read(ctx, p); err != nil {
			return err
		}
		if p.at() != mirror {
			return fmt.Errorf("on the new servers it %s, while its mirror was filling", p.at())
		}
		caught, err := m.caughtUp(ctx, p)
		if err != nil {
			return err
		}
		if want := p.copies(); !p.short() && p.new.Config.number("num_replicas") != int64(want) && (caught || p.new.State.Messages >= firstMessages) {
			grown := p.new.Config.withMetadata(func(map[string]any) {})
			grown["num_replicas"] = want
			if err := updateStream(ctx, p.To, grown); err != nil {
				return err
			}
			continue
		}
		if caught && p.new.Cluster.whole(int(p.new.Config.number("num_replicas"))) {
			if err := m.makeReaders(ctx, p); err != nil {
				return err
			}
			m.Say("%s: the mirror has all %d messages, up to number %d", p.Stream, p.new.State.Messages, p.new.State.LastSeq)
			return nil
		}
		if pause(ctx, readPause) != nil {
			problem := ""
			if p.new.Mirror != nil && p.new.Mirror.Error != nil {
				problem = ": " + p.new.Mirror.Error.Error()
			}
			return fmt.Errorf("the mirror is at number %d of %d%s", p.new.State.LastSeq, p.old.State.LastSeq, problem)
		}
	}
}

func (m *Move) caughtUp(ctx context.Context, p *pair) (bool, error) {
	if p.new.State.LastSeq >= p.old.State.LastSeq {
		return true, nil
	}
	past, err := holdsPast(ctx, m.Old, p.Stream, p.new.State.LastSeq)
	return err == nil && !past, err
}

// Switch lets the old stores take nothing more, makes the mirrors streams and leads the programs to them.
// Where that fails or passes the limit, it goes back. Started again after it died, it goes on, or ends the way
// back that it died on.
func (m *Move) Switch(ctx context.Context) error {
	pairs, err := m.look(ctx)
	if err != nil {
		return err
	}
	inUse := func(p *pair) bool { return p.at() == open || p.taken() }
	if opened, _ := are(pairs, inUse); opened {
		m.Say("the new stores have begun to open, so the switch goes on from there")
		return m.finish(ctx, pairs)
	}
	some, all := are(pairs, (*pair).oldHeld)
	if returning, _ := are(pairs, func(p *pair) bool { return p.at() == held }); returning && !all {
		m.Say("a way back has begun, so it ends first")
		if err := m.Back(ctx); err != nil {
			return fmt.Errorf("a way back has begun and did not end, so start it again with back: %w", err)
		}
		return errors.New("a way back had begun, and it is over now: make the copy again before the next switch")
	}
	if !some {
		if err := m.ready(ctx, pairs); err != nil {
			starting, cancel := context.WithTimeout(context.WithoutCancel(ctx), backLimit)
			defer cancel()
			return errors.Join(fmt.Errorf("nothing is changed: %w", err), m.World.Listener(starting, true))
		}
	}
	began := time.Now()
	waiting, cancel := context.WithTimeoutCause(ctx, m.Limit, fmt.Errorf("the wait passed its limit of %s", m.Limit))
	defer cancel()
	if err := m.cross(waiting, pairs); err != nil {
		if cause := context.Cause(waiting); cause != nil {
			err = fmt.Errorf("%w: %w", cause, err)
		}
		m.Say("the switch goes back after %s: %v", time.Since(began).Round(time.Millisecond), err)
		returning, cancel := context.WithTimeout(context.WithoutCancel(ctx), backLimit)
		defer cancel()
		if failed := m.Back(returning); failed != nil {
			return fmt.Errorf("%w; the way back failed too, so start it again with back: %w", err, failed)
		}
		return fmt.Errorf("the switch went back: %w", err)
	}
	m.Say("the new stores are ready %s after the wait began", time.Since(began).Round(time.Millisecond))
	return m.finish(ctx, pairs)
}

func (m *Move) ready(ctx context.Context, pairs []*pair) error {
	if err := m.each(ctx, pairs, func(_ context.Context, p *pair) error {
		if p.at() != mirror {
			return fmt.Errorf("on the new servers it %s: make the copy first", p.at())
		}
		return nil
	}); err != nil {
		return err
	}
	told := false
	for end := time.Now().Add(healthWait); ; _ = pause(ctx, time.Second) {
		err := m.World.Healthy(ctx)
		if err == nil {
			break
		}
		if ctx.Err() != nil || time.Now().After(end) {
			return err
		}
		if !told {
			told = true
			m.Say("the switch begins once the new servers are healthy, and waits for %s at most: %v", healthWait, err)
		}
	}
	return m.each(ctx, pairs, func(ctx context.Context, p *pair) error {
		if err := m.read(ctx, p); err != nil {
			return err
		}
		if _, err := p.old.Config.held(); err != nil {
			return err
		}
		if behind := int64(p.old.State.LastSeq - min(p.old.State.LastSeq, p.new.State.LastSeq)); behind > fewMessages {
			caught, err := m.caughtUp(ctx, p)
			if err != nil {
				return err
			}
			if !caught {
				return fmt.Errorf("the mirror is %d numbers behind", behind)
			}
		}
		if p.new.State.Messages > p.old.State.Messages+fewMessages {
			return p.stale(p.new.State.Messages - p.old.State.Messages)
		}
		copies := int(p.new.Config.number("num_replicas"))
		if copies != p.copies() && !p.short() {
			return errors.New("the mirror has one copy: make the copy first")
		}
		for end := time.Now().Add(copiesWait); !p.new.Cluster.whole(copies); _ = pause(ctx, readPause) {
			if ctx.Err() != nil || time.Now().After(end) {
				return errors.New("a server is behind with its copy of the mirror")
			}
			if err := m.read(ctx, p); err != nil {
				return err
			}
		}
		if err := m.makeReaders(ctx, p); err != nil {
			return err
		}
		stand, err := readers(ctx, m.Old, p.Stream)
		if err != nil {
			return err
		}
		for _, r := range stand {
			if !r.placeable() && r.Pending > fewMessages {
				return fmt.Errorf("the reader %s starts at the newest message, so it goes over only once it has read everything, and it has %d messages to read", r.Name, r.Pending)
			}
		}
		return nil
	})
}

func (m *Move) cross(ctx context.Context, pairs []*pair) error {
	if err := m.World.Listener(ctx, false); err != nil {
		return fmt.Errorf("stop the webhook listener: %w", err)
	}
	if err := m.each(ctx, pairs, func(ctx context.Context, p *pair) error { return hold(ctx, m.Old, p.old) }); err != nil {
		return err
	}
	m.Say("the old stores take nothing new")
	if err := m.each(ctx, pairs, m.settle); err != nil {
		return err
	}
	if err := m.each(ctx, pairs, m.promote); err != nil {
		return err
	}
	if err := m.each(ctx, pairs, m.placeReaders); err != nil {
		return err
	}
	return m.each(ctx, pairs, func(ctx context.Context, p *pair) error {
		last := p.old.State.LastSeq
		if err := m.read(ctx, p); err != nil {
			return err
		}
		if !p.oldHeld() || !p.became() || p.old.State.LastSeq != last {
			return fmt.Errorf("at the last look the old store stood at %d after %d, and the new one %s", p.old.State.LastSeq, last, p.at())
		}
		caught, err := m.caughtUp(ctx, p)
		if err == nil && !caught {
			err = fmt.Errorf("at the last look the new store lacks messages after number %d", p.new.State.LastSeq)
		}
		return err
	})
}

func hold(ctx context.Context, at Asker, store *streamInfo) error {
	if store.Config.isHeld() {
		return nil
	}
	next, err := store.Config.held()
	if err != nil {
		return err
	}
	return updateStream(ctx, at, next)
}

func unhold(ctx context.Context, at Asker, store *streamInfo) error {
	if !store.Config.isHeld() {
		return nil
	}
	next, err := store.Config.opened()
	if err != nil {
		return err
	}
	return updateStream(ctx, at, next)
}

func (m *Move) keepOpen(ctx context.Context, pairs []*pair, side func(p *pair) (Asker, *streamInfo)) error {
	return m.each(ctx, pairs, func(ctx context.Context, p *pair) error {
		for end := time.Now().Add(lateFor); time.Now().Before(end); {
			if err := pause(ctx, readPause); err != nil {
				return err
			}
			if err := m.read(ctx, p); err != nil {
				return err
			}
			if at, store := side(p); store != nil && store.Config.isHeld() {
				if err := unhold(ctx, at, store); err != nil {
					return err
				}
				end = time.Now().Add(lateFor)
			}
		}
		return nil
	})
}

func (m *Move) settle(ctx context.Context, p *pair) error {
	if p.became() {
		return nil
	}
	var last uint64
	began := time.Now()
	since := began
	for {
		if err := m.read(ctx, p); err != nil {
			return err
		}
		if !p.oldHeld() {
			return errors.New("the old store is not held")
		}
		if p.old.State.LastSeq != last {
			last, since = p.old.State.LastSeq, time.Now()
		}
		caught, err := m.caughtUp(ctx, p)
		if err != nil {
			return err
		}
		if caught && time.Since(since) >= quiet && time.Since(began) >= slowWrite {
			break
		}
		if pause(ctx, readPause) != nil {
			return fmt.Errorf("the mirror is at number %d of %d", p.new.State.LastSeq, p.old.State.LastSeq)
		}
	}
	if p.old.State.Messages == 0 && p.new.State.LastSeq < p.old.State.LastSeq {
		return m.empty(ctx, p)
	}
	if p.new.State.Messages > p.old.State.Messages {
		return m.dropLeftovers(ctx, p)
	}
	return nil
}

func (m *Move) empty(ctx context.Context, p *pair) error {
	if p.new.State.Messages > fewMessages {
		return p.stale(p.new.State.Messages)
	}
	holds, err := holdsPast(ctx, m.Old, p.Stream, 0)
	if err != nil {
		return err
	}
	if holds {
		return errors.New("the old store says that it is empty and has a message")
	}
	if err := purge(ctx, p.To, p.Stream, settings{"seq": p.old.State.LastSeq + 1}); err != nil {
		return err
	}
	m.Say("%s: purged from the mirror %d messages, since the old store is empty", p.Stream, p.new.State.Messages)
	return nil
}

func (m *Move) dropLeftovers(ctx context.Context, p *pair) error {
	here, err := subjects(ctx, m.Old, p.Stream)
	if err != nil {
		return err
	}
	there, err := subjects(ctx, p.To, p.Stream)
	if err != nil {
		return err
	}
	gone := map[string]uint64{}
	var messages uint64
	for subject, n := range there {
		if here[subject] == 0 {
			gone[subject] = n
			messages += n
		}
	}
	if messages > fewMessages {
		return p.stale(messages)
	}
	for subject, n := range gone {
		last, err := readMessage(ctx, m.Old, p.Stream, settings{"last_by_subj": subject})
		if err != nil {
			return err
		}
		if last != nil {
			delete(gone, subject)
			messages -= n
			continue
		}
		if err := purge(ctx, p.To, p.Stream, settings{"filter": subject, "seq": p.old.State.LastSeq + 1}); err != nil {
			return err
		}
	}
	m.Say("%s: purged from the mirror %d messages of %d subjects that the old store has no message of any more", p.Stream, messages, len(gone))
	return nil
}

func (p *pair) stale(messages uint64) error {
	return fmt.Errorf("the mirror holds %d messages that the old store does not have any more, and a switch purges %d at most: make the mirror anew with copy --again %s", messages, fewMessages, p.Stream)
}

func (m *Move) promote(ctx context.Context, p *pair) error {
	if p.at() == mirror {
		next, err := p.theirs()
		if err == nil {
			next, err = next.held()
		}
		if err != nil {
			return err
		}
		if err := updateStream(ctx, p.To, next); err != nil {
			return err
		}
	}
	for {
		if err := m.read(ctx, p); err != nil {
			return err
		}
		if p.Log && p.became() {
			for _, term := range logTerms {
				if on, _ := p.new.Config[term].(bool); !on {
					return fmt.Errorf("the new servers did not take %s", term)
				}
			}
		}
		if p.became() && p.new.Cluster.whole(p.copies()) {
			return nil
		}
		if pause(ctx, readPause) != nil {
			return fmt.Errorf("the new store %s, and not all its copies are there", p.at())
		}
	}
}

func (m *Move) finish(ctx context.Context, pairs []*pair) error {
	if _, all := are(pairs, func(p *pair) bool { return p.oldHeld() && p.became() }); !all {
		return errors.New("some of the new stores are open and others are not ready, or an old store takes messages: this is no state of a switch")
	}
	going := func(does string, err error) error {
		if err != nil {
			m.Say("not done: %s: %v", does, err)
			return fmt.Errorf("the log is on the new servers, and the switch has to go on, so start it again with switch: %s: %w", does, err)
		}
		m.Say("done: %s", does)
		return nil
	}
	if err := going("open the new stores", m.each(ctx, pairs, func(ctx context.Context, p *pair) error { return unhold(ctx, p.To, p.new) })); err != nil {
		return err
	}
	if err := going("turn the log's name", m.World.Name(ctx, true)); err != nil {
		return err
	}
	var group errgroup.Group
	group.Go(func() error { return going("end the connections to the old servers", m.World.Leave(ctx)) })
	group.Go(func() error {
		starting, cancel := context.WithTimeout(ctx, healthWait)
		defer cancel()
		return going("start the webhook listener", m.World.Listener(starting, true))
	})
	group.Go(func() error {
		return going("see that the new stores stay open", m.keepOpen(ctx, pairs, func(p *pair) (Asker, *streamInfo) { return p.To, p.new }))
	})
	if err := group.Wait(); err != nil {
		return err
	}
	m.Say("restart the new servers one by one now: until then they do not know the message ids from before the switch")
	var mu sync.Mutex
	var late []string
	if err := going("look for messages that the old servers stored late", m.each(ctx, pairs, func(ctx context.Context, p *pair) error {
		if err := m.read(ctx, p); err != nil {
			return err
		}
		alone, err := m.onlyOld(ctx, p)
		mu.Lock()
		defer mu.Unlock()
		for _, message := range alone {
			late = append(late, fmt.Sprintf("%s: number %d of %s", p.Stream, message.Seq, message.Subject))
		}
		return err
	})); err != nil {
		return err
	}
	if len(late) > 0 {
		slices.Sort(late)
		return fmt.Errorf("the switch is over, but the old servers stored messages after it had looked at them last, and the new ones do not have these: %s: send each of them to the new servers, unless its sender has done so", strings.Join(late, "; "))
	}
	return nil
}

func (m *Move) onlyOld(ctx context.Context, p *pair) ([]*storedMessage, error) {
	var alone []*storedMessage
	age := time.Duration(p.old.Config.number("max_age"))
	last := p.old.State.LastSeq
	for seq := last; seq > 0 && last-seq < fewMessages; seq-- {
		here, err := readMessage(ctx, m.Old, p.Stream, settings{"seq": seq})
		if err != nil {
			return nil, err
		}
		if here == nil {
			continue
		}
		there, err := readMessage(ctx, p.To, p.Stream, settings{"seq": seq})
		if err != nil {
			return nil, err
		}
		if there != nil && there.Time.Equal(here.Time) || age > 0 && time.Since(here.Time) >= age {
			break
		}
		if p.old.Config.number("max_msgs_per_subject") > 0 {
			newest, err := readMessage(ctx, p.To, p.Stream, settings{"last_by_subj": here.Subject})
			if err != nil {
				return nil, err
			}
			if newest != nil && newest.Time.After(here.Time) {
				continue
			}
		}
		alone = append(alone, here)
	}
	return alone, nil
}

// Back opens the old stores again. It refuses once a new store has taken a message. The mirrors that became
// streams are deleted, so the next switch needs a new copy.
func (m *Move) Back(ctx context.Context) error {
	pairs, err := m.look(ctx)
	if err != nil {
		return err
	}
	var opened []*pair
	for _, p := range pairs {
		if p.at() == open && p.oldHeld() {
			opened = append(opened, p)
		} else if p.at() == open {
			return fmt.Errorf("%s: both servers have it, and it is no mirror, so the way back is over or this is no store of the move", p.Stream)
		}
	}
	if err := m.nothingNew(pairs); err != nil {
		return err
	}
	if err := m.each(ctx, opened, func(ctx context.Context, p *pair) error {
		if err := hold(ctx, p.To, p.new); err != nil {
			return err
		}
		if err := pause(ctx, quiet); err != nil {
			return err
		}
		return m.read(ctx, p)
	}); err != nil {
		return err
	}
	if err := m.nothingNew(pairs); err != nil {
		return errors.Join(err, m.each(ctx, opened, func(ctx context.Context, p *pair) error { return unhold(ctx, p.To, p.new) }))
	}
	last := map[string]uint64{}
	for _, p := range pairs {
		last[p.Stream] = p.old.State.LastSeq
	}
	if err := m.World.Name(ctx, false); err != nil {
		return fmt.Errorf("turn the log's name back: %w", err)
	}
	if err := m.each(ctx, pairs, func(ctx context.Context, p *pair) error { return unhold(ctx, m.Old, p.old) }); err != nil {
		return err
	}
	m.Say("the old stores take messages again")
	if err := m.World.Listener(ctx, true); err != nil {
		return fmt.Errorf("start the webhook listener: %w", err)
	}
	if err := m.keepOpen(ctx, pairs, func(p *pair) (Asker, *streamInfo) { return m.Old, p.old }); err != nil {
		return fmt.Errorf("see that the old stores stay open: %w", err)
	}
	return m.each(ctx, pairs, func(ctx context.Context, p *pair) error { return m.deleteNew(ctx, p, last[p.Stream]) })
}

func (m *Move) deleteNew(ctx context.Context, p *pair, last uint64) error {
	if p.at() == open && p.new.State.LastSeq <= last {
		if err := hold(ctx, p.To, p.new); err != nil {
			return err
		}
		if err := pause(ctx, quiet); err != nil {
			return err
		}
		if err := m.read(ctx, p); err != nil {
			return err
		}
	}
	if p.at() == absent || p.at() == mirror {
		return nil
	}
	if p.new.State.LastSeq > last {
		return errors.Join(fmt.Errorf("the new store has taken messages after number %d during the way back, so it stays", last), unhold(ctx, p.To, p.new))
	}
	return deleteStream(ctx, p.To, p.Stream)
}

func (m *Move) nothingNew(pairs []*pair) error {
	for _, p := range pairs {
		if p.taken() {
			return fmt.Errorf("%s: the new store has taken messages after number %d, and the way back would lose them, so go on with switch", p.Stream, p.old.State.LastSeq)
		}
	}
	return nil
}
