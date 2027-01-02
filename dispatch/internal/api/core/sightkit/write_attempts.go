package sightkit

import (
	"net/http"

	"github.com/cybermonklabs/legion/dispatch/internal/api/core/wirekit"
)

func (a *KeyedAnswer) Reset() {
	a.header, a.status, a.HeldRefusal, a.Recipients = nil, 0, wirekit.HeldRefusal{}, nil
	a.Body.Reset()
}

// ClientWriter is the writer of the request whose answer a holds, and whether the handler's failures are
// that request's client leaving: a keyed write runs on past its client, so its handler's are not.
func (a *KeyedAnswer) ClientWriter() (http.ResponseWriter, bool) { return a.W, a.Unkeyed }
