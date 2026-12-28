package api

import (
	"log/slog"
	"net/http"
	"slices"

	"github.com/cybermonklabs/legion/packages/envoy/clock"
	"github.com/cybermonklabs/legion/packages/envoy/dispatchbody/lineending"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/auth"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/pmdoc"
)

func lineFeedsOf(text *string) *string {
	if text == nil {
		return nil
	}
	if lined := lineending.ToLF(*text); lined != *text {
		return &lined
	}
	return text
}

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
			route = r.Method + " " + served.route.Pattern
		}
		slog.Warn("dispatch: a write's identifier holds a lone carriage return (a CR that no line feed follows); a later release refuses it, so remove the lone CR",
			"route", route, "field", field)
	}
}

type loneCRWarner struct {
	callers *auth.CallerLog
	clock   clock.Clock
}
