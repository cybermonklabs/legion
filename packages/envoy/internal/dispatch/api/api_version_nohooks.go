//go:build !testhooks

package api

import (
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core"
	"net/http"
)

func withHeldAnswers(_ core.ApiRoute, mounted http.HandlerFunc) http.HandlerFunc { return mounted }
