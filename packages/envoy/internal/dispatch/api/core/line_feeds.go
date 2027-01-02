package core

import (
	"log/slog"
	"net/http"
)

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
