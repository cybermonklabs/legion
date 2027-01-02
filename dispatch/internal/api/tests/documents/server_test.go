//go:build testhooks

package documents_test

import (
	"fmt"
	"net/http/httptest"
	"testing"

	"github.com/cybermonklabs/legion/dispatch/internal/api/apitest/testserver"
	"github.com/cybermonklabs/legion/internal/contracts"
)

func assertBlockCountExceeded(t *testing.T, request string, response *httptest.ResponseRecorder, field string, blocks int) {
	t.Helper()
	limit := contracts.DispatchItemBlocks
	want := fmt.Sprintf("%s is %d blocks over the %d-block limit (%d/%d)", field, blocks-limit, limit, blocks, limit)
	testserver.AssertRefusalMessage(t, request, response, want)
}
