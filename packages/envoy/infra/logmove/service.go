package logmove

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"time"

	"github.com/sjawhar/envoy/natsgrant"
)

const (
	actReady   = "ready"
	actMirror  = "mirror"
	actReaders = "readers"
	actDrop    = "drop"
	actOldHold = "old.hold"
	actPromote = "promote"
	actPlace   = "place"
	actOpen    = "open"
	actHold    = "hold"
	actOldOpen = "old.open"

	onOld      = "old."
	comparedBy = "compare."

	changeWait = 2 * time.Second
)

type request struct {
	Until time.Time `json:"until"`
}

type answer struct {
	Error  *apiError `json:"error,omitempty"`
	Time   time.Time `json:"time"`
	Server string    `json:"server,omitempty"`

	sent time.Time
}

func refuse(format string, args ...any) error {
	return &apiError{Code: http.StatusConflict, Description: fmt.Sprintf(format, args...)}
}

func later(format string, args ...any) error {
	return &apiError{Code: http.StatusServiceUnavailable, Description: fmt.Sprintf(format, args...)}
}

// Service makes the changes of a move for the command that asks for them. It looks at a store on both sides before
// each change, and refuses one that would lose a message. Its Old and the To of its Stores are the service's own
// logins.
type Service struct {
	Old         Asker
	Stores      []Store
	API         string
	Deliver     func(stream string) string
	SlowWrite   time.Duration
	SlowRequest time.Duration
	Say         func(format string, args ...any)
}

type keeper struct {
	*Service
	Store
	oldHeld, newHeld time.Time
	rests            time.Time
}

func (s *Service) keeper(store Store) *keeper {
	return &keeper{Service: s, Store: store, rests: time.Now().Add(s.SlowRequest)}
}

func (k *keeper) answer(ctx context.Context, act string, body []byte) answer {
	told := answer{Time: time.Now()}
	var asked request
	if err := json.Unmarshal(body, &asked); err != nil {
		told.Error = &apiError{Code: http.StatusBadRequest, Description: err.Error()}
		return told
	}
	ctx, cancel := context.WithTimeout(ctx, min(time.Until(asked.Until), 2*askWait))
	defer cancel()
	var err error
	if told.Server, err = k.do(ctx, act); err != nil {
		k.Say("%s: %s: %v", k.Stream, act, err)
		told.Error = &apiError{Code: http.StatusInternalServerError, Description: err.Error()}
		var refused *apiError
		switch {
		case errors.As(err, &refused):
			told.Error.Code = refused.Code
		case passes(err):
			told.Error.Code = http.StatusServiceUnavailable
		}
	}
	return told
}

func (k *keeper) do(ctx context.Context, act string) (server string, err error) {
	if left := time.Until(k.rests); left > 0 {
		return "", later("nothing is changed for %s, since an earlier change can still be on its way", left.Round(time.Millisecond))
	}
	p := &pair{Store: k.Store}
	if err := k.look(ctx, p); err != nil {
		return "", err
	}
	side, reader := k.To, strings.TrimPrefix(act, comparedBy)
	if name, old := strings.CutPrefix(act, onOld+comparedBy); old {
		side, reader = k.Old, name
	}
	switch act {
	case actReady:
		return "", nil
	case actMirror:
		return "", k.mirror(ctx, p)
	case actReaders:
		return "", k.readers(ctx, p)
	case actDrop:
		return "", k.drop(ctx, p)
	case actOldHold:
		return "", k.holdOld(ctx, p)
	case actPromote:
		return "", k.promote(ctx, p)
	case actPlace:
		return "", k.place(ctx, p)
	case actOpen:
		return "", k.open(ctx, p)
	case actHold:
		return "", k.hold(ctx, p)
	case actOldOpen:
		return "", k.openOld(ctx, p)
	case comparedBy + reader, onOld + comparedBy + reader:
		return k.compare(ctx, side, reader)
	}
	return "", refuse("there is no act %s", act)
}

