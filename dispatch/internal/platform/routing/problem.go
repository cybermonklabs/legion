package routing

import (
	"encoding/json"
	"net/http"
	"reflect"

	"github.com/danielgtaylor/huma/v2"

	"github.com/cybermonklabs/legion/dispatch/internal/platform/refusalform"
)

// Problem is one refusal as the server's refusal writer writes it: its status, the code's name,
// its message, the body (the plain code-and-error body, or a route's fuller body) and the headers
// that go with it. A typed handler returns it as its error, and Huma writes it as it is: its
// status (huma.StatusError), its headers (huma.HeadersError), the refusal writer's content type
// (huma.ContentTypeFilter) and its body, which it encodes as the body alone, so the one JSON
// format writes the bytes that the refusal writer writes.
type Problem struct {
	status  int
	code    string
	message string
	body    any
	header  http.Header
	form    refusalform.Form
}

// NewProblem is the refusal of status with code's name and message, written as body with header, as
// application/json.
func NewProblem(status int, code, message string, body any, header http.Header) *Problem {
	if header == nil {
		header = http.Header{}
	}
	return &Problem{status: status, code: code, message: message, body: body, header: header}
}

func (p *Problem) Error() string { return p.message }

func (p *Problem) GetStatus() int { return p.status }

// GetHeaders are the headers that go with the refusal, for Huma. They are never nil, so a writer can
// add to them.
func (p *Problem) GetHeaders() http.Header { return p.header }

// In is the refusal with a body that is written in form already.
func (p *Problem) In(form refusalform.Form) *Problem {
	p.form = form
	return p
}

// ContentType is the refusal writer's own type whatever the request accepts, since that writer reads
// no Accept header.
func (p *Problem) ContentType(string) string { return p.form.ContentType() }

// Code is the name of the refusal's code as the request's version answers it.
func (p *Problem) Code() string { return p.code }

// Body is the value the refusal writer writes.
func (p *Problem) Body() any { return p.body }

// MarshalJSON writes the body alone.
func (p *Problem) MarshalJSON() ([]byte, error) { return json.Marshal(p.body) }

// Schema is the plain refusal's: Huma states the error constructor's type for an operation that
// states no refusal of its own, and a problem holds no member it could read.
func (*Problem) Schema(registry huma.Registry) *huma.Schema {
	return registry.Schema(reflect.TypeFor[refusalform.ErrorBody](), true, "")
}
