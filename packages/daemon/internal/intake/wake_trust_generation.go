package intake

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"

	"github.com/jackc/pgx/v5"
	"github.com/sjawhar/envoy/listenerwire"
)

func readCommittedWakeTrust(ctx context.Context, tx pgx.Tx, project, streamID string, lock bool) (listenerwire.WakeTrustRecord, error) {
	record := listenerwire.WakeTrustRecord{Project: project, Stream: notificationStream, StreamID: streamID}
	query := `select boundary, private, record_generation, supersedes from wake_trust where project = $1 and stream_id = $2`
	if lock {
		query += ` for update`
	}
	var supersedes []byte
	if err := tx.QueryRow(ctx, query, project, streamID).Scan(&record.Sequence, &record.Private, &record.RecordGeneration, &supersedes); err != nil {
		return listenerwire.WakeTrustRecord{}, err
	}
	if len(supersedes) != 0 {
		if err := json.Unmarshal(supersedes, &record.Supersedes); err != nil {
			return listenerwire.WakeTrustRecord{}, fmt.Errorf("decode committed wake trust observation: %w", err)
		}
	}
	return record, nil
}

func sameWakeTrustRecord(a, b listenerwire.WakeTrustRecord) bool {
	if a.Project != b.Project || a.Stream != b.Stream || a.StreamID != b.StreamID || a.Sequence != b.Sequence ||
		a.Private != b.Private || a.RecordGeneration != b.RecordGeneration {
		return false
	}
	p, q := a.Supersedes, b.Supersedes
	if p == nil || q == nil {
		return p == q
	}
	return p.Generation == q.Generation && p.BoundarySeq == q.BoundarySeq && p.ObservedLastSeq == q.ObservedLastSeq &&
		p.ReadAt.Equal(q.ReadAt) && p.Reason == q.Reason
}

func checkWakeTrustSupersession(committed, next listenerwire.WakeTrustRecord) error {
	switch {
	case next.RecordGeneration < committed.RecordGeneration:
		return errors.New("wake trust record generation is older than the committed generation")
	case next.RecordGeneration == committed.RecordGeneration:
		return errors.New("wake trust record differs from the committed record")
	case next.RecordGeneration-committed.RecordGeneration != 1:
		return errors.New("wake trust record generation skips the next generation")
	case committed.RecordGeneration != 1:
		return errors.New("wake trust supports only one supersession, from generation 1 to generation 2")
	case next.Supersedes == nil || next.Supersedes.Generation != committed.RecordGeneration || next.Supersedes.BoundarySeq != committed.Sequence:
		return errors.New("wake trust supersedes does not match the committed record")
	case next.Supersedes.ObservedLastSeq >= committed.Sequence || next.Supersedes.ObservedLastSeq != next.Sequence:
		return errors.New("wake trust supersedes does not record a rollback below the committed boundary")
	case next.Private != committed.Private:
		return errors.New("wake trust supersession cannot change the project wake subject")
	}
	return nil
}

// replaceWakeTrust runs with the current row locked. The same transaction preserves its audit
// history and discards the project reader's checkpoints from the superseded stream sequence space.
func replaceWakeTrust(ctx context.Context, tx pgx.Tx, next listenerwire.WakeTrustRecord) error {
	if _, err := tx.Exec(ctx, `insert into wake_trust_history
		(project, stream_id, boundary, private, record_generation, supersedes)
		select project, stream_id, boundary, private, record_generation, supersedes
		from wake_trust where project = $1 and stream_id = $2`, next.Project, next.StreamID); err != nil {
		return fmt.Errorf("archive superseded wake trust record: %w", err)
	}
	if _, err := tx.Exec(ctx, `update wake_trust set boundary = $3, record_generation = $4, supersedes = $5
		where project = $1 and stream_id = $2`, next.Project, next.StreamID,
		int64(next.Sequence), next.RecordGeneration, next.Supersedes); err != nil {
		return fmt.Errorf("commit the replacement wake trust boundary: %w", err)
	}
	name := projectWakeConsumerName(next.Project)
	if _, err := tx.Exec(ctx, `delete from wake_ack_floors where consumer = $1 and stream_id = $2`, name, next.StreamID); err != nil {
		return fmt.Errorf("discard the superseded project wake floor: %w", err)
	}
	if _, err := tx.Exec(ctx, `delete from consumer_positions where consumer = $1`, name); err != nil {
		return fmt.Errorf("discard the superseded project wake position: %w", err)
	}
	return nil
}
