package intake

import (
	"context"
	"errors"
	"math"
	"os"

	"github.com/jackc/pgx/v5"
	"github.com/nats-io/nats.go/jetstream"
	"github.com/sjawhar/envoy/consumernames"
	"github.com/sjawhar/envoy/listenerwire"
	"github.com/sjawhar/legion/daemon/internal/store"
)

var errWakeTrustFreshSupersession = errors.New("wake trust supersession requires fixed consumer names")

func readWakeTrustFile(path string) (*listenerwire.WakeTrustRecord, error) {
	file, err := os.Open(path)
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	defer file.Close()
	record, err := listenerwire.ReadWakeTrustRecord(file)
	if err != nil {
		return nil, err
	}
	return &record, nil
}

func validateWakeTrust(r listenerwire.WakeTrustRecord, project string, info *jetstream.StreamInfo) error {
	switch {
	case r.Project != project || r.Stream != notificationStream || r.Stream != info.Config.Name:
		return errors.New("wake trust record names another project or stream")
	case r.StreamID == "" || r.StreamID != consumernames.StreamIdentity(info):
		return errors.New("wake trust record does not name the current stream identity")
	case r.Sequence >= math.MaxInt64 || r.Sequence > info.State.LastSeq:
		return errors.New("wake trust boundary is beyond the current stream")
	}
	_, err := listenerwire.ProjectWakeSubject(project, r.Private)
	return err
}

type wakeTrustLookup struct {
	record        listenerwire.WakeTrustRecord
	rejectedMount error
}

func wakeTrustFor(ctx context.Context, pool store.TxPool, project, file string, info *jetstream.StreamInfo, fixed, startup bool) (wakeTrustLookup, error) {
	input, mountErr := readWakeTrustFile(file)
	if mountErr == nil && input != nil {
		mountErr = validateWakeTrust(*input, project, info)
		if !fixed && input.RecordGeneration > 1 {
			mountErr = errWakeTrustFreshSupersession
		}
	}
	if mountErr != nil {
		input = nil
	}
	id := consumernames.StreamIdentity(info)
	var lookup wakeTrustLookup
	err := store.Transact(ctx, pool, func(ctx context.Context, tx pgx.Tx) error {
		if input != nil && input.RecordGeneration == 1 {
			if _, err := tx.Exec(ctx, `insert into wake_trust (project, stream_id, boundary, private)
				values ($1, $2, $3, $4) on conflict (project, stream_id) do nothing`,
				project, id, int64(input.Sequence), input.Private); err != nil {
				return err
			}
		}
		committed, err := readCommittedWakeTrust(ctx, tx, project, id, input != nil)
		if errors.Is(err, pgx.ErrNoRows) && input != nil && input.RecordGeneration > 1 {
			return errors.New("wake trust supersedes has no committed record for this stream")
		}
		if err != nil {
			return err
		}
		if !fixed && committed.RecordGeneration > 1 {
			return errWakeTrustFreshSupersession
		}
		if input != nil && !sameWakeTrustRecord(committed, *input) {
			mountErr = checkWakeTrustSupersession(committed, *input)
			if mountErr == nil && !startup {
				mountErr = errors.New("wake trust supersession requires a daemon restart")
			}
			if mountErr == nil {
				if err := replaceWakeTrust(ctx, tx, *input); err != nil {
					return err
				}
				committed = *input
			}
		}
		if err := validateWakeTrust(committed, project, info); err != nil {
			return errors.Join(mountErr, err)
		}
		lookup = wakeTrustLookup{record: committed, rejectedMount: mountErr}
		return nil
	})
	if errors.Is(err, pgx.ErrNoRows) && mountErr != nil {
		return wakeTrustLookup{}, mountErr
	}
	if err != nil {
		return wakeTrustLookup{}, err
	}
	return lookup, nil
}
