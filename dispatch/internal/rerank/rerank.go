package rerank

import (
	"context"
	"strings"
)

type Input struct {
	Kind, OwnerKey, OwnerTitle, DocumentName, Text, Passage string
}

type Reranker interface {
	Rerank(ctx context.Context, query string, inputs []Input) ([]int, error)
	Identity() string
}

func document(in Input, text string) string {
	return documentHead(in) + "\n" + text
}

func documentHead(in Input) string {
	parts := make([]string, 0, 3)
	if in.Kind != "" {
		parts = append(parts, in.Kind)
	}
	if in.OwnerKey != "" {
		parts = append(parts, in.OwnerKey+": "+in.OwnerTitle)
	}
	if in.DocumentName != "" {
		parts = append(parts, in.DocumentName)
	}
	return strings.Join(parts, " · ")
}
