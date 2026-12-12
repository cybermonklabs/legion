// The fixture of checkBaseStateWriters with a fourth caller of PutPullRequest.
package main

import "example.test/basestate/internal/workflow"

func main() {
	var engine workflow.Engine
	_ = engine.CloseFromRead(nil, nil)
}
