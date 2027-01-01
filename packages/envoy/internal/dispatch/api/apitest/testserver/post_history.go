//go:build testhooks

package testserver

import (
	"net/http"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/conversations"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
)

type PostCorrection struct {
	ID int64 `json:"id"`
	conversations.PostHistoryEntryForTest
}

type PostCorrections struct {
	DeletedAt *time.Time       `json:"deleted_at"`
	DeletedBy *model.Actor     `json:"deleted_by"`
	Entries   []PostCorrection `json:"items"`
}

func ReadPostHistory(t *testing.T, handler http.Handler, target string) PostCorrections {
	t.Helper()
	response := apitest.DispatchRequest(t, handler, http.MethodGet, target, nil, "alice")
	if response.Code != http.StatusOK {
		t.Fatalf("read %s: status=%d body=%s", target, response.Code, response.Body.String())
	}
	return apitest.DecodeBody[PostCorrections](t, response)
}
