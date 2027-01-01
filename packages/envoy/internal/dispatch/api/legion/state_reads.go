package legion

import (
	"context"
	"errors"
	"fmt"
	"io"
	"math"
	"net/http"
	"os"
	"strings"
	"time"

	"github.com/google/uuid"

	legionwire "github.com/sjawhar/envoy/dispatchwire/legion"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/legion"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
)

const checkInMaxBytes = 4096

var (
	stateReadInputRefusal       = apicode.Refusal{Condition: apicode.ValueInvalid, Code: apicode.InvalidInput}
	stateReadUnavailableRefusal = apicode.Refusal{Condition: apicode.StateReadUnavailable, Code: apicode.StateStale}
	stateReadTooLarge           = core.Errorf(apicode.RequestTooLarge, "the Legion state snapshot exceeds %d bytes", legionwire.StateReadMaxBytes)
	stateReadBodyLimit          = core.BodyLimitOf(legionwire.StateReadMaxBytes, stateReadTooLarge)
	checkInTooLarge             = core.Errorf(apicode.RequestTooLarge, "the Legion check-in exceeds %d bytes", checkInMaxBytes)
)

func (s *Server) putCheckIn(w http.ResponseWriter, r *http.Request) {
	write, ok := stateReadCaller(w, r)
	if !ok {
		return
	}
	var checkIn legionwire.CheckIn
	if err := core.DecodeJSONWithin(r, &checkIn, checkInMaxBytes, checkInTooLarge); err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	if strings.TrimSpace(checkIn.Build) == "" || strings.TrimSpace(checkIn.StateID) == "" ||
		strings.TrimSpace(checkIn.StateRun) == "" || checkIn.StateContract < 1 ||
		checkIn.StateContract > math.MaxInt32 || checkIn.StateSeq < 1 {
		core.WriteError(w, r, apicode.InvalidInput, "the Legion check-in requires the build, state contract, state ID, run and committed sequence")
		return
	}
	grant, err := legion.CheckInDaemon(r.Context(), s.Deps.Store.Pool, write.Project, write.Epoch, checkIn)
	if err != nil {
		s.writeStateReadError(w, r, err)
		return
	}
	if grant == nil {
		w.WriteHeader(http.StatusNoContent)
		return
	}
	routing.WriteJSON(w, http.StatusOK, grant)
}

func (s *Server) putStateRead(w http.ResponseWriter, r *http.Request) {
	write, id, ok := stateReadWrite(w, r)
	if !ok {
		return
	}
	if refusal := core.JsonContentTypeRefusal(r); refusal != nil {
		s.WriteHandlerError(w, r, refusal)
		return
	}
	encoding := r.Header.Values("Content-Encoding")
	if len(encoding) > 1 || len(encoding) == 1 && !strings.EqualFold(strings.TrimSpace(encoding[0]), "identity") {
		core.WriteError(w, r, apicode.JSONContentType, "Legion state snapshots require identity content coding")
		return
	}
	if r.ContentLength > stateReadBodyLimit.Bytes {
		s.WriteHandlerError(w, r, stateReadTooLarge)
		return
	}
	if r.Body == nil || r.Body == http.NoBody {
		core.WriteError(w, r, apicode.InvalidJSON, "send the Legion state snapshot as one JSON object")
		return
	}

	reservation := context.WithValue(r.Context(), core.KeyRecordKey{}, true)
	uploadBy, err := legion.BeginStateUpload(reservation, s.Deps.Store.Pool, write.Project, id, write.Epoch)
	if err != nil {
		s.writeStateReadError(w, r, err)
		return
	}
	body, err := readStateUpload(w, r, uploadBy)
	if err != nil {
		if !core.BodyRefused(err) {
			s.writeStateReadError(w, r, err)
		}
		return
	}
	if err := legion.CompleteStateUpload(r.Context(), s.Deps.Store.Pool, write.Project, id, write.Epoch, body); err != nil {
		s.writeStateReadError(w, r, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func stateReadCaller(w http.ResponseWriter, r *http.Request) (*core.FencedWrite, bool) {
	write, ok := r.Context().Value(core.FencedWriteKey{}).(*core.FencedWrite)
	if !ok || write.Project != r.PathValue("key") {
		core.WriteError(w, r, apicode.RoleHolderForbidden, "only this project's fenced Legion daemon can check in or upload state")
		return nil, false
	}
	return write, true
}

func stateReadWrite(w http.ResponseWriter, r *http.Request) (*core.FencedWrite, string, bool) {
	write, ok := stateReadCaller(w, r)
	if !ok {
		return nil, "", false
	}
	value := r.PathValue("request")
	id, err := uuid.Parse(value)
	if err != nil || len(value) != 36 || id == uuid.Nil {
		core.WriteError(w, r, apicode.InvalidInput, "the state-read request ID must be a nonzero UUID")
		return nil, "", false
	}
	return write, id.String(), true
}

func readStateUpload(w http.ResponseWriter, r *http.Request, uploadBy time.Time) ([]byte, error) {
	if !time.Now().Before(uploadBy) {
		return nil, legion.ErrStateReadExpired
	}
	if err := http.NewResponseController(w).SetReadDeadline(uploadBy); err != nil {
		return nil, fmt.Errorf("set the Legion state upload read deadline: %w", err)
	}
	body, err := io.ReadAll(http.MaxBytesReader(w, r.Body, stateReadBodyLimit.Bytes))
	var tooLarge *http.MaxBytesError
	switch {
	case core.BodyRefused(err):
		return nil, err
	case errors.Is(err, os.ErrDeadlineExceeded) || !time.Now().Before(uploadBy):
		return nil, legion.ErrStateReadExpired
	case errors.As(err, &tooLarge):
		return nil, stateReadTooLarge
	case err != nil:
		return nil, core.UnreadableBody(r, err)
	default:
		return body, nil
	}
}

func (s *Server) writeStateReadError(w http.ResponseWriter, r *http.Request, err error) {
	switch {
	case errors.Is(err, legion.ErrStateReadExpired):
		core.WriteError(w, r, apicode.StateStale, "the Legion state-read request expired or its upload slot is unavailable")
	case errors.Is(err, legion.ErrInvalidSnapshot):
		core.WriteError(w, r, apicode.InvalidJSON, "send a valid observed Legion state snapshot")
	case errors.Is(err, legion.ErrStateOfAnotherProject):
		core.WriteError(w, r, apicode.InvalidInput, "the state snapshot's daemon.project must match the project in the path")
	case errors.Is(err, legion.ErrResponseTooLarge):
		s.WriteHandlerError(w, r, stateReadTooLarge)
	default:
		s.WriteHandlerError(w, r, err)
	}
}
