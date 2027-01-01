package workflow

import (
	"github.com/cybermonklabs/legion/packages/daemon/internal/phase"
)

type mergeCase struct {
	base      string
	otherPull bool
	child     bool
}

type movedOn struct {
	phase                phase.Phase
	status               string
	retros               int
	reportDefect, toRoot bool
}
