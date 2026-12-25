package catchup

// HubCheckLine is the message of the line each run of the hub check logs, HubCheckPasses the
// verdict it logs for a check that passes, PassSkippedLine the message of the line the collection
// logs for a pass it does not start while the replica serves nothing, and ServedStoredLine the
// message of the line each store of the served marker logs.
const (
	HubCheckLine     = hubCheckLine
	HubCheckPasses   = hubCheckPasses
	PassSkippedLine  = passSkippedLine
	ServedStoredLine = servedStoredLine
)
