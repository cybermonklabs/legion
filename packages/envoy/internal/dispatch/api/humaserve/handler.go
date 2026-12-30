package humaserve

import (
	"bytes"
	"encoding/json"
	"log/slog"
	"net/http"
	"reflect"

	"github.com/danielgtaylor/huma/v2/adapters/humago"

	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/app/humaconfig"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
)

// Mux is the mux that Mount registers on, such as the server's own.
type Mux interface {
	HandleFunc(pattern string, handler func(http.ResponseWriter, *http.Request))
}

type humaMux struct {
	Mux
	http.Handler
}

// Mount serves operations on mux at each version of the API, through a Huma API of its own for each,
// behind layer. names are the schema names that a type's own name method and name do not give.
//
// Huma asks its mux to serve a request only where Huma's own adapter is served in the mux's place,
// so Mount asks no more of mux than to register.
func Mount(mux Mux, names map[reflect.Type]string, layer routing.Layer, operations []routing.Binding) error {
	for _, version := range []core.ApiVersion{core.ApiV1, core.ApiV2} {
		api := humago.New(humaMux{Mux: mux}, humaconfig.New(routing.NewRegistry(names)))
		if _, err := routing.Compose(api, int(version), layer, operations); err != nil {
			return err
		}
	}
	return nil
}

// Handler is next, the handler that Huma's policy layer gives for the operation of facts, as the
// handler of route inside the server's layers.
//
// The layer that names a write's recipients adds them to the value that routing.WriteJSON is given,
// and Huma writes a status and then encoded bytes. So a typed operation's answer on a route that
// reports them is held and handed to WriteJSON whole.
func Handler(route core.ApiRoute, facts routing.OperationFacts, next http.Handler) http.HandlerFunc {
	if facts.Generated || !core.ReportsWriteRecipients(route) {
		return next.ServeHTTP
	}
	return func(w http.ResponseWriter, r *http.Request) {
		answer := &heldAnswer{ResponseWriter: w}
		next.ServeHTTP(answer, r)
		switch {
		case answer.body.Len() > 0 && w.Header().Get("Content-Type") == "application/json":
			routing.WriteJSON(w, answer.status, json.RawMessage(answer.body.Bytes()))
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
}

func (answer *heldAnswer) WriteHeader(status int) {
	if answer.status == 0 {
		answer.status = status
	}
}

func (answer *heldAnswer) Write(content []byte) (int, error) {
	answer.WriteHeader(http.StatusOK)
	return answer.body.Write(content)
}

func (answer *heldAnswer) Unwrap() http.ResponseWriter { return answer.ResponseWriter }
