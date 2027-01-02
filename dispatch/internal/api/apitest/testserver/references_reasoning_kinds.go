//go:build testhooks

package testserver

import (
	"fmt"
	"net/http"
	"net/url"
	"testing"

	"github.com/google/uuid"

	"github.com/cybermonklabs/legion/dispatch/internal/api/apitest"
	"github.com/cybermonklabs/legion/dispatch/internal/api/issues"
	"github.com/cybermonklabs/legion/dispatch/internal/graphstore"
	"github.com/cybermonklabs/legion/dispatch/internal/refs"
)

type LensReader struct {
	Login string
	As    apitest.Sender
	Lens  issues.LensInvokedForTest
}

func RequireReadsAsALensNobodyWrote(t *testing.T, failure func(read, status, login string) string, readers ...LensReader) {
	t.Helper()
	nobodysID := uuid.NewString()
	nobodys := refs.StoreRef(graphstore.KindLens, nobodysID)
	for _, reader := range readers {
		for _, route := range []string{"/api/v1/lenses?on=", "/api/v1/references?to="} {
			read := "GET " + route + reader.Lens.Address
			own := reader.As(http.MethodGet, route+url.QueryEscape(reader.Lens.Address), nil)
			if !apitest.RequireNobodysAnswer(t, reader.Login+"'s "+read, own, reader.As(http.MethodGet, route+url.QueryEscape(nobodys), nil), reader.Lens.ID, nobodysID) {
				t.Error(failure(read, fmt.Sprintf("%d %s", own.Code, own.Body.String()), reader.Login))
			}
		}
	}
}
