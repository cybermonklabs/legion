package core

import (
	"cmp"

	"errors"

	"log/slog"
	"net/http"

	"time"

	"github.com/sjawhar/envoy/internal/dispatch/accesslog"
)

const (
	DefaultIssueStreamStatementTimeout = 30 * time.Second

	// DefaultIssueStreamBound is the bound of one streamed listing (Deps.IssueStreamBound): twice
	// the longest unpaged listing of the 7 days before 2026-12-03 (60,158 ms), rounded up to a whole
	// 10 s, so it cuts no read that succeeds today.
	DefaultIssueStreamBound = 130 * time.Second
)

func (s *Server) IssueStreamBound() time.Duration {
	return cmp.Or(s.Deps.IssueStreamBound, DefaultIssueStreamBound)
}

func SetListStreamDeadline(controller *http.ResponseController, line accesslog.Stream, deadline time.Time) {
	line.Deadline(deadline)
	if err := controller.SetReadDeadline(deadline); err != nil && !errors.Is(err, http.ErrNotSupported) {
		slog.Warn("dispatch: set a listing stream's read deadline", "error", err)
	}
	if err := controller.SetWriteDeadline(deadline); err != nil && !errors.Is(err, http.ErrNotSupported) {
		slog.Warn("dispatch: set a listing stream's write deadline", "error", err)
	}
}

func WholeMilliseconds(d time.Duration) int64 {
	return max(int64((d+time.Millisecond-1)/time.Millisecond), 1)
}
