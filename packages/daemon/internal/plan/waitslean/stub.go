//go:build !leancopy || !cgo

package waitslean

import "github.com/sjawhar/legion/daemon/internal/core/leanlink"

var Copy = leanlink.Module{}
