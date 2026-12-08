package textcheck

//ci:reads packages/daemon/**/*.go TestEveryCreatedDatabaseIsAFileCopy walks every .go file under packages/daemon (../..)

import (
	"testing"

	"github.com/sjawhar/envoy/sourcecheck"
)

// Every database a Go file of this module creates is a copy of its source's files: a string
// literal that opens a database's creation holds `strategy file_copy` on the same line, beside it
// or in a literal after it (docs/testing.md, "A database a Go test creates"). The check reads every
// Go file of the module, tests included, so a new helper written without the clause, or an edit
// that drops it, fails here naming its file and line, with no database needed.
// packages/envoy/internal/textcheck runs the same check over that module.
func TestEveryCreatedDatabaseIsAFileCopy(t *testing.T) {
	sourcecheck.CheckFileCopies(t, "../..")
}
