//go:build testhooks

package apitest

import (
	"sync/atomic"
)

var SweepCounter atomic.Int64

type SweepAnswer struct {
	Status int
	Code   string
}

const SweepNotJSON = "NOT_JSON"

// OfARoute tells a route's own refusal from the mux's 404 of a path it does not serve, which is
// one answer at every object too.
func (answer SweepAnswer) OfARoute() bool { return answer.Code != "" && answer.Code != SweepNotJSON }
