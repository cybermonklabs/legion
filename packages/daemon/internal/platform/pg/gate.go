package pg

import (
	"context"
	"errors"
	"fmt"

	"github.com/jackc/pgx/v5"
)

type Gate struct {
	Project string
	Deposed func(*DeposedError)
}

func WithGate(gate Gate) Option {
	return func(o *options) { o.gate = gate }
}

func (p *Pool) GateProject() string { return p.gate.Project }

type Epoch struct {
	Project         string
	Epoch, Previous int64
}

type DeposedError struct {
	Project                        string
	Epoch, StoredEpoch, StoredBoot int64
}

func (e *DeposedError) Error() string {
	return fmt.Sprintf("%v: project %s, this pool's epoch %d, the stored epoch %d", ErrDeposed, e.Project, e.Epoch, e.StoredEpoch)
}

func (e *DeposedError) Is(target error) bool { return target == ErrDeposed }

var (
	ErrDeposed     = errors.New("platform/pg: another boot of this project took a newer leader epoch")
	ErrNoEpoch     = errors.New("platform/pg: this pool has taken no leader epoch, so it sends no write")
	ErrIsolation   = errors.New("platform/pg: a write transaction runs at read committed")
	ErrOptionsText = errors.New("platform/pg: a transaction on the daemon's database names only pgx's isolation, access and deferrable constants, and no BEGIN or COMMIT text")
)

const (
	readEpoch      = `select epoch, coalesce(boot, 0) from leader where project = $1`
	epochMove      = `epoch = leader.epoch + 1, boot = null`
	nextEpoch      = `insert into leader (project, epoch) values ($1, 1) on conflict (project) do update set ` + epochMove + ` returning epoch`
	admitEpochTake = `select set_config('legion.leader_admission', $1, true)`
)

// LeaderAdmissionContract is the value a transaction sets legion.leader_admission to before it
// writes a leader epoch. The leader_admission trigger of migration 20261227053450 refuses an epoch
// write whose transaction set any other value or holds no migration lock, so a daemon that does
// not keep the upgrade repair's records takes no epoch.
const LeaderAdmissionContract = "legion-upgrade-repair-1"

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

func (p *Pool) admitWrite(options pgx.TxOptions) error {
	if isolation(options) != pgx.ReadCommitted {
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

func (p *Pool) depose(e *DeposedError) *DeposedError {
	if !p.deposed.CompareAndSwap(nil, e) {
		return p.deposed.Load()
	}
	if p.gate.Deposed != nil {
		p.gate.Deposed(e)
	}
	return e
}

// TakeEpoch takes this pool's project's next leader epoch in a transaction of its own and, once
// that transaction commits, publishes it to the pool's writes.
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
	defer func() { _ = tx.Rollback(ending) }()
	epoch, err := TakeEpochTx(ctx, tx, project)
	if err != nil {
		return Epoch{}, err
	}
	if err := tx.Commit(ending); err != nil {
		return Epoch{}, fmt.Errorf("commit the leader epoch of %s: %w", project, err)
	}
	p.PublishEpoch(epoch)
	return Epoch{Project: project, Epoch: epoch, Previous: epoch - 1}, nil
}

// TakeEpochTx writes project's next leader epoch on the caller's transaction and returns it. It
// takes the migration lock, so it waits behind a running migration, sets the admission contract,
// and takes the project's leader key exclusively, which waits out every open gated write of the
// project. The caller publishes the epoch with PublishEpoch only after its commit succeeded.
func TakeEpochTx(ctx context.Context, tx Querier, project string) (int64, error) {
	if err := AdmitLeaderWrites(ctx, tx); err != nil {
		return 0, fmt.Errorf("admit the leader epoch of %s: %w", project, err)
	}
	if err := takeLock(ctx, tx, KeyLeader, project); err != nil {
		return 0, fmt.Errorf("take the leader gate of %s: %w", project, err)
	}
	var epoch int64
	if err := tx.QueryRow(ctx, nextEpoch, project).Scan(&epoch); err != nil {
		return 0, fmt.Errorf("take the leader epoch of %s: %w", project, err)
	}
	return epoch, nil
}

// PublishEpoch makes epoch the one this pool's writes read their project's leader row against.
func (p *Pool) PublishEpoch(epoch int64) {
	p.epoch.Store(epoch)
}

// ReadEpoch reads project's stored leader epoch on q, and 0 when project has no leader row.
func ReadEpoch(ctx context.Context, q Querier, project string) (int64, error) {
	var epoch, boot int64
	switch err := q.QueryRow(ctx, readEpoch, project).Scan(&epoch, &boot); {
	case errors.Is(err, pgx.ErrNoRows):
		return 0, nil
	case err != nil:
		return 0, fmt.Errorf("read the leader epoch of %s: %w", project, err)
	}
	return epoch, nil
}
