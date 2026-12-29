package api

import (
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
)

type issueMessageResponse struct {
	core.ShapedMessage
	People []string `json:"people,omitempty"`
}
