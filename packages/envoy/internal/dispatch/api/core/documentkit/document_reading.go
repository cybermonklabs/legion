package documentkit

import (
	"context"
	"fmt"

	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/doctext"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/versions"
)

// DocumentText is the Markdown of a document, the tree that it reads as, and where each block of the
// tree stands in it.
type DocumentText struct {
	Markdown string
	Tree     *pmdoc.Node
	Blocks   []pmdoc.BlockOffset
}

// ReadDocumentText reads the live Markdown of a document for its blocks of blockType.
func ReadDocumentText(ctx context.Context, codec doctext.Codec, artifactID, blockType, markdown string) (DocumentText, error) {
	document, err := ReadVersionText(ctx, codec, artifactID, versions.Stored{Text: markdown})
	if err != nil {
		return DocumentText{}, fmt.Errorf("read the %s blocks of document %s: %w", blockType, artifactID, err)
	}
	return document, nil
}

// ReadVersionText reads the Markdown of a stored version.
func ReadVersionText(ctx context.Context, codec doctext.Codec, artifactID string, stored versions.Stored) (DocumentText, error) {
	tree, reading, err := stored.ReadWith(ctx, codec)
	if err != nil {
		return DocumentText{}, docs.StoredVersionError(docs.NoAnswer(artifactID, err))
	}
	pmdoc.EnsureBlockIDs(tree)
	blocks, err := pmdoc.StoredOffsets(tree, reading.Source)
	return DocumentText{Markdown: stored.Text, Tree: tree, Blocks: blocks}, err
}

// Texts is the Markdown of each block of blockType, by its id. Where two blocks share an id, the text
// of the first stands.
func (d DocumentText) Texts(blockType string) map[string]string {
	texts := map[string]string{}
	for _, block := range d.Blocks {
		if _, held := texts[block.ID]; block.Type == blockType && !held {
			texts[block.ID] = d.Markdown[block.From:block.To]
		}
	}
	return texts
}
