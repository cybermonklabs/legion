//go:build testhooks

package apitest

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/dispatchwire/report"
)

func PersonPageRequest(t *testing.T, handler http.Handler, target, credential string) *httptest.ResponseRecorder {
	t.Helper()
	request := httptest.NewRequestWithContext(t.Context(), http.MethodGet, target, nil)
	if credential != "" {
		request.Header.Set("Authorization", "Bearer "+credential)
	}
	response := httptest.NewRecorder()
	handler.ServeHTTP(response, request)
	return response
}

func readRepositoryFile(t *testing.T, root, path string) string {
	t.Helper()
	source, err := os.ReadFile(filepath.Join(root, filepath.FromSlash(path)))
	if err != nil {
		t.Fatalf("read %s: %v", path, err)
	}
	return string(source)
}

func CheckSignedTaskRead(t *testing.T, name string, answer *httptest.ResponseRecorder, receipt report.Receipt) {
	t.Helper()
	if name == TaskLaunchReadRow || name == InternalLaunchReadRow {
		var got report.TaskLaunchEligibility
		if err := json.Unmarshal(answer.Body.Bytes(), &got); err != nil || !got.Eligible {
			t.Errorf("%s answered %s, want the seeded launch to be eligible", name, FirstLine(answer.Body.String()))
		}
		return
	}
	var got report.Receipt
	if err := json.Unmarshal(answer.Body.Bytes(), &got); err != nil || !reflect.DeepEqual(got, receipt) {
		t.Errorf("%s answered %s, want the seeded receipt %+v", name, FirstLine(answer.Body.String()), receipt)
	}
}

func FirstLine(text string) string {
	line, _, _ := strings.Cut(text, "\n")
	return line
}
