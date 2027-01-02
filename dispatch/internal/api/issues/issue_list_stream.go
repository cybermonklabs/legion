package issues

import (
	"cmp"
	"net/http"
	"time"

	"github.com/cybermonklabs/legion/dispatch/internal/accesslog"
	"github.com/cybermonklabs/legion/dispatch/internal/httpanswer"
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

func BeginListingStream(w http.ResponseWriter, line accesslog.Stream, deadline time.Time) {
	httpanswer.DeclareUntil(w, deadline)
	line.Deadline(deadline)
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(http.StatusOK)
}

func WholeMilliseconds(d time.Duration) int64 {
	return max(int64((d+time.Millisecond-1)/time.Millisecond), 1)
}
