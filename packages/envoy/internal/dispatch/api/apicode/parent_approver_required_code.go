package apicode

import "net/http"

// ParentApproverRequired refuses a parent approval unless the caller is a proven session that
// holds the daemon-proven architect claim on the child's parent issue and its credential covers
// the parent's project.
var ParentApproverRequired = v2Only("PARENT_APPROVER_REQUIRED", http.StatusForbidden)
