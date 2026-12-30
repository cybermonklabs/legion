package core

import (
	"log/slog"
	"net/http"
	"slices"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/dispatchbody/lineending"
	"github.com/sjawhar/envoy/internal/dispatch/auth"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
)

func LineFeedsOf(text *string) *string {
	if text == nil {
		return nil
	}
	if lined := lineending.ToLF(*text); lined != *text {
		return &lined
	}
	return text
}

func WarnOfALoneCR(r *http.Request, field string, values ...string) {
	if !slices.ContainsFunc(values, pmdoc.HoldsALoneCR) {
		return
	}
	served, mounted := r.Context().Value(MountKey{}).(*Mount)
	if !mounted || served.LoneCRs.Callers == nil {
		return
	}
	if _, _, due, remembered := served.LoneCRs.Callers.Due(r, served.LoneCRs.Clock.Now()); due && remembered {
		route := served.Name
		if r.Method != served.Route.Method {
			route = r.Method + " " + served.Route.Pattern
		}
		slog.Warn("dispatch: a write's identifier holds a lone carriage return (a CR that no line feed follows); a later release refuses it, so remove the lone CR",
			"route", route, "field", field)
	}
}

type LoneCRWarner struct {
	Callers *auth.CallerLog `json:"-" dispatch:"private"`
	Clock   clock.Clock     `json:"-" dispatch:"private"`
}
