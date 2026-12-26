package apicode

import "net/http"

// ParentApprovalNeedsPerson refuses a parent architect's approval when the child is in another
// project, a person's request for changes still stands, or Dispatch cannot confirm that the
// proposed requirements, checks, term definitions and parent mappings stay within the architect's
// authority. A person must approve the document version.
var ParentApprovalNeedsPerson = v2Only("PARENT_APPROVAL_NEEDS_PERSON", http.StatusConflict)
