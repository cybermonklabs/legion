package core

import (
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
)

func CheckTexts(markdown string, offsets []pmdoc.BlockOffset) map[string]string {
	texts := make(map[string]string)
	for _, offset := range offsets {
		if offset.Type == "check" {
			texts[offset.ID] = markdown[offset.From:offset.To]
		}
	}
	return texts
}
