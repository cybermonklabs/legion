package main

import (
	"context"
	"fmt"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/doctext"
	"github.com/sjawhar/envoy/internal/dispatch/memorybudget"
)

var _ = declareSettingReaderCases(map[string]func(t *testing.T){
	"DISPATCH_MAX_DOC_CONNECTIONS":  documentConnectionCapReachesTheService,
	"DISPATCH_OPEN_DOCUMENTS_LIMIT": openDocumentsLimitReachesTheService,
})

func openDocumentsLimitReachesTheService(t *testing.T) {
	const name = "DISPATCH_OPEN_DOCUMENTS_LIMIT"
	ofTheMemory := int64(docs.OpenDocumentsUnknownMemory)
	if memory := memorybudget.Limit(); memory > 0 {
		ofTheMemory = memory / docs.OpenDocumentsShare
	}
	for value, want := range map[string]int64{"": ofTheMemory, " 8589934592 ": 8 << 30, "1": 1} {
		documents, _ := newDocumentService(resolveWith(t, map[string]string{name: value}), "", doctext.Go(), docs.Deps{})
		t.Cleanup(func() {
			if err := documents.Shutdown(context.Background()); err != nil {
				t.Errorf("shut the document service down: %v", err)
			}
		})
		if limit := documents.RoomFigures().LimitBytes; limit != want {
			t.Errorf("%s=%q: the open documents may be charged %d bytes, want %d", name, value, limit, want)
		}
	}
	for _, invalid := range []string{"0", "-5", "+3", "1.5", "8GiB"} {
		refusedWith(t, map[string]string{name: invalid}, fmt.Sprintf("%s=%q (expected a positive integer)", name, invalid))
	}
}
