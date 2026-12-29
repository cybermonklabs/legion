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
	readEpoch = `select epoch, coalesce(boot, 0) from leader where project = $1`
	nextEpoch = `insert into leader (project, epoch) values ($1, 1) on conflict (project) do update set epoch = leader.epoch + 1, boot = null returning epoch`
)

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

func (p *Pool) TakeEpoch(ctx context.Context) (Epoch, error) {
	project := p.gate.Project
	if project == "" {
		return Epoch{}, errors.New("platform/pg: a pool with no gate takes no leader epoch")
	}
	ctx = InClass(ctx, ClassBoot)
	conn, release, err := p.AcquireUngated(ctx)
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
	p.epoch.Store(epoch)
	return Epoch{Project: project, Epoch: epoch, Previous: epoch - 1}, nil
}
