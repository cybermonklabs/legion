//go:build testhooks

package testserver

import (
	"net/http"
	"testing"
)

func AskedOfPerson(t *testing.T, handler http.Handler, askID string) (waitingOn string, askedOf *string) {
	t.Helper()
	ask := ReadBlockAsk(t, handler, askID)
	return ask.WaitingOnPerson, ask.AskedOf
}
