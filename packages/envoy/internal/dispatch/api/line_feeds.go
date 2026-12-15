package api

import (
	"log/slog"
	"net/http"
	"slices"

	"github.com/sjawhar/envoy/internal/clock"
	"github.com/sjawhar/envoy/internal/dispatch/auth"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
)

// lineFeedsOf is text with line feeds alone (pmdoc.LineFeeds), as a write stores an optional text:
// nil for nil, text itself where it holds no carriage return, and otherwise a new string, so the
// text the caller decoded is left as it was.
func lineFeedsOf(text *string) *string {
	if text == nil {
		return nil
	}
	if lined := pmdoc.LineFeeds(*text); lined != *text {
		return &lined
	}
	return text
}

// warnOfALoneCR warns that a later release will refuse an identifier's lone carriage return
// (pmdoc.HoldsALoneCR), without changing this write's existing handling. Call it with values as
// sent, before a trim could remove a CR. Identifiers are not rewritten as free text is.
//
// The warning names only the method, mounted route pattern and field, using the same method and
// pattern as accesslog. Values, paths and headers can hold the identifier, so none is logged.
// All routes share their server's bounded caller log, clock and logger (server.log, read at each
// line): at most one line per address and User-Agent every ten minutes. A caller the log cannot
// remember gets no line (auth.CallerLog.Due). An unmounted request has no warning route.
func warnOfALoneCR(r *http.Request, field string, values ...string) {
	if !slices.ContainsFunc(values, pmdoc.HoldsALoneCR) {
		return
	}
	served, mounted := r.Context().Value(mountKey{}).(*mount)
	if !mounted || served.loneCRs.callers == nil {
		return
	}
	if _, _, due, remembered := served.loneCRs.callers.Due(r, served.loneCRs.clock.Now()); due && remembered {
		route := served.name
		if r.Method != served.route.Method {
			// A GET mount also serves HEAD. Reuse the mounted name otherwise.
			route = r.Method + " " + served.route.Pattern
		}
		served.loneCRs.log().Warn("dispatch: a write's identifier holds a lone carriage return (a CR that no line feed follows); a later release refuses it, so remove the lone CR",
			"route", route, "field", field)
	}
}

// loneCRWarner shares one server's caller log, clock and logger with its mounted routes and their
// helpers. log is the server's (server.log), called at each line, so a server built with no
// Deps.Logger writes where slog.Warn would at that moment.
type loneCRWarner struct {
	callers *auth.CallerLog
	clock   clock.Clock
	log     func() *slog.Logger
}
