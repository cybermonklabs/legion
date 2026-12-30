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
