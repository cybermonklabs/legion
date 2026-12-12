package bodybudget

import (
	"bytes"
	"context"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/stretchr/testify/require"
)

type panicAnswer struct{ header http.Header }

func (w panicAnswer) Header() http.Header     { return w.header }
func (panicAnswer) WriteHeader(int)           { panic("answer writer ended") }
func (panicAnswer) Write([]byte) (int, error) { panic("answer writer ended") }

func TestABodyBudgetRefusalThatPanicsReturnsItsCharge(t *testing.T) {
	t.Parallel()
	budget := NewBodyBudget(1<<20, nil)
	request := httptest.NewRequest(http.MethodPost, "/webhook/github", bytes.NewReader(make([]byte, 4097)))
	request.ContentLength = -1
	require.PanicsWithValue(t, "answer writer ended", func() {
		_, release, _ := budget.ReadBody(context.Background(), panicAnswer{header: make(http.Header)}, request, request.Body, 4096, 0)
		defer release()
	})
	held, peak, over := budget.Stats()
	require.Positive(t, peak, "the refusal must have charged a real partial body")
	require.Zero(t, held, "a panic while writing the refusal leaked the body's charge")
	require.False(t, over)
}
