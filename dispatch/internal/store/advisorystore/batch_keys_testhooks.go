//go:build testhooks

package advisorystore

import (
	"errors"
	"slices"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
)

type batchKeys map[*pgx.QueuedQuery]*KeyAnswer

func (k batchKeys) none(noTake bool) bool { return noTake && len(k) == 0 }

func (k batchKeys) attemptOf(q *pgx.QueuedQuery, a *attempt) *attempt {
	if answer := k[q]; answer != nil {
		return &answer.attempt
	}
	return a
}

func (k batchKeys) with(takes []*attempt) []*attempt {
	attempts := slices.Clone(takes)
	for _, answer := range k {
		attempts = append(attempts, &answer.attempt)
	}
	return attempts
}

func (k batchKeys) ofPart() partKeys { return partKeys{batchKeys: k} }

type partKeys struct {
	batchKeys
	answers []*KeyAnswer
	timed   bool
	seen    bool
	calls   int
}

func (p *sentPart) probed(queued []*pgx.QueuedQuery) []*pgx.QueuedQuery {
	p.keys.timed = len(p.attempts) > 0
	if !p.keys.timed {
		p.t0Read = true
		queued = queued[1:]
	}
	last := -1
	for i, q := range queued {
		if p.keys.attemptOf(q, p.takes[q]) != nil {
			last = i
		}
		if answer := p.keys.batchKeys[q]; answer != nil {
			answer.part = p
			p.keys.answers = append(p.keys.answers, answer)
		}
	}
	if len(p.keys.answers) == 0 {
		return queued
	}
	sent := make([]*pgx.QueuedQuery, 0, len(queued)+len(p.keys.answers))
	for i, q := range queued {
		if answer := p.keys.batchKeys[q]; answer != nil {
			probe := &pgx.QueuedQuery{SQL: keyProbeSQL, Fn: answer.probe}
			if p.keys.timed {
				probe.SQL = clockSQL
			}
			sent = append(sent, probe)
		} else if i <= last && q.Fn != nil {
			fn := q.Fn
			q.Fn = func(results pgx.BatchResults) error {
				p.called()
				return fn(results)
			}
		}
		sent = append(sent, q)
	}
	return sent
}

func (p *sentPart) called() {
	if p != nil {
		p.keys.calls++
	}
}

func (p *sentPart) met(err error, rows pgx.Rows) {
	if err == nil && rows != nil {
		err = rows.Err()
	}
	if p != nil && err != nil {
		p.keys.seen = true
	}
}

func (k *partKeys) named(locks []string) []string {
	for _, answer := range k.answers {
		locks = append(locks, answer.statement.row.Name)
	}
	return locks
}

func (k *partKeys) results(results pgx.BatchResults) pgx.BatchResults {
	if len(k.answers) == 0 {
		return results
	}
	return &keyResults{results, k.answers}
}

type keyResults struct {
	pgx.BatchResults
	answers []*KeyAnswer
}

var errKeysReadByClose = errors.New("advisorystore: the results of a part that holds a statement over keys are read only by Close")

func (*keyResults) Exec() (pgconn.CommandTag, error) {
	return pgconn.CommandTag{}, errKeysReadByClose
}

func (*keyResults) Query() (pgx.Rows, error) {
	return failedRows{errKeysReadByClose}, errKeysReadByClose
}

func (*keyResults) QueryRow() pgx.Row { return failedRows{errKeysReadByClose} }

func (r *keyResults) Close() error {
	err := r.BatchResults.Close()
	for _, answer := range r.answers {
		if answer.outcome == keyUnanswered {
			answer.unrun(err)
		}
		answer.attempt.abandon()
	}
	return err
}

type attemptKeys struct{ answer *KeyAnswer }

func (k attemptKeys) grants(key string, granted bool) bool {
	if k.answer == nil {
		return granted
	}
	return k.answer.grants(key)
}

func (k attemptKeys) mode(place int, mode Mode) Mode {
	if k.answer == nil {
		return mode
	}
	return k.answer.statement.modes[place]
}

func ownKeyRewriter(arg any, own bool) bool {
	_, ofKeys := arg.(*keyRewriter)
	return own || ofKeys
}
