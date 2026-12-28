package ghrequest

import "github.com/sjawhar/envoy/internal/cipher/policy"

// Request is the context read by the GitHub proxy.
type Request struct {
	Repositories []string // Repositories recognized by the proxy; none is inferred.
	APIHost      bool
	Host         string
	Method       string
	Path         string            // The escaped path, without query or fragment.
	GraphQL      *GraphQLOperation // For POST /graphql on the API host.
}

// GraphQLOperation describes the one operation GitHub runs.
type GraphQLOperation struct {
	Readable   bool
	Type       string
	RootFields []string
}

// Grant holds the context of the grant that carries the request.
type Grant struct {
	Name     string
	Kind     string
	Lifetime policy.Lifetime
	Project  string
	Issue    string
}

// Outcome is the decision on a request at one policy revision.
type Outcome struct {
	Allowed     bool
	Policies    []string
	RequestType []string
	Revision    int64
	Refusal     *Refusal
}
