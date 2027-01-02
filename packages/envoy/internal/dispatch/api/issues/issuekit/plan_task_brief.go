package issuekit

import (
	"strings"

	"github.com/sjawhar/envoy/internal/dispatch/model"
)

func PlanBlockBody(markdown string, block model.ArtifactBlock) string {
	rendered := markdown[block.From:block.To]
	start := strings.IndexByte(rendered, '\n')
	end := strings.LastIndexByte(rendered, '\n')
	if start >= end {
		return ""
	}
	return rendered[start+1 : end]
}
