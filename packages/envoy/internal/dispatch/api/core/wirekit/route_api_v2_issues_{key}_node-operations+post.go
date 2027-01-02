package wirekit

type NodeOperationWritten struct {
	Address  string `json:"address"`
	State    string `json:"state" enum:"proposed,settled,gone,live,overtaken"`
	Revision string `json:"revision"`
}

type NodeOperationsWritten struct {
	Nodes []NodeOperationWritten `json:"nodes" nullable:"false"`
}

// PointIssue names the issue of a recovery point, so that its key stands in the issue's project.
type PointIssue struct {
	Key string `json:"key"`
}

// NodeOperationsRecovery is the answer of a write of an issue's nodes, kept for a repeat of it.
type NodeOperationsRecovery struct {
	Issue  PointIssue            `json:"issue"`
	Answer NodeOperationsWritten `json:"answer"`
}
