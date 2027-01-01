package wirekit

import (
	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/dispatchbody/lineending"
	"github.com/sjawhar/envoy/internal/dispatch/auth"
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