func (k *keeper) look(ctx context.Context, p *pair) error {
	if err := read(ctx, k.Old, p); err != nil {
		return err
	}
	seen := func(since *time.Time, held bool) {
		switch {
		case !held:
			*since = time.Time{}
		case since.IsZero():
			*since = time.Now()
		}
	}
	seen(&k.oldHeld, p.oldHeld())
	seen(&k.newHeld, p.at() == held)
	return nil
}

func (k *keeper) waited(since time.Time, which string) error {
	if left := k.SlowWrite - time.Since(since); left > 0 {
		return later("the %s store is held, and a write to it can still be on its way for %s", which, left.Round(time.Millisecond))
	}
	return nil
}

func (k *keeper) change(ctx context.Context, at Asker, subject string, body, into any) error {
	if ctx.Err() != nil {
		return later("the time of this request is over")
	}
	raw, err := json.Marshal(body)
	if err != nil {
		return err
	}
	asked, cancel := context.WithTimeout(context.WithoutCancel(ctx), changeWait)
	defer cancel()
	err = callOnce(asked, at, subject, raw, into)
	if err == nil {
		k.Say("%s: %s", k.Stream, subject)
		return nil
	}
	if !errors.As(err, new(*apiError)) {
		k.rests = time.Now().Add(k.SlowRequest)
	}
	return fmt.Errorf("%s: %w", subject, err)
}

func (k *keeper) set(ctx context.Context, p *pair, at Asker, call string, config settings) error {
	if err := config.permitted(k.Stream, k.API, k.Deliver(k.Stream)); err != nil {
		return err
	}
	if err := k.change(ctx, at, call+k.Stream, config, nil); err != nil {
		return err
	}
	return k.look(ctx, p)
}

func (k *keeper) mirror(ctx context.Context, p *pair) error {
	switch at := p.at(); {
	case p.oldHeld():
		return refuse("the old store is held, so a switch has begun")
	case at == absent:
		return k.set(ctx, p, k.To, "STREAM.CREATE.", p.old.Config.mirrored(k.API, k.Deliver(k.Stream)))
	case at != mirror:
		return refuse("on the new servers it %s, and it is no mirror", at)
	}
	lacks, err := k.lacks(ctx, p)
	if err != nil || !p.grows(!lacks) {
		return err
	}
	return k.set(ctx, p, k.To, "STREAM.UPDATE.", p.grown())
}

func (k *keeper) lacks(ctx context.Context, p *pair) (bool, error) {
	last := p.new.State.LastSeq
	if p.old.State.Messages == 0 || last >= p.old.State.LastSeq {
		return false, nil
	}
	store, err := readStreamWith(ctx, k.Old, k.Stream, settings{"deleted_details": true})
	if err != nil || store == nil || store.State.FirstSeq > last+1 {
		return true, err
	}
	gone := uint64(0)
	for _, seq := range store.State.Deleted {
		if seq > last && seq <= p.old.State.LastSeq {
			gone++
		}
	}
	return gone < p.old.State.LastSeq-last, nil
}

func (k *keeper) readers(ctx context.Context, p *pair) error {
	if at := p.at(); at == absent || at == open {
		return refuse("on the new servers it %s", at)
	}
	_, err := k.makeReaders(ctx)
	return err
}

func (k *keeper) makeReaders(ctx context.Context) ([]reader, error) {
	stand, err := readers(ctx, k.Old, k.Stream)
	if err != nil {
		return nil, err
	}
	for _, r := range stand {
		config := r.moved()
		if err := config.permittedReader(r.Name); err != nil {
			return nil, err
		}
		made := func() error {
			return k.change(ctx, k.To, "CONSUMER.CREATE."+k.Stream+"."+r.Name, settings{"stream_name": k.Stream, "config": config}, nil)
		}
		err := made()
		if refusedWith(err, codeConsumerRefused) {
			if err = k.deleteReader(ctx, k.To, r.Name); err == nil {
				err = made()
			}
		}
		if err != nil {
			return nil, err
		}
	}
	return stand, nil
}

func (k *keeper) deleteReader(ctx context.Context, at Asker, name string) error {
	err := k.change(ctx, at, "CONSUMER.DELETE."+k.Stream+"."+name, settings{}, nil)
	if refusedWith(err, codeConsumerNotFound) {
		return nil
	}
	return err
}

