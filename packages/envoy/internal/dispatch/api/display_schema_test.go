package api

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc/pmdoctest"
)

//nolint:paralleltest // it installs the process-wide block schema.
func TestDisplayStagesKeepOnlyTheAttemptThatTheResponseAccepts(t *testing.T) {
	pmdoctest.UseBlockSchema(t, pmdoctest.CalloutKindCreatableSince(t, pmdoc.BuiltSchemaVersion()+1))
	runs, keeps := 0, 0
	served := &server{}
	handler := served.guardDisplayAnswer(func(w http.ResponseWriter, r *http.Request) {
		answer, _, err := underDisplaySchema(r.Context(), func(ctx context.Context, _ pmdoc.Schema) (int, error) {
			runs++
			attempt := runs
			keepDisplayAnswer(ctx, func() { keeps += attempt })
			if runs == 1 {
				if err := pmdoc.Install(pmdoctest.CalloutKindCreatableSince(t, 1)); err != nil {
					t.Fatal(err)
				}
			}
			return runs, nil
		})
		if err != nil || answer != 2 || keeps != 0 {
			t.Fatalf("before response: answer %d error %v keeps %d, want the second answer with nothing kept", answer, err, keeps)
		}
		WriteJSON(w, http.StatusOK, answer)
	})
	response := httptest.NewRecorder()
	handler(response, httptest.NewRequest(http.MethodGet, "/api/v1/test", nil))
	if response.Code != http.StatusOK || runs != 2 || keeps != 2 {
		t.Fatalf("response=%d runs=%d kept=%d, want 200, two attempts and only the second attempt kept", response.Code, runs, keeps)
	}
}

//nolint:paralleltest // it installs the process-wide block schema.
func TestTheDisplayResponseGateRefusesAStaleValidatorAndKeepsNothing(t *testing.T) {
	pmdoctest.UseBlockSchema(t, pmdoctest.CalloutKindCreatableSince(t, pmdoc.BuiltSchemaVersion()+1))
	kept := false
	served := &server{}
	handler := served.guardDisplayAnswer(func(w http.ResponseWriter, r *http.Request) {
		_, _, err := underDisplaySchema(r.Context(), func(ctx context.Context, _ pmdoc.Schema) (bool, error) {
			keepDisplayAnswer(ctx, func() { kept = true })
			return true, nil
		})
		if err != nil {
			t.Fatal(err)
		}
		if err := pmdoc.Install(pmdoctest.CalloutKindCreatableSince(t, 1)); err != nil {
			t.Fatal(err)
		}
		w.Header().Set("ETag", `"stale"`)
		w.WriteHeader(http.StatusNotModified)
		if _, err := w.Write([]byte("stale")); !errors.Is(err, docs.ErrSchemaChangedDuringRead) {
			t.Errorf("the refused write returned %v, want the actual read-again refusal", err)
		}
		if err := http.NewResponseController(w).Flush(); !errors.Is(err, docs.ErrSchemaChangedDuringRead) {
			t.Errorf("the refused flush returned %v, want the actual read-again refusal", err)
		}
	})
	response := httptest.NewRecorder()
	handler(response, httptest.NewRequest(http.MethodGet, "/api/v1/test", nil))
	if response.Code != http.StatusServiceUnavailable || response.Header().Get("ETag") != "" || kept {
		t.Fatalf("status=%d ETag=%q kept=%t, want 503 without a stale validator or cache write", response.Code, response.Header().Get("ETag"), kept)
	}
}

//nolint:paralleltest // it installs the process-wide block schema inside the projection.
func TestDisplayProjectionPublishesOnlyItsWinningSchema(t *testing.T) {
	pmdoctest.UseBlockSchema(t, pmdoctest.CalloutKindCreatableSince(t, pmdoc.BuiltSchemaVersion()+1))
	var field displaymodel.DisplayTree
	runs := 0
	reader := builtDisplayTrees(t.Context(), true)
	reader.project(pmdoc.DisplayLatest, &field, schemaCommentBody, func(schema pmdoc.Schema, tree json.RawMessage) json.RawMessage {
		runs++
		if field != nil {
			t.Error("an overtaken projection assigned the response field")
		}
		if runs == 1 {
			if err := pmdoc.Install(pmdoctest.CalloutKindCreatableSince(t, 1)); err != nil {
				t.Fatal(err)
			}
		}
		return tree
	})
	reader.resolve()
	if reader.err != nil || runs != 2 || !bytes.Contains(field, []byte(`"kind":"note"`)) {
		t.Fatalf("projection attempts=%d error=%v tree=%s, want only the installed schema's second projection", runs, reader.err, field)
	}
}
