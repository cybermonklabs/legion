package githubrest

import (
	"context"
	"net/url"
	"strings"
)

type Comparison struct {
	Status  string `json:"status"`
	AheadBy int    `json:"ahead_by"`
}

func (c Client) Compare(ctx context.Context, base, head string) (Comparison, error) {
	var comparison Comparison
	err := c.Get(ctx, "/compare/"+RefPath(base)+"..."+RefPath(head)+"?per_page=1", &comparison)
	return comparison, err
}

// ComparedFile is a file a comparison changes, with its blob at the comparison's head.
type ComparedFile struct {
	Filename         string `json:"filename"`
	PreviousFilename string `json:"previous_filename"`
	Status           string `json:"status"`
	SHA              string `json:"sha"`
}

// FileComparison is a Comparison with the files it changes since the merge base, which GitHub
// lists up to MaxComparedFiles.
type FileComparison struct {
	Comparison
	Files []ComparedFile `json:"files"`
}

const MaxComparedFiles = 300

func (c Client) CompareFiles(ctx context.Context, base, head string) (FileComparison, error) {
	var comparison FileComparison
	err := c.Get(ctx, "/compare/"+RefPath(base)+"..."+RefPath(head)+"?per_page=1", &comparison)
	return comparison, err
}

func RefPath(branch string) string {
	return strings.ReplaceAll(url.PathEscape(branch), "%2F", "/")
}
