//go:build testhooks

package core

import (
	"github.com/sjawhar/envoy/internal/dispatch/api/core/answerkit"
)

// These names go when their last user names them in core/answerkit.
type (
	NewIssueSettingsForTest  = answerkit.NewIssueSettingsForTest
	RouteIndexV2EntryForTest = answerkit.RouteIndexV2EntryForTest
)

var (
	EncodeJSONForTest = answerkit.EncodeJSONForTest
)
