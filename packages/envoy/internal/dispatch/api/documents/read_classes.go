package documents

import (
	"github.com/cybermonklabs/legion/packages/envoy/internal/contracts"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core"
)

const AsOfRemovedDocumentNotListed = "A document deleted at the cut is listed only with include_deleted=true, with its deleted_at, and one deleted after the cut, or restored by then, is listed as it stood; " +
	"a document whose delete kept no row of it, as the delete of a document that nobody wrote in does, is not listed."

const AsOfDocumentAtACut = "At a cut the route reads the document as it stood at the cut: its name, its versions made by then, its approval at the cut, and " +
	contracts.DispatchDocumentRetiredHeader + " only where it was retired by then. " + core.AsOfRemovedDocumentAtACut

const DocumentRetiredText = "A retired document answers as any other, with " + contracts.DispatchDocumentRetiredHeader + ": " +
	contracts.DispatchDocumentRetiredValue + " beside the same body, read from its retirement record: no list of its owner's documents names it, " +
	"it takes no new text, and each version it saved stays readable. Any other answer carries no such header."

const AsOfBlocksAtACut = "At a cut the route answers the blocks of the document's newest version at the cut. " + core.AsOfTypelessVersionAtACut
