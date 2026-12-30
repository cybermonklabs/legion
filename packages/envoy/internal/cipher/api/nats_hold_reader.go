package api

import (
	"errors"
	"fmt"
	"net/http"
	"slices"
	"time"

	"github.com/sjawhar/envoy/internal/bus/signedrecord"
	"github.com/sjawhar/envoy/internal/oidc"
	"github.com/sjawhar/envoy/natsholdwire"
)

func (s *server) holdReadCaller(w http.ResponseWriter, r *http.Request) (caller, bool) {
	operator, operatorErr := s.verifyHoldOperator(r)
	if operatorErr == nil {
		return s.admitOperator(w, r, operator)
	}
	if r.Method != http.MethodGet || errors.Is(operatorErr, oidc.ErrIssuerUnavailable) {
		s.refuseHoldCaller(w, "verify the operator's platform token", operatorErr)
		return caller{}, false
	}
	hold := s.deps.NATSHold
	refusal := operatorErr
	if len(hold.ClusterReaders) > 0 {
		verified, err := verifyPlatformToken(r, hold.ClusterReaderToken)
		if errors.Is(err, oidc.ErrIssuerUnavailable) {
			s.refuseHoldCaller(w, "verify the hold reader's platform token", err)
			return caller{}, false
		}
		if err == nil && slices.Contains(hold.ClusterReaders, HoldClusterReader{Account: verified.Account, Issuer: verified.Issuer}) {
			return caller{holdReader: verified.Account.Address}, true
		}
		refusal = errNotHoldReader
	}
	if hold.ReaderToken == nil || len(hold.Readers) == 0 {
		s.refuseHoldCaller(w, "", refusal)
		return caller{}, false
	}
	keysDeadline, release := identityKeysContext(r.Context())
	defer release()
	verified, err := hold.ReaderToken(oidc.WithKeysDeadline(r.Context(), keysDeadline), bearer(r))
	if err == nil && (verified.IssuedAt.IsZero() || verified.Expiry.Sub(verified.IssuedAt) > longestOperatorToken ||
		!verified.Expiry.After(time.Now()) || !slices.Contains(hold.Readers, verified.Account)) {
		err = errNotHoldReader
	}
	if errors.Is(err, oidc.ErrIssuerUnavailable) {
		s.refuseHoldCaller(w, "verify the hold reader's identity token", err)
		return caller{}, false
	}
	if err != nil {
		s.refuseHoldCaller(w, "", errNotHoldReader)
		return caller{}, false
	}
	return caller{holdReader: verified.Account.Address}, true
}

var errNotHoldReader = errors.New("the caller's token is neither the operator's nor a listed hold reader's live identity token")

type holdRead = natsholdwire.Read
type holdNoRow = natsholdwire.NoRow

func writeHoldNoRow(w http.ResponseWriter, status int, code, message string, holdRead bool) {
	writeJSON(w, status, holdNoRow{Error: code, Message: message, HoldRead: &holdRead})
}

func (s *server) readNATSHold(w http.ResponseWriter, r *http.Request, reader bool) {
	versions, marked := r.Header[natsholdwire.SnapshotHeader]
	if marked && (len(versions) != 1 || versions[0] != natsholdwire.SnapshotVersion) {
		writeHoldRefusal(w, http.StatusBadRequest, "bad_request", "the hold snapshot header must name exactly one supported version", nil)
		return
	}
	for attempt := 1; ; attempt++ {
		snapshot, err := s.holdStore().RowSnapshot(r.Context())
		switch {
		case err != nil:
			writeUnavailable(w, "DATABASE_UNAVAILABLE", "read the hold row", err)
			return
		case snapshot.Row == nil:
			if marked {
				w.Header().Set(natsholdwire.SnapshotHeader, natsholdwire.SnapshotVersion)
			}
			writeHoldNoRow(w, http.StatusNotFound, "no_row", "there is no hold row; the operator restores it through POST /v1/nats-hold/restore", s.deps.NATSHold.HoldRead)
			return
		}
		row := *snapshot.Row
		if (reader || marked) && signedrecord.Verify(s.deps.NATSHold.Keys, row.Sig, holdRowLines(row)) != nil {
			writeHoldRefusal(w, http.StatusConflict, "bad_signature", "the hold row does not verify against the broker's hold signing keys", nil)
			return
		}
		err = s.acceptRow(row)
		if err == nil {
			if marked {
				w.Header().Set(natsholdwire.SnapshotHeader, natsholdwire.SnapshotVersion)
			}
			writeJSON(w, http.StatusOK, holdRead{
				Row: holdRowAnswer(row), Now: snapshot.Now.UTC().Format(time.RFC3339Nano),
				Effective: natsholdwire.Effective{Phase: snapshot.Effective.Phase, Reason: snapshot.Effective.Reason, At: snapshot.Effective.At.UTC().Format(time.RFC3339Nano)},
			})
			return
		}
		if attempt == 2 {
			writeHoldRefusal(w, http.StatusConflict, "below_floor", fmt.Sprintf("the hold row at gen %d reads as unknown: %v: an older row put back, or another row at the gen this broker served or wrote", row.Gen, err), nil)
			return
		}
	}
}
