package main

import (
	"context"
	"encoding/json"
	"log/slog"
	"net/http"
)

const readerPath = "/connections"

// podReader answers a census in another pod with what it read of its own pod's server. It reads every
// page itself: the ids that show whether a page is missing are those of connections it may not name.
type podReader struct {
	server hubServer
	pages  connzReader
	logger *slog.Logger
}

func (p podReader) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	answer := p.pages.read(r.Context(), p.server.url)
	if answer.Error != "" {
		p.logger.Warn("floor census reader could not read its server whole", "server", p.server.name, "error", answer.Error)
	}
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(answer)
}

func askReader(ctx context.Context, client *http.Client, reader string) serverAnswer {
	var answer serverAnswer
	if err := getJSON(ctx, client, reader+readerPath, &answer); err != nil {
		return serverAnswer{Error: err.Error()}
	}
	if answer.ServerID == "" && answer.Error == "" {
		answer.Error = "the answer is no reader's"
	}
	return answer
}
