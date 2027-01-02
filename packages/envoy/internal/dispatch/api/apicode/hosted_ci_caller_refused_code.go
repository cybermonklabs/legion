package apicode

import "net/http"

// HostedCICallerRefused is a request to a hosted CI route whose credential is no GitHub Actions
// OIDC token of a hosted job that one DISPATCH_HOSTED_CI_GRANTS grant admits, or whose grant does
// not cover what it asks for. Its message names the rule the token or the grant failed, never a
// claim's value or the token.
var HostedCICallerRefused = internalOnly("HOSTED_CI_CALLER_REFUSED", http.StatusForbidden, "The request's credential is no GitHub Actions OIDC token of a hosted job that one DISPATCH_HOSTED_CI_GRANTS grant admits, or the grant that admits it does not cover what the request names. The message names the failed rule, such as configured, event_name, ref, repository_id, read, census or producer, and never a claim's value.")

var (
	// HostedCITokenMissing is a request to a hosted CI route that presents no bearer token shaped
	// as a JWT, answered UNAUTHORIZED.
	HostedCITokenMissing = Condition{"hosted ci token missing"}
	// HostedCITokenRefused is a hosted CI token that the Actions issuer's keys, its audience or
	// its lifetime refuse, answered OIDC_TOKEN_INVALID.
	HostedCITokenRefused = Condition{"hosted ci token refused"}
	// HostedCIIssuerDown is a hosted CI token that Dispatch could not judge because the Actions
	// issuer could not be reached, answered OIDC_ISSUER_UNAVAILABLE.
	HostedCIIssuerDown = Condition{"hosted ci issuer unreachable"}
	// HostedCICallerUnadmitted is a verified hosted CI token that no grant admits, or a server with
	// no grant or no issuer configured.
	HostedCICallerUnadmitted = Condition{"hosted ci caller unadmitted"}
	// HostedCIRepositoryUnread is a facts request for a repository the caller's grant does not read.
	HostedCIRepositoryUnread = Condition{"hosted ci repository unread"}
	// HostedCIScopeUncounted is a census registration for a scope outside the caller's grant's
	// census list.
	HostedCIScopeUncounted = Condition{"hosted ci scope uncounted"}
	// HostedCINotProducer is a census receipt from a caller or a request that is not the census's
	// producer.
	HostedCINotProducer = Condition{"hosted ci not producer"}
)
