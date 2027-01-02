package speckit

import (
	"github.com/sjawhar/envoy/internal/dispatch/refs"
)

// would put an issue deeper is refused (RefuseParentTooDeep), so it bounds every recursive issue
const ParentDepthCap = refs.IssueDepthCap
