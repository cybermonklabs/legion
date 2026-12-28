package ghrequest

import "github.com/sjawhar/envoy/internal/cipher/policy"

// Record is one decision as the runtime records it, holding every input of the Cedar request so
// that a dry run can replay it (the github_request_decisions table).
type Record struct {
	Revision           int64
	Route              string // "proxy" or "app-operation"
	Principal          string // the requester's stored principal spelling: Requester.Holder, or the person's login when Requester.Person
	Profile            string
	Kind               string
	Lifetime           policy.Lifetime // the grant's; a replay asks with it
	Project, Issue     string          // the grant's; "" for an App operation
	Repositories       []string
	RequestType        []string
	Host, Method, Path string // an App operation: "api.github.com", "app-operation:<name>", and the operation's fixed path or ""
	// APIHost is whether the request went to this deployment's GitHub API host, which Host alone
	// does not say: a deployment whose API host is not api.github.com would have a replay read
	// its recorded cases as calls to another host, and decide them without a request type.
	APIHost  bool
	GraphQL  *GraphQLOperation
	Allowed  bool
	Reason   string // "" when Allowed
	Policies []string
}
