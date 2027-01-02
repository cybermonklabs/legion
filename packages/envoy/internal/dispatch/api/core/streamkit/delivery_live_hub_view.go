package streamkit

import (
	"github.com/sjawhar/envoy/dispatchwire"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
)

func InvalidLiveView(code apicode.Code, message string) *dispatchwire.LiveError {
	refusal := LiveRefusal("", code, message)
	return &refusal
}
