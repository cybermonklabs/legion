package api

import (
	"fmt"
	"net/http"

	"github.com/sjawhar/envoy/internal/cipher/store/serviceends"
	"github.com/sjawhar/envoy/internal/cipher/wire"
)

const serviceEndsRoute = "/v1/service-ends"

// maxServiceRecord is the longest pod uid or account address that the route looks up: the longest form of an
// email address.
const maxServiceRecord = 320

// serviceEndResponse is GET /v1/service-ends' answer: wire.ServiceEnd itself, named here because the broker's
// generated HTTP reference documents a route's answer from a type that this package declares.
type serviceEndResponse = wire.ServiceEnd

func (s *server) serviceEnd(w http.ResponseWriter, r *http.Request, _ string) {
	query := r.URL.Query()
	pod, account := query.Get(wire.ServiceEndPod), query.Get(wire.ServiceEndAccount)
	kind, record := serviceends.KindPod, pod
	if pod == "" {
		kind, record = serviceends.KindAccount, account
	}
	if (pod == "") == (account == "") || len(record) > maxServiceRecord {
		writeError(w, http.StatusBadRequest, "INVALID_REQUEST",
			fmt.Sprintf("the query names one pod by %s or one Google account by %s, in %d bytes at most", wire.ServiceEndPod, wire.ServiceEndAccount, maxServiceRecord))
		return
	}
	at, err := serviceends.Store{Pool: s.deps.Enroll.Store.Pool}.EndedAt(r.Context(), kind, record)
	if err != nil {
		writeUnavailable(w, "DATABASE_UNAVAILABLE", "read whether a pod or an account has ended", err)
		return
	}
	w.Header().Set("Cache-Control", "no-store")
	writeJSON(w, http.StatusOK, serviceEndResponse{Ended: !at.IsZero(), EndedAt: at.UTC()})
}
