//go:build testhooks

package requests_test

import (
	"net/http"
	"testing"

	"github.com/cybermonklabs/legion/dispatch/internal/api"
	"github.com/cybermonklabs/legion/dispatch/internal/api/core"
)

func TestRegisterRefusesANilLifetime(t *testing.T) {
	t.Parallel()
	defer func() {
		if refusal := recover(); refusal == nil {
			t.Fatal("api.Register with no lifetime did not panic, want a refusal")
		}
	}()
	api.Register(http.NewServeMux(), nil, core.Deps{})
	t.Fatal("api.Register with no lifetime returned, want a panic")
}
