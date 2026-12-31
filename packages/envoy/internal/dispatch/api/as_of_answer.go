package api

import (
	"log/slog"
	"net/http"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/accesslog"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/asof"
)

func serveAtCut(w http.ResponseWriter, r *http.Request, route string, absent []asof.AbsentField, cut asof.Cut, source accesslog.CutSource, next http.HandlerFunc) {
	accesslog.NoteCut(r.Context(), source)
	(&core.PastAnswer{ResponseWriter: w, Route: route, Absent: absent, Cut: cut, Misnamed: misnamedAbsent}).Serve(r, next)
}

func misnamedAbsent(route, problem string) {
	reportMisnamedAbsent(misnamedAbsentPanics, route, problem)
}

func reportMisnamedAbsent(panics bool, route, problem string) {
	if panics {
		panic("dispatch: the past-time answer of " + route + " is wrong: " + problem)
	}
	slog.Error("dispatch: a past-time answer names what it may not leave out; it is refused 500 with none of its body",
		"route", route, "problem", problem)
}
