package pg

import (
	"context"
	"errors"
	"fmt"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/lockobserve"
)

// Gate is a pool's leader gate: the project whose leader epoch each write of the pool holds, and
// the function the pool calls once when a write finds that another boot of the project took a
// newer epoch. The zero Gate is no gate: such a pool takes no epoch and sends no gate statement.
type Gate struct {
	Project string
	Deposed func(*DeposedError)
}

// WithGate gives the pool the leader gate of gate.Project. A gated pool refuses each write
// transaction before its take (TakeEpoch) with ErrNoEpoch, and each write's opening batch takes
// the gate's shared lock and reads the project's epoch.
func WithGate(gate Gate) Option {
	return func(o *options) { o.gate = gate }
}

// Epoch is the leader epoch a take gave its project, and the epoch before it, 0 for the first.
type Epoch struct {
	Project         string
	Epoch, Previous int64
}

// DeposedError is a write that read another epoch than its pool's: another boot of the project
// took a newer one. StoredBoot is the stored row's boot, 0 where it has none.
type DeposedError struct {
	Project                        string
	Epoch, StoredEpoch, StoredBoot int64
}

func (e *DeposedError) Error() string {
	return fmt.Sprintf("%v: project %s, this pool's epoch %d, the stored epoch %d", ErrDeposed, e.Project, e.Epoch, e.StoredEpoch)
}

// Is makes a DeposedError ErrDeposed to errors.Is.
func (e *DeposedError) Is(target error) bool { return target == ErrDeposed }

var (
	// ErrDeposed is a write of a pool whose project another boot took a newer leader epoch of.
	ErrDeposed = errors.New("platform/pg: another boot of this project took a newer leader epoch")
	// ErrNoEpoch is a write of a gated pool before its take (TakeEpoch).
	ErrNoEpoch = errors.New("platform/pg: this pool has taken no leader epoch, so it sends no write")
	// ErrIsolation is a write transaction asked for at another level than READ COMMITTED.
	ErrIsolation = errors.New("platform/pg: a write transaction runs at read committed")
	// ErrOptionsText is a transaction on the daemon's database whose options carry SQL text of their
	// own, which pgx would send as given: a BeginQuery or a CommitQuery, or an IsoLevel, AccessMode or
	// DeferrableMode that is not one of pgx's constants (refuseOptionsText).
	ErrOptionsText = errors.New("platform/pg: a transaction on the daemon's database names only pgx's isolation, access and deferrable constants, and no BEGIN or COMMIT text")
)

const (
	// readEpoch reads the project's epoch in a write's opening batch, after the gate's shared lock.
	readEpoch = `select epoch, coalesce(boot, 0) from leader where project = $1`
	// nextEpoch is the take's write: the first take of a project gives epoch 1, each later one more.
	nextEpoch = `insert into leader (project, epoch) values ($1, 1) on conflict (project) do update set epoch = leader.epoch + 1, boot = null returning epoch`
)

// refuseOptionsText refuses options that carry SQL text pgx would send as given (ErrOptionsText): a
// BeginQuery, sent in place of the BEGIN pgx builds from the other fields; a CommitQuery, sent in
// place of COMMIT; and an IsoLevel, AccessMode or DeferrableMode that is not empty or one of pgx's
// constants, each written into that BEGIN as given. Any of them can open a read-only transaction
// read-write, or run a statement after the COMMIT, past the leader gate. admitBegin and
// Conn.BeginTx call it before anything else. SessionStoreConn.BeginTx does not: the session
// database's client sends its whole opening as a BeginQuery, and that database holds no project's
// data.
func refuseOptionsText(options pgx.TxOptions) error {
	switch {
	case options.BeginQuery != "":
		return fmt.Errorf("%w: BeginQuery %q", ErrOptionsText, options.BeginQuery)
	case options.CommitQuery != "":
		return fmt.Errorf("%w: CommitQuery %q", ErrOptionsText, options.CommitQuery)
	}
	switch options.IsoLevel {
	case "", pgx.Serializable, pgx.RepeatableRead, pgx.ReadCommitted, pgx.ReadUncommitted:
	default:
		return fmt.Errorf("%w: IsoLevel %q", ErrOptionsText, options.IsoLevel)
	}
	switch options.AccessMode {
	case "", pgx.ReadOnly, pgx.ReadWrite:
	default:
		return fmt.Errorf("%w: AccessMode %q", ErrOptionsText, options.AccessMode)
	}
	switch options.DeferrableMode {
	case "", pgx.Deferrable, pgx.NotDeferrable:
	default:
		return fmt.Errorf("%w: DeferrableMode %q", ErrOptionsText, options.DeferrableMode)
	}
	return nil
}

