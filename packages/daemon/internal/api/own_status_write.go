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

// ownWriteUnsettled is sendOwnWrite's error where Dispatch's answer leaves the write unsettled, so
// its row stands: an answer that settles nothing (dispatch.Unsettled), a transport failure among
// them; KEY_COMMITTED (dispatch.Committed); and a refusal that settles nothing of the row's first
// request, a fresh refusal of a write sent again under its standing row's key or KEY_REUSED. The
// write may have landed. It wraps Dispatch's answer, so a reader still takes its code
// (dispatch.Error).
type ownWriteUnsettled struct{ err error }

func (e *ownWriteUnsettled) Error() string { return e.err.Error() }

func (e *ownWriteUnsettled) Unwrap() error { return e.err }

// The row keeps the first send's key and the sequence that bounds its events, so
// the consumer can attribute a write even if its reply was lost. Drop the row only
// when Dispatch settles that the original send never lands: its refusal of that send,
// not of a later request using its key, or its answer that it kept the issue as it stands.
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

// landOwnWrite keeps on write's row the sequence Dispatch answered the write at
// (record.Store.LandOwnWriteAsker). A server with no store records nothing; a Dispatch that answered
// no sequence past the reading, and a keep that fails, leave the row as its writer left it, which a
// later event of the write takes as a write whose writer has finished, and the failure is logged.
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

// ownWriteKey is a fresh Idempotency-Key for one status write the daemon makes: the writer, the
// issue and a random part, well inside Dispatch's bound (dispatch.IdempotencyKeyMax).
func ownWriteKey(writer, issue string) string {
	return "legion:" + writer + ":" + issue + ":" + uuid.NewString()
}

// ownWriteDropFailed logs a delete of write's row that failed once Dispatch refused that very write
// (intake.OwnWrite.DropFailed): the row is left to the issue's next real event past the reading,
// which takes it, and the refusal is answered all the same.
func (s *server) ownWriteDropFailed(write record.OwnWriteAsker, err error) {
	s.log.Warn("api: could not drop the row of a status write Dispatch refused; the issue's next event past its reading takes it",
		"issue", write.Issue, "sequence", write.ReadingSeq, "operation", write.Operation, "error", err)
}

// ownWriteFailure is why recordOwnStatusWrite's record did not take the write back, as a code and
// a reason that its caller logs.
type ownWriteFailure struct {
	code, message string
}

// An acceptance's write back must reach the record ahead of any earlier status event
// that would otherwise take effect. Prepare it before the fact lock so an earlier
// write with a pending asker can be settled first. If this apply fails, Dispatch
// still delivers the write back to the normal consumer.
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
			return &ownWriteFailure{"STATUS_APPLY_BACKOFF", fmt.Sprintf("Dispatch shows %s %s, but the daemon's preparation of its record backs off for %s: %v", written.Key, written.Status, later.After, err)}
		case err != nil:
			return &ownWriteFailure{"DISPATCH_FAILED", fmt.Sprintf("Dispatch shows %s %s, but the daemon could not prepare its record: %v", written.Key, written.Status, err)}
		}
		fact = prepared
	}
	result, err := s.apply(ctx, "api", requestFactID("status/own-write"), fact)
	if err != nil {
		return &ownWriteFailure{"FACT_APPLY_FAILED", fmt.Sprintf("Dispatch shows %s %s, but the record did not take it: %v", written.Key, written.Status, err)}
	}
	if result.Refusal != nil {
		return &ownWriteFailure{result.Refusal.Code, result.Refusal.Message}
	}
	return nil
}

// Use the consumer's project boundary so a write to another project cannot affect
// this daemon's record.
func (s *server) ownDispatchIssue(key string) bool {
	project, _, _ := strings.Cut(key, "-")
	return s.dispatchProject == "" || project == s.dispatchProject
}
