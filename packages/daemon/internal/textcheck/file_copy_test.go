package textcheck

//ci:reads packages/daemon/**/*.go TestEveryCreatedDatabaseIsAFileCopy walks every .go file under packages/daemon (../..)

import (
	"testing"

	"github.com/sjawhar/envoy/sourcecheck"
)

// Every database a Go file of this module creates is a copy of its source's files
// (docs/testing.md, "A database a Go test creates").
// sourcecheck.CheckFileCopies says what it reads and how it fails.
func TestEveryCreatedDatabaseIsAFileCopy(t *testing.T) {
	sourcecheck.CheckFileCopies(t, "../..")
}
