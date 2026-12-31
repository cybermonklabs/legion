//go:build testhooks

package apitest

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"net/http"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/model"
)

func FileVersionTokenOf(content []byte) string {
	sum := sha256.Sum256(content)
	return "sha256:" + hex.EncodeToString(sum[:])
}

type UploadedFile struct {
	Name, ContentType, Word string
	First, Second, Third    []byte
}

var UploadedFiles = []UploadedFile{
	{"notes.txt", "text/plain", "file", []byte("first\n"), []byte("second\n"), []byte("third\n")},
	{"diagram.png", "image/png", "picture", []byte("\x89PNG\r\n\x1a\nfirst"), []byte("\x89PNG\r\n\x1a\nsecond"), []byte("\x89PNG\r\n\x1a\nthird")},
}

type UploadOwner struct {
	Name string
	Path func(issue model.Issue) string
	Hold func(ctx context.Context, tx pgx.Tx, issue model.Issue) error
}

func ReadVersions(t *testing.T, handler http.Handler, artifactID string) []model.Version {
	t.Helper()
	return EveryRow[model.Version](t, handler, "/api/v2/artifacts/"+artifactID+"/versions", "alice")
}
