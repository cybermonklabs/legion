//go:build e2e

package daemon

import (
	"fmt"
)

type planLine struct {
	text, issue, closed, plan, printedRatings, time string
	ratings                                         []printedRating
	failed                                          int
	counts                                          setModelCounts
}

type setModelCounts struct{ on, off, unknown string }

func (c setModelCounts) String() string {
	return fmt.Sprintf("on set model %s off %s unknown %s", c.on, c.off, c.unknown)
}

type printedRating struct {
	rating int
	reason string
}
