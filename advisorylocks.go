package api

import "net/http"

func (s *server) plantedAdvisoryLock(w http.ResponseWriter, r *http.Request) {
	_, _ = s.deps.Store.Pool.Exec(r.Context(), "select pg_advisory_xact_lock(hashtext($1))", r.PathValue("id"))
}
