package refs_test

import (
	"github.com/cybermonklabs/legion/dispatch/internal/refs"
	"github.com/cybermonklabs/legion/dispatch/internal/refs/refsindex"
)

func init() {
	refs.IndexBlocks = refsindex.IndexBlocks
	refs.WriteDocumentWindows = refsindex.WriteDocumentWindows
}
