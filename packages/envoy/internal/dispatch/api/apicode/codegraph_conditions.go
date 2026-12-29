package apicode

var (
	CodegraphInputInvalid            = Condition{"CodeGraph operator input is invalid"}
	CodegraphRowMissing              = Condition{"the selected CodeGraph scope has no matching row"}
	CodegraphWriteConflict           = Condition{"the current CodeGraph row state refuses the requested write"}
	CodegraphDefaultBranchUnreadable = Condition{"GitHub did not answer the CodeGraph source's default branch"}
)
