package api

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"testing"
)

func TestARoundTripWithoutNewDocumentRefusesInTheReplacementUploadsOwnWords(t *testing.T) {
	t.Parallel()
	handler := newTestHandler(t)
	issue := createArtifactIssue(t, handler)
	uploads := "/api/v1/issues/" + issue.Key + "/artifacts"
	for index, test := range roundTripRefusals(t) {
		if test.scope != uploadScope {
			continue
		}
		t.Run(test.name, func(t *testing.T) {
			for _, kind := range test.sent {
				name := fmt.Sprintf("held-%d-%s.md", index, kind)
				held := dispatchRequest(t, handler, http.MethodPost, uploads, map[string]string{"name": name, "content": "Held.\n"}, "alice")
				if held.Code != http.StatusCreated {
					t.Fatalf("upload %s: status=%d body=%.300s, want 201", name, held.Code, held.Body.String())
				}
				id := artifactIDNamed(t, handler, uploads, name)
				var replaced *httptest.ResponseRecorder
				if kind == "file" {
					replaced = multipartRequest(t, handler, uploads, map[string]string{"name": name, "precondition": uploadBaseField(t, handler, id)},
						name, "text/markdown", []byte(test.text), "alice")
				} else {
					replaced = dispatchRequest(t, handler, http.MethodPost, uploads, map[string]any{
						"name": name, "content": test.text, "precondition": uploadBase(t, handler, id),
					}, "alice")
				}
				roundTrip := roundTripOf(t, handler, kind, test.text, false)
				code, _ := refusalOf(t, replaced)
				tripCode, _ := refusalOf(t, roundTrip)
				if replaced.Code == http.StatusCreated || replaced.Code == http.StatusOK {
					t.Fatalf("the %s replacement of %s was stored (%d), want it refused", kind, name, replaced.Code)
				}
				if roundTrip.Code != replaced.Code || tripCode != code {
					t.Errorf("the %s round trip without new_document answers %d %s, want the replacement upload's %d %s",
						kind, roundTrip.Code, tripCode, replaced.Code, code)
				}
			}
		})
	}
}
