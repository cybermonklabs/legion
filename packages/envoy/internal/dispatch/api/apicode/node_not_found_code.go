package apicode

import "net/http"

var (
	// NodeNotFound refuses a request that names a node: nothing has its address, or the caller may not
	// see it.
	NodeNotFound = v2Only("NODE_NOT_FOUND", http.StatusNotFound, "No node has the address the request names, or the caller cannot see it.")
	// NodeMissing is a node that a request names, in its path, its query or its body, that is not there.
	NodeMissing = shared("node missing", NodeNotFound)
)
