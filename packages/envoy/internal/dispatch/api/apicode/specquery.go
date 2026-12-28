package apicode

import "net/http"

var (
	SnapshotMoved       = both("SNAPSHOT_MOVED", http.StatusConflict)
	ReviewSnapshotMoved = Condition{"the named revision of the specification is missing or no longer current"}

	SnapshotNotStored = both("SNAPSHOT_NOT_STORED", http.StatusNotFound)
	SnapshotMissing   = Condition{"no review or approval request stored the requested specification revision"}

	BuildsRolling               = both("BUILDS_ROLLING", http.StatusServiceUnavailable)
	IssueHoldsRequirementBlocks = both("ISSUE_HOLDS_REQUIREMENT_BLOCKS", http.StatusConflict)
	MarkNotPermitted            = both("MARK_NOT_PERMITTED", http.StatusForbidden)
	SpecificationWriterMissing  = Condition{"the database cannot enforce specification revisions or support is unconfirmed for an announced or serving build"}
	RequirementBlocksPresent    = Condition{"the issue has a requirement or check block in a document"}
	MarkNeedsPerson             = Condition{"the caller is not acting personally with approval authority"}
	RequirementIsANode          = both("REQUIREMENT_IS_A_NODE", http.StatusBadRequest)
	NodeBlockIntroduced         = Condition{"a document adds a requirement or check block on an issue that stores them as nodes"}
)
