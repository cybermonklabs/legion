package api

import (
	"context"
	"errors"
	"fmt"
	"net/http"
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

// sendOwnWrite keeps the key and the applied sequence of an acceptance's write back.
// A refusal that proves nothing about the first send must not drop the row.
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

type ownWriteFailure struct {
	status        int
	code, message string
}

// Apply a successful acceptance's write back before its earlier status event can take effect.
// If recording fails, the write's own event still reaches the normal consumer.
func (s *server) recordOwnStatusWrite(ctx context.Context, written dispatch.Issue, requester claim.Role, person string) *ownWriteFailure {
	if written.LastSeq <= 0 || !s.ownDispatchIssue(written.Key) {
		return nil
	}
	event := intake.OwnStatusWrite(written, requester, person)
	fact := intake.ObservedIssue(written)
	fact.Delivered = &event
	if s.prepare != nil {
		prepared, err := s.prepare(ctx, fact)
		var later *intake.RetryLater
		switch {
		case errors.As(err, &later):
			return &ownWriteFailure{http.StatusConflict, "STATUS_APPLY_BACKOFF", fmt.Sprintf("%s: Dispatch shows %s; %v; retry after %s", written.Key, written.Status, err, later.After)}
		case err != nil:
			return &ownWriteFailure{http.StatusBadGateway, "DISPATCH_FAILED", fmt.Sprintf("Dispatch shows %s %s, but the daemon could not prepare its record: %v; retry", written.Key, written.Status, err)}
		}
		fact = prepared
	}
	result, err := s.apply(ctx, "api", requestFactID("status/own-write"), fact)
	if err != nil {
		return &ownWriteFailure{http.StatusInternalServerError, "FACT_APPLY_FAILED", fmt.Sprintf("Dispatch shows %s %s, but the record did not take it (%v); retry", written.Key, written.Status, err)}
	}
	if result.Refusal != nil {
		return &ownWriteFailure{result.Refusal.Status, result.Refusal.Code, result.Refusal.Message}
	}
	return nil
}

// ownDispatchIssue uses the same project boundary as the Dispatch event consumer.
func (s *server) ownDispatchIssue(key string) bool {
	project, _, _ := strings.Cut(key, "-")
	return s.dispatchProject == "" || project == s.dispatchProject
}
