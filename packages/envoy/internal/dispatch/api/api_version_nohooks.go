//go:build !testhooks

package api

import (
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"net/http"
)

func (mux servedMux) serveTests(string, http.Handler) {}

func withHeldAnswers(_ core.ApiRoute, mounted http.HandlerFunc) http.HandlerFunc { return mounted }
