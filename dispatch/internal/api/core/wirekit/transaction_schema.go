package wirekit

import (
	"net/http"

	"github.com/cybermonklabs/legion/dispatch/internal/platform/routing"
)

type DecodedWriteSchemaKey struct{}

func DecodedWriteSchema(r *http.Request) bool {
	held, _ := r.Context().Value(DecodedWriteSchemaKey{}).(bool)
	return held
}

type SchemaAnswer struct {
	*HeldAnswer
	json      any
	holdsJSON bool
}

func (answer *SchemaAnswer) WriteJSON(status int, body any) {
	if answer.status != 0 {
		return
	}
	answer.status, answer.json, answer.holdsJSON = status, body, true
}

func (answer *SchemaAnswer) SendForAPI() {
	if !answer.holdsJSON {
		answer.Send()
		return
	}
	answer.sendHead()
	routing.WriteJSON(answer.outer, answer.status, answer.json)
}
