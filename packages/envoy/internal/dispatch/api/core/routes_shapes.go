// routes_shapes.go holds what a route's shape is written in: routeShape, the answers it names,
// the query-parameter structs, and the check that every route states one. Each route states its
// own shape in its own file (routeDecl.Shape): what it takes, what it answers, and with which
// status. Paths, auth and prose alone would describe no body, so the shapes are the data the
// OpenAPI documents are reflected out of (INFRA-1406), and a routeRow carries the same in its own
// Query, Body and Shape columns (routes_versions.go). Nothing here changes behaviour: no handler
// reads a type declared below, and the query structs are declarations alone -
// `r.URL.Query().Get` and `.Has` differ on an absent key, so moving forty handlers' reads onto a
// struct would be a behaviour change, and is not this file's business.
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
	Views              map[string]any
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
