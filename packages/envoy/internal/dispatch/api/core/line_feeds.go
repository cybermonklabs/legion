package core

import (
	"log/slog"
	"net/http"

	"github.com/cybermonklabs/legion/packages/envoy/clock"
	"github.com/cybermonklabs/legion/packages/envoy/dispatchbody/lineending"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/auth"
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

func (served *Mount) WarnOfALoneCR(r *http.Request, field string) {
	if served.LoneCRs.Callers == nil {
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
