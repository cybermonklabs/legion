package wirekit

import (
	"github.com/cybermonklabs/legion/dispatch/internal/auth"
	"github.com/cybermonklabs/legion/packages/envoy/clock"
	"github.com/cybermonklabs/legion/packages/envoy/dispatchbody/lineending"
)

func LineFeedsOf(text *string) *string {
	if text == nil {
		return nil
	}
	if lined := lineending.ToLF(*text); lined != *text {
		return &lined
	}
	return text
}

type LoneCRWarner struct {
	Callers *auth.CallerLog `json:"-" dispatch:"private"`
	Clock   clock.Clock     `json:"-" dispatch:"private"`
}
