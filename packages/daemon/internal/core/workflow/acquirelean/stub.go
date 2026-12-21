//go:build !leancopy || !cgo

package acquirelean

import "github.com/sjawhar/legion/daemon/internal/core/leanlink"

var Copy = leanlink.Module{Name: "Cores.Workflow.Acquire.Link"}
