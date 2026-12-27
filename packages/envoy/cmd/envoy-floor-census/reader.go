package main

import (
	"encoding/json"
	"log/slog"
	"net/http"
	"strconv"
)

type podReader struct {
	server hubServer
	pages  connzReader
	logger *slog.Logger
}

func (p podReader) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	query := r.URL.Query()
	offset, offsetErr := strconv.Atoi(query.Get("offset"))
	limit, limitErr := strconv.Atoi(query.Get("limit"))
	if offsetErr != nil || limitErr != nil || offset < 0 || limit < 1 || limit > connzPageLimit {
		http.Error(w, "want an offset of 0 or more and a limit from 1 to "+strconv.Itoa(connzPageLimit), http.StatusBadRequest)
		return
	}
	pages := p.pages
	pages.pageLimit = limit
	page, err := pages.page(r.Context(), p.server.url, offset)
	if err != nil {
		p.logger.Warn("floor census reader could not read its server", "server", p.server.name, "offset", offset, "error", err)
		http.Error(w, "the reader could not read its server", http.StatusBadGateway)
		return
	}
	connections := *page.Connections
	for i, c := range connections {
		connections[i] = c.asRecorded()
	}
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(page)
}

func (c connection) asRecorded() connection {
	switch {
	case c.User == "":
		return connection{CID: c.CID}
	case listenerKind(c.User) != "" || isCallout(c.Name):
		return c
	}
	return connection{CID: c.CID, Other: true}
}