func (k *keeper) drop(ctx context.Context, p *pair) error {
	switch at := p.at(); {
	case p.oldHeld():
		return refuse("the old store is held, so the new servers may have messages that no other has")
	case at == absent:
		return nil
	case at == open:
		return refuse("on the new servers it is open, and programs write to it")
	case p.taken():
		return refuse("on the new servers it has taken messages after number %d", *p.tookOver)
	case at == held:
		if err := k.waited(k.newHeld, "new"); err != nil {
			return err
		}
	}
	err := k.change(ctx, k.To, "STREAM.DELETE."+k.Stream, settings{}, nil)
	if refusedWith(err, codeStreamNotFound) {
		return nil
	}
	return err
}

func (k *keeper) holdOld(ctx context.Context, p *pair) error {
	if p.oldHeld() {
		return nil
	}
	if at := p.at(); at != mirror {
		return refuse("on the new servers it %s, and without a mirror its programs would stand still for nothing", at)
	}
	if err := p.new.Config.permitted(k.Stream, k.API, k.Deliver(k.Stream)); err != nil {
		return err
	}
	next, err := p.old.Config.held()
	if err != nil {
		return refuse("%v", err)
	}
	return k.set(ctx, p, k.Old, "STREAM.UPDATE.", next)
}

func (k *keeper) promote(ctx context.Context, p *pair) error {
	if !p.oldHeld() {
		return refuse("the old store is open, so the mirror would lack what it takes from now on")
	}
	switch at := p.at(); at {
	case absent:
		return refuse("on the new servers it %s", at)
	case open:
		if p.tookOver == nil {
			return refuse("on the new servers it is open, and nothing says since which number")
		}
		return nil
	case mirror:
		if err := p.new.Config.permitted(k.Stream, k.API, k.Deliver(k.Stream)); err != nil {
			return err
		}
		if err := k.waited(k.oldHeld, "old"); err != nil {
			return err
		}
		if lacks, err := k.lacks(ctx, p); err != nil {
			return err
		} else if lacks {
			return later("the mirror is at number %d of %d", p.new.State.LastSeq, p.old.State.LastSeq)
		}
		if err := k.clear(ctx, p); err != nil {
			return err
		}
		next, err := p.theirs()
		if err == nil {
			next, err = next.held()
		}
		if err != nil {
			return refuse("%v", err)
		}
		if err := k.set(ctx, p, k.To, "STREAM.UPDATE.", next); err != nil {
			return err
		}
		if p.at() != held {
			return later("on the new servers it %s, and not held yet", p.at())
		}
	}
	if p.Log {
		for _, term := range logTerms {
			if on, _ := p.new.Config[term].(bool); !on {
				return refuse("the new servers did not take %s", term)
			}
		}
	}
	if p.tookOver != nil {
		return nil
	}
	next, err := p.old.Config.noted(p.new.State.LastSeq)
	if err != nil {
		return refuse("%v", err)
	}
	if err := k.set(ctx, p, k.Old, "STREAM.UPDATE.", next); err != nil {
		return err
	}
	if p.tookOver == nil {
		return later("the old servers did not take the number at which the new store begins")
	}
	return nil
}

func (k *keeper) clear(ctx context.Context, p *pair) error {
	upTo := p.old.State.LastSeq + 1
	gone, messages, err := leftovers(ctx, k.Old, p)
	if err != nil {
		return err
	}
	if messages > fewMessages {
		return refuse("%v", p.stale(messages))
	}
	for _, subject := range gone {
		what := settings{"filter": subject, "seq": upTo}
		if subject == everything {
			what = settings{"seq": upTo}
		}
		if err := k.change(ctx, k.To, "STREAM.PURGE."+k.Stream, what, nil); err != nil {
			return err
		}
	}
	return nil
}

