package api

import (
	"context"
	"log/slog"
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/accesslog"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"

	"github.com/sjawhar/envoy/internal/dispatch/asof"
	"github.com/sjawhar/envoy/internal/dispatch/platform/errorlines"
)

func serveAtCut(w http.ResponseWriter, r *http.Request, route string, absent []asof.AbsentField, cut asof.Cut, source accesslog.CutSource, next http.HandlerFunc) {
	accesslog.NoteCut(r.Context(), source)
	(&core.PastAnswer{ResponseWriter: w, Route: route, Absent: absent, Cut: cut, Misnamed: func(route, problem string) {
		misnamedAbsent(core.RequestErrorLines(r), route, problem)
	}}).Serve(r, next)
}

func misnamedAbsent(logger *slog.Logger, route, problem string) {
	reportMisnamedAbsent(misnamedAbsentPanics, logger, route, problem)
}

func reportMisnamedAbsent(panics bool, logger *slog.Logger, route, problem string) {
	if panics {
		panic("dispatch: the past-time answer of " + route + " is wrong: " + problem)
	}
	errorlines.Logger(context.Background(), logger).Error("dispatch: a past-time answer names what it may not leave out; it is refused 500 with none of its body",
		"route", route, "problem", problem)
}
