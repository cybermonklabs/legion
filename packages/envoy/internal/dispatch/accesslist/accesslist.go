// Package accesslist keeps the numbered list of who may see which project, which the services beside
// Dispatch follow (accesswire). A Keeper reads the list by Dispatch's own rule, gives each new one a
// number, answers a follower's question with it, and keeps the newest one outside Dispatch's database,
// signed. That copy does not undo a restore of the database: the next change gives the restored access
// a higher number, and a follower takes it.
//
// It is the only writer of access_lists, and the only one that takes rows from access_list_changes. No
// write of access raises a number: it leaves a note there (access.NoteChange, and a trigger for every
// other statement), and the next pass of any server gives the change its number.
package accesslist

import (
	"cmp"
	"context"
	"crypto/ecdsa"
	"errors"
	"fmt"
	"log/slog"
	"sync"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/accesswire"
	"github.com/sjawhar/envoy/envoybus"
	"github.com/sjawhar/envoy/internal/dispatch/duty"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/advisorystore"
	"github.com/sjawhar/envoy/pace"
)

// Interval is the longest a Keeper waits between two passes with no wake and no question.
const Interval = 5 * time.Second

const (
	tryGap      = 25 * time.Millisecond
	passTimeout = 30 * time.Second
)

type waits struct {
	gap, lists, pass, read, write time.Duration
}

var defaultWaits = waits{
	gap:   200 * time.Millisecond,
	lists: time.Second,
	pass:  2 * time.Second,
	read:  500 * time.Millisecond,
	write: time.Second,
}

var (
	// ErrLocked says that no number could be given out, since a transaction that writes an owner, an
	// access list or a group is open for longer than a pass waits.
	ErrLocked = errors.New("a transaction that changes who may see a project is still open")
	// ErrNotKept says that this Dispatch keeps no list, for the reason that is wrapped with it.
	ErrNotKept = errors.New("this Dispatch keeps no access list")
	// ErrPassHeld says that another server's pass took longer than this one waits for it.
	ErrPassHeld = errors.New("another server's pass over the access list has not ended")
	// ErrStopped says that this server stops, so no pass of it answers the question.
	ErrStopped = errors.New("this server is stopping")
)

// Config is what a Keeper works with. Key signs, and a list outside also counts as Dispatch's own under
// one of OldKeys.
type Config struct {
	DB      *store.Pool
	Outside *envoybus.AccessList
	Key     *ecdsa.PrivateKey
	OldKeys []*ecdsa.PublicKey
	Logger  *slog.Logger
}

// Keeper runs the passes of one server and answers the followers' questions. Every Dispatch process
// runs one, with no lease: the database's locks order their passes.
type Keeper struct {
	config    Config
	notKept   error
	signature signature
	waits     waits
	poke      chan struct{}
	stopped   chan struct{}

	mu    sync.Mutex
	asked []chan<- numbering

	state  state
	repeat pace.Repeat
	behind pace.Repeat
}

type numbering struct {
	list numbered
	err  error
}

// New answers a Keeper whose passes Run runs.
func New(config Config) (*Keeper, error) {
	signature, err := newSignature(config.Key, config.OldKeys)
	if err != nil {
		return nil, err
	}
	return &Keeper{config: config, signature: signature, waits: defaultWaits, poke: make(chan struct{}, 1), stopped: make(chan struct{})}, nil
}

// Without answers the Keeper of a Dispatch that keeps no list, since reason holds.
func Without(reason error) *Keeper {
	return &Keeper{notKept: fmt.Errorf("%w: %w", ErrNotKept, reason)}
}

// Kept answers nil where this Dispatch numbers the list and keeps it outside its database, and else an
// ErrNotKept with the reason. It says how the server is set up, not whether NATS answers now.
func (k *Keeper) Kept() error { return k.notKept }

// Run runs passes until ctx ends: one at once, one for each question and each wake, which is signalled
// when access changes, and one each Interval.
func (k *Keeper) Run(ctx context.Context, wake <-chan struct{}) {
	defer close(k.stopped)
	duty.RunWoken(ctx, duty.WokenLoop{
		Wake:   duty.MergeWakes(ctx, wake, k.poke),
		MinGap: k.waits.gap,
		Pass: func(ctx context.Context) time.Time {
			if errors.Is(k.pass(ctx), ErrLocked) {
				return time.Now()
			}
			return time.Now().Add(Interval)
		},
	})
}

