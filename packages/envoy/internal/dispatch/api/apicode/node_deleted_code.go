package apicode

import "net/http"

var (
	// NodeDeleted refuses a request that cannot do without a node that is deleted, or that stands in a
	// deleted document. Only a caller who may see what the store holds of the node is told so.
	NodeDeleted = v2Only("NODE_DELETED", http.StatusGone, "The node the request names is deleted, or is a part of a deleted document, and the request cannot do without it.")
	// NodeErased is a node that a request names, in its path, its query or its body, and that is deleted.
	NodeErased = shared("node deleted", NodeDeleted)
)