func (k *keeper) place(ctx context.Context, p *pair) error {
	if !p.oldHeld() || p.at() != held {
		return refuse("a reader is set to its place only while both stores are held: on the new servers it %s, and that the old one is held is %v", p.at(), p.oldHeld())
	}
	stand, err := k.makeReaders(ctx)
	if err != nil {
		return err
	}
	for _, r := range stand {
		next := min(r.next(p.old.Config), p.new.State.LastSeq+1)
		if r.Config.text("deliver_policy") == "by_start_sequence" {
			next = max(next, uint64(r.Config.number("opt_start_seq")))
		}
		err := k.change(ctx, k.To, "CONSUMER.RESET."+k.Stream+"."+r.Name, settings{"seq": next}, nil)
		if r.Config.text("deliver_policy") == "by_start_time" && refusedWith(err, codeInvalidReset) {
			continue
		}
		if err != nil {
			return err
		}
	}
	return nil
}

func (k *keeper) open(ctx context.Context, p *pair) error {
	switch at := p.at(); {
	case !p.oldHeld():
		return refuse("the old store is open")
	case at == open:
		return nil
	case at != held:
		return refuse("on the new servers it %s", at)
	case p.tookOver == nil:
		return refuse("nothing says at which number the new store begins, so its switch is not done")
	}
	next, err := p.new.Config.opened()
	if err != nil {
		return refuse("%v", err)
	}
	return k.set(ctx, p, k.To, "STREAM.UPDATE.", next)
}

func (k *keeper) hold(ctx context.Context, p *pair) error {
	switch at := p.at(); {
	case at == held:
		return nil
	case at != open:
		return refuse("on the new servers it %s", at)
	case p.tookOver == nil:
		return refuse("nothing says at which number the new store begins, so nobody could tell its own messages from the old ones")
	}
	if p.taken() {
		if err := k.returning(ctx, p); err != nil {
			return err
		}
	}
	next, err := p.new.Config.held()
	if err == nil {
		next, err = next.noted(*p.tookOver)
	}
	if err != nil {
		return refuse("%v", err)
	}
	return k.set(ctx, p, k.To, "STREAM.UPDATE.", next)
}

func (k *keeper) returning(ctx context.Context, p *pair) error {
	for _, store := range k.Stores {
		old, err := p.old, error(nil)
		if store.Stream != k.Stream {
			old, err = readStream(ctx, k.Old, store.Stream)
		}
		if err != nil {
			return err
		}
		if old != nil && !old.Config.isHeld() {
			return nil
		}
	}
	return refuse("on the new servers it has taken messages after number %d, and no old store is open", *p.tookOver)
}

func (k *keeper) openOld(ctx context.Context, p *pair) error {
	again := p.new != nil && p.new.Config.note() != nil
	switch {
	case !p.oldHeld():
		return nil
	case p.at() == open:
		return refuse("on the new servers it is open")
	case p.taken():
		if err := k.returning(ctx, p); err != nil {
			return err
		}
	case again:
		if err := k.waited(k.newHeld, "new"); err != nil && k.returning(ctx, p) != nil {
			return err
		}
	}
	next, err := p.old.Config.opened()
	if err != nil {
		return refuse("%v", err)
	}
	return k.set(ctx, p, k.Old, "STREAM.UPDATE.", next)
}

func (k *keeper) compare(ctx context.Context, at Asker, n string) (server string, err error) {
	name := compareReader + n
	known := natsgrant.LogCompareReaders()
	if at == k.Old {
		known = known[:1]
	}
	if !slices.Contains(known, name) {
		return "", refuse("there is no reader %s", name)
	}
	if err := k.deleteReader(ctx, at, name); err != nil {
		return "", err
	}
	var made struct {
		Cluster *clusterInfo `json:"cluster"`
	}
	err = k.change(ctx, at, "CONSUMER.CREATE."+k.Stream+"."+name, settings{"stream_name": k.Stream, "config": settings{
		"name": name, "deliver_policy": "all", "ack_policy": "none", "replay_policy": "instant", "num_replicas": 1, "mem_storage": true, "inactive_threshold": int64(2 * placeWait),
	}}, &made)
	if err == nil && made.Cluster != nil {
		server = made.Cluster.Leader
	}
	return server, err
}