// Answer answers a follower's question by a pass that begins after the question has arrived. Questions
// that wait together share one.
func (k *Keeper) Answer(ctx context.Context, question accesswire.Question) (accesswire.Answer, error) {
	if k.notKept != nil {
		return accesswire.Answer{}, k.notKept
	}
	reply := make(chan numbering, 1)
	k.mu.Lock()
	k.asked = append(k.asked, reply)
	k.mu.Unlock()
	select {
	case k.poke <- struct{}{}:
	default:
	}
	select {
	case <-ctx.Done():
		return accesswire.Answer{}, ctx.Err()
	case <-k.stopped:
		return accesswire.Answer{}, ErrStopped
	case answered := <-reply:
		if answered.err != nil {
			return accesswire.Answer{}, answered.err
		}
		return k.signature.signer.Answer(question, answered.list.number, answered.list.body, accesswire.MaxWait)
	}
}

func (k *Keeper) pass(ctx context.Context) error {
	ctx, cancel := context.WithTimeout(ctx, passTimeout)
	defer cancel()
	k.mu.Lock()
	asked := k.asked
	k.asked = nil
	k.mu.Unlock()

	now, err := readDatabase(ctx, k.config.DB, outside{})
	switch {
	case err != nil:
		refuse(ctx, asked, err)
	case now.owesNumber():
		now, err = k.renew(ctx, now, asked)
	default:
		answer(asked, numbering{list: now.newest})
		now, err = k.keep(ctx, now)
	}
	k.report(ctx, now, err)
	return err
}

func (k *Keeper) keep(ctx context.Context, now database) (database, error) {
	stands, err := k.readOutside(ctx)
	switch {
	case err != nil:
		return now, err
	case stands.holds(now.newest):
		return now, markStored(ctx, k.config.DB, now.newest)
	}
	return k.renew(ctx, now, nil)
}

func answer(asked []chan<- numbering, with numbering) {
	for _, reply := range asked {
		reply <- with
	}
}

func refuse(ctx context.Context, asked []chan<- numbering, err error) {
	if errors.Is(ctx.Err(), context.Canceled) {
		err = ErrStopped
	}
	answer(asked, numbering{err: err})
}

func (k *Keeper) renew(ctx context.Context, now database, asked []chan<- numbering) (database, error) {
	err := pgx.BeginFunc(ctx, k.config.DB, func(tx pgx.Tx) error {
		held, err := try(ctx, tx, advisorystore.TryAccessListPass(), k.waits.pass)
		if err == nil && !held {
			err = ErrPassHeld
		}
		if err != nil {
			return err
		}
		stands, unread := k.readOutside(ctx)
		numbered, err := k.number(ctx, stands)
		if err != nil {
			return err
		}
		now = numbered
		answer(asked, numbering{list: now.newest})
		asked = nil
		switch {
		case unread != nil:
			return unread
		case !stands.absent() && !now.knowsOutside:
			return unknownError{stands}
		case !stands.holds(now.newest):
			if err := k.replaceOutside(ctx, tx, stands, now.newest); err != nil {
				return err
			}
		}
		return markStored(ctx, tx, now.newest)
	})
	refuse(ctx, asked, err)
	return now, err
}

func (k *Keeper) number(ctx context.Context, stands outside) (database, error) {
	var now database
	err := pgx.BeginFunc(ctx, k.config.DB, func(tx pgx.Tx) error {
		held, err := try(ctx, tx, advisorystore.TryAccessLists(), k.waits.lists)
		if err == nil && !held {
			err = ErrLocked
		}
		if err != nil {
			return err
		}
		if now, err = readDatabase(ctx, tx, stands); err != nil || !now.owesNumber() {
			return err
		}
		now.newest, err = giveNumber(ctx, tx, now, stands)
		return err
	})
	return now, err
}

func try(ctx context.Context, tx pgx.Tx, take advisorystore.Take, wait time.Duration) (bool, error) {
	if _, err := tx.Exec(ctx, `select access_list_bound_idle()`); err != nil {
		return false, fmt.Errorf("bound the pass's transaction: %w", err)
	}
	for end := time.Now().Add(wait); ; {
		held, err := take.Try(ctx, tx)
		if err != nil {
			return false, fmt.Errorf("take a lock of the access list: %w", err)
		}
		if held || time.Now().After(end) {
			return held, nil
		}
		select {
		case <-ctx.Done():
			return false, ctx.Err()
		case <-time.After(tryGap):
		}
	}
}

func (k *Keeper) logger() *slog.Logger { return cmp.Or(k.config.Logger, slog.Default()) }
