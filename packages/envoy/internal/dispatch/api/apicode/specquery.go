package apicode

import "net/http"

var (
	SnapshotNotStored = both("SNAPSHOT_NOT_STORED", http.StatusNotFound)
	SnapshotMissing   = Condition{"no review or approval request stored the requested specification revision"}
)
