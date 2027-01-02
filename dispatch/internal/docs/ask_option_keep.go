package docs

import (
	"fmt"

	"github.com/cybermonklabs/legion/dispatch/internal/model"
	"github.com/cybermonklabs/legion/dispatch/internal/pmdoc"
)

func LostOptionWords(markdown, blockID string, options []model.AskOption) error {
	tree, err := pmdoc.Parse(markdown)
	if err != nil {
		return fmt.Errorf("parse the document: %w", err)
	}
	block, _, err := askBlockToEdit(tree, blockID)
	if err != nil {
		return err
	}
	return refuseLostOptionWords(block, AskBlockEdit{Options: &options})
}
