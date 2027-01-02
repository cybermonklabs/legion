package apicode

import "net/http"

// AdmissionBlockNotFound refuses a read of one project's admission block. It has a code of its own, so
// that a caller can tell a project without a block from a project or an address that is not there.
var AdmissionBlockNotFound = internalOnly("ADMISSION_BLOCK_NOT_FOUND", http.StatusNotFound, "Dispatch holds no admission block of the project: no Legion daemon is set for it, or its daemon has sent none.")

// AdmissionBlockMissing is a read of the admission block of a project that has none.
var AdmissionBlockMissing = Condition{"the project has no admission block"}
