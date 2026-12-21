//go:build !leancopy || !cgo

package alignlean

import "github.com/sjawhar/legion/daemon/internal/core/leanlink"

var Copy = leanlink.Module{}
