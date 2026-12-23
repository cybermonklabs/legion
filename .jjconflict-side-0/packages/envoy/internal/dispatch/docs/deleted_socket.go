package docs

import (
	"errors"
	"net/http"
	"strconv"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/contracts"
)

const documentDeletedCloseCode = contracts.DocumentDeletedCloseCode

const deleteCountParameter = "delete_count"

const documentAdmissionRevokedCloseCode = contracts.DocumentAdmissionRevokedCloseCode

func (s *Service) admitDeleteFence(w http.ResponseWriter, r *http.Request, room string) (refused bool) {
	query := r.URL.Query()
	carried := query.Has(deleteCountParameter)
	var count int64
	if carried {
		var err error
		count, err = strconv.ParseInt(query.Get(deleteCountParameter), 10, 64)
		if err != nil || count < 0 {
			http.Error(w, deleteCountParameter+" is the document's count of deletes, a whole number from 0", http.StatusBadRequest)
			return true
		}
	}
	if !carried && s.srv.GetDoc(room) == nil {
		return false
	}
	deletes, err := readLiveDeletes(r.Context(), s.queryFrom(r.Context()), room)
	switch {
	case errors.Is(err, pgx.ErrNoRows):
		http.Error(w, "document not found", http.StatusNotFound)
		return true
	case err != nil:
		http.Error(w, ErrServiceUnavailable.Error(), http.StatusServiceUnavailable)
		return true
	case carried && count < deletes:
		s.refuseDeletedSinceOpened(w, r, room, count, deletes)
		return true
	}
	if _, stale := s.roomOrStale(room, deletes); stale {
		s.refuseStaleRoom(w, r, room, deletes)
		return true
	}
	return false
}

func (s *Service) refuseDeletedSinceOpened(w http.ResponseWriter, r *http.Request, room string, carried, deletes int64) {
	s.log().Info("dispatch: refuse a document socket whose page read the document before a delete; the page reads it again",
		"room", room, "carried_deletes", carried, "deletes", deletes)
	closeRefusedSocket(w, r, documentDeletedCloseCode, contracts.DocumentDeletedCloseReason, s.srv.CloseFrameTimeout)
}

func (s *Service) refuseStaleRoom(w http.ResponseWriter, r *http.Request, room string, deletes int64) {
	s.log().Info("dispatch: refuse a document socket whose room is behind the document's deletes or holds an update the store never will; the page connects again to a room loaded from the store",
		"room", room, "deletes", deletes)
	closeRefusedSocket(w, r, documentAdmissionRevokedCloseCode, contracts.DocumentAdmissionRevokedCloseReason, s.srv.CloseFrameTimeout)
}
