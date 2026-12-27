package sessionlog

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"path"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/sjawhar/legion/daemon/internal/agentsession/event"
	"github.com/sjawhar/legion/daemon/internal/platform/pg"
)

// Placement is where a registered incarnation ran, as it registered itself.
type Placement struct {
	HostRef     string
	RecordDirID uuid.UUID
	Pod         *PodPlacement
}

// DirectoryRetirement is a workspace directory a taker is removing.
type DirectoryRetirement struct {
	ID        int64
	Host      string
	Directory string
	Taker     event.Actor
	StartedAt time.Time
}

// IncarnationPlacement answers where one incarnation of an executor registered itself, so a
// caller can ask its platform whether that pod or host is gone before it asks for a fence.
func (l *PG) IncarnationPlacement(ctx context.Context, executorID string, incarnation uuid.UUID) (Placement, error) {
	var p Placement
	var recordDir *uuid.UUID
	var namespace, name, container *string
	err := l.pool.Read(ctx, pg.ReadCommitted, func(ctx context.Context, tx pg.Tx) error {
		return tx.QueryRow(ctx, pg.Read(`select host_ref, record_dir_id, pod_namespace, pod_name, container_name
			from executor_incarnations where executor_id = $1 and incarnation = $2`,
			executorID, incarnation)).Scan(&p.HostRef, &recordDir, &namespace, &name, &container)
	})
	if errors.Is(err, pgx.ErrNoRows) {
		return Placement{}, ErrNoExecutor
	}
	if err != nil {
		return Placement{}, fmt.Errorf("sessionlog: read the placement of %s/%s: %w", executorID, incarnation, err)
	}
	if recordDir != nil {
		p.RecordDirID = *recordDir
	}
	if namespace != nil && name != nil {
		p.Pod = &PodPlacement{Namespace: *namespace, Name: *name}
		if container != nil {
			p.Pod.Container = *container
		}
	}
	return p, nil
}

// FinalState answers the final object recorded for a pod UID, or nil when none is recorded.
func (l *PG) FinalState(ctx context.Context, uid string) (json.RawMessage, error) {
	var object []byte
	err := l.pool.Read(ctx, pg.ReadCommitted, func(ctx context.Context, tx pg.Tx) error {
		return tx.QueryRow(ctx, pg.Read(`select object from pod_final_states where pod_uid = $1`, uid)).Scan(&object)
	})
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("sessionlog: read the final state of %s: %w", uid, err)
	}
	return object, nil
}

// RetireDirectory starts the removal of a workspace directory. It is refused while any session
// claims an overlapping directory, and while an overlapping retirement is unfinished.
func (l *PG) RetireDirectory(ctx context.Context, taker event.Actor, host, dir string) (int64, error) {
	if err := operatorOrPerson(taker); err != nil {
		return 0, err
	}
	// An overlap is compared as text, so a relative or unclean path could hide a real claim.
	if !path.IsAbs(dir) || path.Clean(dir) != dir {
		return 0, fmt.Errorf("%w: %q is not an absolute clean directory", ErrWriter, dir)
	}
	var id int64
	err := l.pool.Write(ctx, func(ctx context.Context, tx pg.Tx) error {
		return tx.QueryRow(ctx, pg.Write(`select public.agentsession_retire_directory($1, $2, $3)`,
			host, dir, taker.String())).Scan(&id)
	})
	if err != nil {
		return 0, fmt.Errorf("sessionlog: retire %s on %s: %w", dir, host, retirementError(err))
	}
	return id, nil
}

// FinishRetire ends a retirement, only for the taker that started it.
func (l *PG) FinishRetire(ctx context.Context, taker event.Actor, id int64, removed bool) error {
	if err := operatorOrPerson(taker); err != nil {
		return err
	}
	var found bool
	err := l.pool.Write(ctx, func(ctx context.Context, tx pg.Tx) error {
		if err := tx.QueryRow(ctx, pg.Write(`select public.agentsession_finish_retire($1, $2, $3)`,
			id, removed, taker.String())).Scan(&found); err != nil {
			return err
		}
		if !found {
			return ErrNoSession
		}
		return nil
	})
	if err != nil {
		return fmt.Errorf("sessionlog: finish retirement %d: %w", id, retirementError(err))
	}
	return nil
}

// OpenRetirements lists the unfinished retirements of a host with the taker each belongs to.
func (l *PG) OpenRetirements(ctx context.Context, host string) ([]DirectoryRetirement, error) {
	var open []DirectoryRetirement
	err := l.pool.Read(ctx, pg.ReadCommitted, func(ctx context.Context, tx pg.Tx) error {
		open = nil
		rows, err := tx.Query(ctx, pg.Read(`select id, host, directory, taker, started_at
			from directory_retirements where host = $1 and ended_at is null order by id`, host))
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var r DirectoryRetirement
			var taker string
			if err := rows.Scan(&r.ID, &r.Host, &r.Directory, &taker, &r.StartedAt); err != nil {
				return err
			}
			if r.Taker, err = event.ParseActor(taker); err != nil {
				return fmt.Errorf("%w: retirement taker %q: %w", ErrHistory, taker, err)
			}
			open = append(open, r)
		}
		return rows.Err()
	})
	if err != nil {
		return nil, fmt.Errorf("sessionlog: read the retirements of %s: %w", host, err)
	}
	return open, nil
}

// operatorOrPerson refuses a session as a taker: a directory is retired by the people and
// services that operate the host, never by the work running on it.
func operatorOrPerson(taker event.Actor) error {
	switch taker.Kind {
	case event.ActorPerson, event.ActorService:
		if taker.ID != "" {
			return nil
		}
	}
	return fmt.Errorf("%w: %s may not retire a directory", ErrForbidden, taker)
}

func retirementError(err error) error {
	var db *pgconn.PgError
	if errors.As(err, &db) {
		switch db.Code {
		case "P1009":
			return fmt.Errorf("%s: %w", db.Message, ErrDirectoryRetiring)
		case "P1018":
			return fmt.Errorf("%s: %w", db.Message, ErrBusy)
		case "P1019":
			return fmt.Errorf("%s: %w", db.Message, ErrForbidden)
		}
	}
	if strings.Contains(err.Error(), "permission denied") {
		return fmt.Errorf("%w: %w", ErrForbidden, err)
	}
	return err
}
