//go:build !(leancopy && cgo)

package leancopy

import "github.com/sjawhar/legion/daemon/internal/core/leanlink"

var (
	Copy  = leanlink.Module{Name: "Cores.Close.Link"}
	Judge = leanlink.Module{Name: "Cores.Close.Link judge"}
)
