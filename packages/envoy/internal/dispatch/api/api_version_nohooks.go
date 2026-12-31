//go:build !testhooks

package api

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/api/core"
)

func withHeldAnswers(_ core.ApiRoute, mounted http.HandlerFunc) http.HandlerFunc { return mounted }
