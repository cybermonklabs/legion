// Package answercall defines the record shared by answer tools and their journals.
package answercall

import (
	"errors"
	"strings"
	"time"
)

// Call is a single numbered tool attempt, including its optional outcome.
type Call struct {
	Question   string
	Seq        int
	Tool       string
	Args       []string
	App        string
	Owner      string
	StartedAt  time.Time
	Result     *string
	Exit       *int
	FinishedAt *time.Time
}

const RefusedPrefix = "refused: "

func (c Call) RefusedBeforeRun() bool {
	return c.Exit == nil && c.Result != nil && strings.HasPrefix(*c.Result, RefusedPrefix)
}

const (
	GH        = "gh"
	Dispatch  = "dispatch"
	WebSearch = "web_search"
)

var ErrRecorded = errors.New("is already recorded")
