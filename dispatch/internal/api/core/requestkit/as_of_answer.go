package requestkit

import (
	"log/slog"
	"net/http"

	"github.com/cybermonklabs/legion/dispatch/internal/accesslog"
	"github.com/cybermonklabs/legion/dispatch/internal/api/core"

	"github.com/cybermonklabs/legion/dispatch/internal/asof"
)

func ServeAtCut(w http.ResponseWriter, r *http.Request, route string, absent []asof.AbsentField, cut asof.Cut, source accesslog.CutSource, next http.HandlerFunc) {
	accesslog.NoteCut(r.Context(), source)
	(&core.PastAnswer{ResponseWriter: w, Route: route, Absent: absent, Cut: cut, Misnamed: misnamedAbsent}).Serve(r, next)
}

func misnamedAbsent(route, problem string) {
	beforeMisnamedAbsentReport(route, problem)
	reportMisnamedAbsent(route, problem)
}

func reportMisnamedAbsent(route, problem string) {
	slog.Error("dispatch: a past-time answer names what it may not leave out; it is refused 500 with none of its body",
		"route", route, "problem", problem)
}
