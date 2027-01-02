//go:build testhooks

package issues

import (
	"github.com/sjawhar/envoy/internal/dispatch/api/issues/issuekit"
)

// These names go when their last user names them in issues/issuekit.
type (
	ConstraintReadForTest   = issuekit.ConstraintReadForTest
	IssueRoleHolderForTest  = issuekit.IssueRoleHolderForTest
	LensFindingForTest      = issuekit.LensFindingForTest
	LensInvokedForTest      = issuekit.LensInvokedForTest
	NodeStateWrittenForTest = issuekit.NodeStateWrittenForTest
	RiskWrittenForTest      = issuekit.RiskWrittenForTest
)
