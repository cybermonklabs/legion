//go:build testhooks

package rest_test

import (
	"github.com/cybermonklabs/legion/dispatch/internal/api/apitest"
)

func newSendHold() *apitest.SendHold {
	return &apitest.SendHold{Arrived: make(chan struct{}), Release: make(chan struct{})}
}
