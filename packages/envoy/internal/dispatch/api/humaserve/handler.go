package humaserve

import (
	"bytes"
	"encoding/json"
	"log/slog"
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
)

// Handler is next, the handler that Huma's policy layer gives for the operation of facts, as the
// handler of route inside the server's layers.
//
// The layer that names a write's recipients adds them to the value that routing.WriteJSON is given,
// and Huma writes a status and then encoded bytes. So a typed operation's answer on a route that
// reports them is held and handed to WriteJSON whole. An answer that Huma could not encode has no
// bytes: WriteJSON's writer refuses it as a fault, as it refuses a row's. An answer that its handler stored
// (routing.Request.SendAsStored) passes as its bytes.
func Handler(route core.ApiRoute, facts routing.OperationFacts, next http.Handler) http.HandlerFunc {
	if facts.Generated || !core.ReportsWriteRecipients(route) {
		return next.ServeHTTP
	}
	return func(w http.ResponseWriter, r *http.Request) {
		answer := &heldAnswer{ResponseWriter: w}
		next.ServeHTTP(answer, r)
		bodiless := answer.status == http.StatusNoContent || answer.status == http.StatusNotModified
		switch {
		case !bodiless && !answer.stored && w.Header().Get("Content-Type") == "application/json":
			routing.WriteJSON(w, answer.status, json.RawMessage(answer.body.String()))
		case answer.status != 0:
			w.WriteHeader(answer.status)
			if answer.body.Len() == 0 {
				return
			}
			if _, err := w.Write(answer.body.Bytes()); err != nil {
				slog.Warn("dispatch: write an operation's answer failed", "error", err)
			}
		}
	}
}

type heldAnswer struct {
	http.ResponseWriter
	status int
	body   bytes.Buffer
	stored bool
}

func (answer *heldAnswer) SendAsStored() { answer.stored = true }

func (answer *heldAnswer) WriteHeader(status int) {
	if answer.status == 0 {
		answer.status = status
	}
}

func (answer *heldAnswer) Write(content []byte) (int, error) {
	answer.WriteHeader(http.StatusOK)
	return answer.body.Write(content)
}

// Flush does nothing, since the answer is sent whole: without it, a flush would follow Unwrap to the
// connection and send a status before the answer's own.
func (answer *heldAnswer) Flush() {}

func (answer *heldAnswer) Unwrap() http.ResponseWriter { return answer.ResponseWriter }
