//go:build testhooks

package apitest

import (
	"context"
	"fmt"
	"net/http"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

const RestoreSpec = "# Plan\n\nThe service ships behind a flag.\n\n- Announce the dates.\n- Pick the regions.\n"

func RestoreSentence(from int) string {
	return fmt.Sprintf("Carried forward from the approval of version %d: this version's text is that version's, unchanged.", from)
}

func AgentEdit(t *testing.T, handler http.Handler, artifactID string, number int, ops ...map[string]string) *TestWriteAdvice {
	t.Helper()
	edited := SessionRequest(t, handler, http.MethodPost, "/api/v1/artifacts/"+artifactID+"/edits", map[string]any{
		"actor": SessionActor(),
		"ops":   ops,
	})
	advice := AdviceFromResponse(t, edited.Code, edited.Body.String())
	WaitForArtifactVersion(t, handler, artifactID, number)
	return advice
}

func ReplaceOp(find, with string) map[string]string {
	return map[string]string{"op": "replace", "find": find, "with": with}
}

func respellList(text string) string {
	return strings.Replace(text, "- first\n\n- second", "- first\n- second", 1)
}

func RespellVersion(t *testing.T, database *store.Store, artifactID string, number int, stamp *int) string {
	t.Helper()
	written := VersionText(t, database, artifactID, number)
	respelled := respellList(written)
	storeRespelled(t, database, artifactID, number, written, respelled, stamp)
	return respelled
}

func StoreVersionAs(t *testing.T, database *store.Store, artifactID string, number int, markdown string, stamp *int) {
	t.Helper()
	if _, err := database.Pool.Exec(context.Background(), `
		update artifact_versions set markdown = $3, renderer_version = $4 where artifact_id = $1 and number = $2
	`, artifactID, number, markdown, stamp); err != nil {
		t.Fatalf("store version %d's markdown and renderer version: %v", number, err)
	}
}

func storeRespelled(t *testing.T, database *store.Store, artifactID string, number int, written, respelled string, stamp *int) {
	t.Helper()
	if again, _, err := pmdoc.RenderingOf(respelled); err != nil || again != written || respelled == written {
		t.Fatalf("the respelled version %d %q renders %q (%v), want another spelling of %q", number, respelled, again, err, written)
	}
	StoreVersionAs(t, database, artifactID, number, respelled, stamp)
}
