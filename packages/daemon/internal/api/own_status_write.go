package api

import (
	"context"
	"errors"
	"fmt"
	"strings"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
)

type ownWriteUnsettled struct{ err error }

func (e *ownWriteUnsettled) Error() string { return e.err.Error() }

func (e *ownWriteUnsettled) Unwrap() error { return e.err }

// sendOwnWrite keeps the write's row when Dispatch's answer does not settle whether it landed.
func (s *server) sendOwnWrite(ctx context.Context, reading dispatch.Issue, write record.OwnWriteAsker) (dispatch.Issue, error) {
	var written dispatch.Issue
	err := intake.WriteOwnStatus(ctx, s.pool, s.records, intake.OwnWrite{Asker: write, RetakesSameWrite: true, DropFailed: s.ownWriteDropFailed,
		Send: func(row record.OwnWriteAsker, recorded bool) (bool, error) {
			var err error
			written, err = s.dispatch.SetStatusAtKeyed(ctx, reading, write.Status, row.Operation)
			var refusal *dispatch.Error
			switch {
			case err == nil:
				s.landOwnWrite(ctx, row, written.LastSeq)
				return false, nil
			case dispatch.Kept(err):
				return true, err
			case dispatch.VerdictOf(err) == dispatch.Refused && errors.As(err, &refusal) && refusal.Code != dispatch.IdempotencyKeyReused && (recorded || refusal.Replayed):
				return true, err
			}
			return false, &ownWriteUnsettled{err: err}
		}})
	return written, err
}

func (s *server) landOwnWrite(ctx context.Context, write record.OwnWriteAsker, landedSeq int64) {
	if s.pool == nil || landedSeq <= write.ReadingSeq {
		return
	}
	if err := store.Transact(ctx, s.pool, func(ctx context.Context, tx pgx.Tx) error {
		return s.records.LandOwnWriteAsker(ctx, tx, write, landedSeq)
	}); err != nil {
		s.log.Warn("api: could not keep the sequence a status write landed at on its row", "issue", write.Issue, "sequence", write.ReadingSeq,
			"landed", landedSeq, "error", err)
	}
}

func ownWriteKey(writer, issue string) string {
	return "legion:" + writer + ":" + issue + ":" + uuid.NewString()
}

func (s *server) ownWriteDropFailed(write record.OwnWriteAsker, err error) {
	s.log.Warn("api: could not drop the row of a status write Dispatch refused; the issue's next event past its reading takes it",
		"issue", write.Issue, "sequence", write.ReadingSeq, "operation", write.Operation, "error", err)
}

type ownWriteFailure struct {
	code, message string
}

func (s *server) recordOwnStatusWrite(ctx context.Context, written dispatch.Issue, requester claim.Role) *ownWriteFailure {
	if written.LastSeq <= 0 || !s.ownDispatchIssue(written.Key) {
		return nil
	}
	event := intake.OwnStatusWrite(written, requester)
	fact := intake.ObservedIssue(written)
	fact.Delivered = &event
	if s.prepare != nil {
		prepared, err := s.prepare(ctx, fact)
		var later *intake.RetryLater
		switch {
		case errors.As(err, &later):
			return &ownWriteFailure{"STATUS_APPLY_BACKOFF", fmt.Sprintf("%s: Dispatch shows %s; %v", written.Key, written.Status, err)}
		case err != nil:
			return &ownWriteFailure{"DISPATCH_FAILED", fmt.Sprintf("Dispatch shows %s %s, but the daemon could not prepare its record: %v", written.Key, written.Status, err)}
		}
		fact = prepared
	}
	result, err := s.apply(ctx, "api", requestFactID("status/own-write"), fact)
	if err != nil {
		return &ownWriteFailure{"FACT_APPLY_FAILED", fmt.Sprintf("Dispatch shows %s %s, but the record did not take it (%v)", written.Key, written.Status, err)}
	}
	if result.Refusal != nil {
		return &ownWriteFailure{result.Refusal.Code, result.Refusal.Message}
	}
	return nil
}

func (s *server) ownDispatchIssue(key string) bool {
	project, _, _ := strings.Cut(key, "-")
	return s.dispatchProject == "" || project == s.dispatchProject
}
