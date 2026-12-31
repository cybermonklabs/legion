// routes_shapes.go holds what a route's shape is written in: RouteShape, the answers it names, and
// the query-parameter structs that several subjects read. Each route states its own shape in its own
// file (RouteDecl.Shape): what it takes, what it answers, and with which status. The OpenAPI
// documents are reflected out of the shapes, and a RouteRow carries the same in its own Query, Body
// and Shape columns (routes_versions.go). No handler decodes into a query-parameter struct: it reads
// each key with `r.URL.Query().Get` or `.Has`, which differ on an absent key.
package core

type StatusBody struct {
	Status      int
	Body        any
	Advice      any
	OtherAdvice []any
}

type RouteShape struct {
	Status             int
	Response           any
	Headers            map[string]string
	Nullable           bool
	Also               []RouteAnswer
	Request            any
	OptionalRequest    bool
	Multipart          bool
	Params             any
	Advice             any
	OtherAdvice        []any
	Refusals           []RouteAnswer
	Opaque             string
	OpaqueContentTypes []string
	OpaqueRequest      string
	NoETag             string
	TaggedAtV1         string
}

type AsOfQuery struct {
	AsOf string `query:"as_of"`
}

type EventListQuery struct {
	After        int    `query:"after"`
	Before       int    `query:"before"`
	IDs          string `query:"ids"`
	Order        string `query:"order"`
	Limit        int    `query:"limit"`
	ExcludeTypes string `query:"exclude_types"`
	AsOf         string `query:"as_of"`
}

type ArtifactTextQuery struct {
	Blocks bool `query:"blocks"`
}

type ArtifactVersionQuery struct {
	Download       bool `query:"download"`
	Blocks         bool `query:"blocks"`
	TaskIdentities bool `query:"task-identities"`
}

func (shape RouteShape) Stated() bool { return shape.Status != 0 }
