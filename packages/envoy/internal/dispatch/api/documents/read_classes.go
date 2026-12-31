package documents

import (
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
)

const asOfRemovedDocumentAtACut = "A document made after the cut is 404 ARTIFACT_NOT_FOUND, and so is one that an earlier build removed, which kept no row of it; " +
	"a document deleted at the cut is 410 ARTIFACT_DELETED, naming who deleted it and when, and one deleted after the cut, or restored by then, reads as it stood."

const AsOfRemovedDocumentNotListed = "A document deleted at the cut is not listed, and one deleted after the cut, or restored by then, is listed as it stood; " +
	"a document that an earlier build removed kept no row and is not listed."

const AsOfDocumentAtACut = "At a cut the route reads the document as it stood at the cut: its name, its versions made by then, its approval at the cut, and " +
	contracts.DispatchDocumentRetiredHeader + " only where it was retired by then. " + asOfRemovedDocumentAtACut

const DocumentRetiredText = "A retired document answers as any other, with " + contracts.DispatchDocumentRetiredHeader + ": " +
	contracts.DispatchDocumentRetiredValue + " beside the same body, read from its retirement record: no list of its owner's documents names it, " +
	"it takes no new text, and each version it saved stays readable. Any other answer carries no such header."

const AsOfBlocksAtACut = "At a cut the route answers the blocks of the document's newest version at the cut. " + core.AsOfTypelessVersionAtACut

// Read, in its own row file: the one field the read-only gate and the as_of gate read (refuseLimitedToken,
