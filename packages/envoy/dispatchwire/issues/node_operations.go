package issues

// NodeOperationsInput is the body of POST /api/v2/issues/{key}/node-operations, which writes an
// issue's requirement and check nodes: the actor that the write stands for and its ops, applied in
// order in one transaction, so that a refused op writes nothing.
type NodeOperationsInput struct {
	Actor *Actor          `json:"actor"`
	Ops   []NodeOperation `json:"ops"`
}

// NodeOperation is one op of a write of an issue's nodes. Op is create, text, set, move, settle,
// unsettle, delete or restore; create takes Kind (requirement, check or supersession) and the
// node's words and links, and each other op names its Node. In Under and Serves of a create, and
// in Node of a settle, op:N names the node that op N of the same write made, N counting from 1.
// Every op but create may take the node's Revision, and a revision that is not the node's current
// one refuses the write.
type NodeOperation struct {
	Op         string            `json:"op"`
	Kind       string            `json:"kind,omitempty"`
	Of         string            `json:"of,omitempty"`
	Node       string            `json:"node,omitempty"`
	Text       string            `json:"text,omitempty"`
	Under      string            `json:"under,omitempty"`
	After      string            `json:"after,omitempty"`
	Serves     []string          `json:"serves,omitempty"`
	InformedBy []string          `json:"informed_by,omitempty"`
	Fields     map[string]string `json:"fields,omitempty"`
	Revision   string            `json:"revision,omitempty"`
}

// NodeOperationsWritten is the answer of POST /api/v2/issues/{key}/node-operations: each node that
// the write leaves, as the store holds it once the whole write is applied.
type NodeOperationsWritten struct {
	Nodes []NodeOperationWritten `json:"nodes"`
}

// NodeOperationWritten is one node that a write of an issue's nodes leaves: its address, its state
// (proposed, settled, gone or live) and its revision.
type NodeOperationWritten struct {
	Address  string `json:"address"`
	State    string `json:"state"`
	Revision string `json:"revision"`
}
