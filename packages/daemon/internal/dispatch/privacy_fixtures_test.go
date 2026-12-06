package dispatch

//ci:reads packages/contracts/fixtures/dispatch-privacy/*.json TestTheDaemonReadsEveryPrivacyFixture serves each answer captured from Dispatch's real router

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"testing"
)

func TestTheDaemonReadsEveryPrivacyFixture(t *testing.T) {
	t.Parallel()
	// The rows beside the files run first, so they decide even while a capture is missing.
	t.Run("besideTheFiles/malformedAnswer", privacyMalformedAnswers)
	t.Run("besideTheFiles/refusal", privacyRefusalsBesideTheFiles)
	// admitted is each file's admitted_repositories as Dispatch wrote it: a closing or private
	// answer's every entry with its id, a name standing twice after a reuse, and none (nil, the key
	// absent) for a public answer. Joins are no admission, so no join's repository is listed.
	privacyFixture := AdmittedRepository{Repository: "example/privacy-fixture", RepositoryID: 2375513209798212}
	withReuse := []AdmittedRepository{privacyFixture,
		{Repository: "example/reused-fixture", RepositoryID: 810201}, {Repository: "example/reused-fixture", RepositoryID: 810202}}
	expected := map[string]struct {
		state                 PrivacyState
		failed, returned, old bool
		admitted              []AdmittedRepository
	}{
		"public.json": {state: PrivacyPublic}, "closing.json": {state: PrivacyClosing, admitted: []AdmittedRepository{privacyFixture}},
		"private.json":            {state: PrivacyPrivate, admitted: withReuse},
		"closing-with-joins.json": {state: PrivacyClosing, admitted: withReuse},
		"returned.json":           {state: PrivacyPublic, returned: true}, "no-route.json": {state: PrivacyPublic, old: true},
		"hidden.json": {failed: true}, "missing.json": {failed: true}, "unavailable.json": {failed: true},
	}
	dir := filepath.Join("..", "..", "..", "contracts", "fixtures", "dispatch-privacy")
	files, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	seen := map[string]bool{}
	for _, file := range files {
		if file.IsDir() || filepath.Ext(file.Name()) != ".json" {
			continue
		}
		want, ok := expected[file.Name()]
		if !ok {
			t.Errorf("privacy fixture %s has no decoding row", file.Name())
			continue
		}
		seen[file.Name()] = true
		t.Run(file.Name(), func(t *testing.T) {
			raw, err := os.ReadFile(filepath.Join(dir, file.Name()))
			if err != nil {
				t.Fatal(err)
			}
			// privacyCapturedAnswer is the writer's envelope: Code is present, empty on success;
			// Body is the actual HTTP body, not a body reconstructed by this consumer.
			var fixture struct {
				Status int             `json:"status"`
				Code   string          `json:"code"`
				Body   json.RawMessage `json:"body"`
			}
			if err := json.Unmarshal(raw, &fixture); err != nil {
				t.Fatal(err)
			}
			if fixture.Status < 100 || len(fixture.Body) == 0 {
				t.Fatal("capture has no HTTP status or body")
			}
			var wire Privacy
			if fixture.Status/100 == 2 {
				if err := json.Unmarshal(fixture.Body, &wire); err != nil {
					t.Fatal(err)
				}
			}
			project := wire.Project
			if project == "" {
				project = "ACME"
			}
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Content-Type", "application/json")
				w.WriteHeader(fixture.Status)
				_, _ = w.Write(fixture.Body)
			}))
			defer server.Close()
			got, err := New(server.URL, server.Client().Transport).ProjectPrivacy(context.Background(), project)
			if want.failed {
				var refusal *Error
				if !errors.As(err, &refusal) || refusal.Code != fixture.Code || refusal.Status != fixture.Status {
					t.Fatalf("privacy refusal = %v, capture status %d code %s", err, fixture.Status, fixture.Code)
				}
				return
			}
			if err != nil || got.State != want.state || got.RouteNotServed != want.old {
				t.Fatalf("privacy = %+v, %v; want %+v", got, err, want)
			}
			if !want.old && !reflect.DeepEqual(got, wire) {
				t.Fatalf("privacy = %+v, want all decoded fields %+v", got, wire)
			}
			if want.returned && (got.PublicSince == nil || len(got.ReturnConfirmations) == 0) {
				t.Fatalf("returned answer lost public_since or return confirmations: %+v", got)
			}
			if !reflect.DeepEqual(got.AdmittedRepositories, want.admitted) {
				t.Fatalf("admitted repositories = %#v, want %#v", got.AdmittedRepositories, want.admitted)
			}
		})
	}
	for name := range expected {
		if !seen[name] {
			t.Errorf("required real privacy fixture %s is missing", name)
		}
	}
}