// admitWrite refuses a write transaction before anything is sent: one at another level than READ
// COMMITTED, and on a gated pool one before the take or after a deposal. admitBegin refuses options
// that carry SQL text first (refuseOptionsText).
func (p *Pool) admitWrite(options pgx.TxOptions) error {
	if options.IsoLevel != "" && options.IsoLevel != pgx.ReadCommitted {
		return fmt.Errorf("%w: %s was asked for", ErrIsolation, options.IsoLevel)
	}
	if p.gate.Project == "" {
		return nil
	}
	if deposed := p.deposed.Load(); deposed != nil {
		return deposed
	}
	if p.epoch.Load() == 0 {
		return ErrNoEpoch
	}
	return nil
}

// depose records the deposal e found, calls the gate's Deposed once with the first one, and
// returns that first one: from it on, the pool refuses each write (admitWrite).
func (p *Pool) depose(e *DeposedError) *DeposedError {
	if !p.deposed.CompareAndSwap(nil, e) {
		return p.deposed.Load()
	}
	if p.gate.Deposed != nil {
		p.gate.Deposed(e)
	}
	return e
}

// TakeEpoch takes the next leader epoch of the pool's project in one transaction of class boot,
// which writes without the gate: it takes the gate's key exclusively, so it waits for each open
// write of the project (each holds the key shared to its end), and a write that asks for the key
// after it waits behind it. It then writes the next epoch, and once it commits the pool's writes
// hold that epoch. The caller bounds the wait with ctx.
func (p *Pool) TakeEpoch(ctx context.Context) (Epoch, error) {
	project := p.gate.Project
	if project == "" {
		return Epoch{}, errors.New("platform/pg: a pool with no gate takes no leader epoch")
	}
	ctx = InClass(ctx, ClassBoot)
	conn, release, err := p.Acquire(ctx)
	if err != nil {
		return Epoch{}, fmt.Errorf("take the leader epoch of %s: %w", project, err)
	}
	defer release()
	defer conn.Release()
	tx, err := conn.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.ReadCommitted})
	if err != nil {
		return Epoch{}, fmt.Errorf("take the leader epoch of %s: %w", project, err)
	}
	ending, stop := commitContext(ctx)
	defer stop()
	locks := lockobserve.NewScope(p.lockObserver)
	ctx = lockobserve.WithScope(ctx, locks)
	defer locks.EndFrom(0)
	defer func() { _ = tx.Rollback(ending) }()
	if err := TakeLock(ctx, tx, KeyLeader, project); err != nil {
		return Epoch{}, fmt.Errorf("take the leader gate of %s: %w", project, err)
	}
	var epoch int64
	if err := tx.QueryRow(ctx, nextEpoch, project).Scan(&epoch); err != nil {
		return Epoch{}, fmt.Errorf("take the leader epoch of %s: %w", project, err)
	}
	if err := tx.Commit(ending); err != nil {
		return Epoch{}, fmt.Errorf("commit the leader epoch of %s: %w", project, err)
	}
	locks.EndFrom(0)
	p.epoch.Store(epoch)
	return Epoch{Project: project, Epoch: epoch, Previous: epoch - 1}, nil
}
