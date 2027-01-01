package sightkit

import (
	"context"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/core/wirekit"

	"github.com/sjawhar/envoy/internal/dispatch/model"

	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// credentialKind is the credential a request presents, as PresentedCredential names it.
type CredentialKind int

const (
	// credentialSignIn is a request with no Authorization header, or a blank one, whose caller is
	// whoever the deployment's sign-in (Deps.Identity) reads it as, or nobody.
	CredentialSignIn CredentialKind = iota
	// credentialBrokerToken is an access token the secrets broker issued, under the DPoP scheme.
	CredentialBrokerToken
	// credentialNoBearer is an Authorization header Dispatch reads no token from: a scheme other
	// than Bearer and DPoP, or either with no token. No credential matches it.
	CredentialNoBearer
	// credentialSharedToken is the deployment's shared agent token (DISPATCH_AGENT_TOKEN).
	CredentialSharedToken
	// credentialServiceToken is a bearer shaped as a JWT, where Dispatch verifies service-account
	// tokens (Deps.OIDC).
	CredentialServiceToken
	// CredentialPersonalToken is every other bearer, which only a personal token can be
	// (personalTokenActor).
	CredentialPersonalToken
	// CredentialHostedCIToken is a bearer shaped as a JWT on a hosted CI route of a deployment whose
	// hosted CI admission is configured, which only that admission judges (Deps.HostedCI). Where no
	// admission is configured, none judges the bearer, and the route names it as every other route
	// does (NameCredential).
	CredentialHostedCIToken
)

// The three credentials every request of their kind shares. Each is a fact of the deployment
// rather than of one request — a browser's cookie holds every scope (model.Scopes: person,
// approve, p0, settings and issue-create), the shared agent token holds none, and a verified
// service-account token of the one bare issuer URL holds none with ServiceAccount set — and the
// cookie's is on the dashboard's hottest path, so allocating any of them per request would be
// waste. Nothing writes a Credential or appends to its Scopes: Holds reads, ActScopes copies the
// slice header onto the act it records, and tokenScopes builds a set of its own.
var (
	PersonCredential = &model.Credential{Scopes: model.Scopes}
)

// issueStatusRead reads an issue's lifecycle status and whether it is open.
const issueStatusRead = `select status, closed_at is null from issues where key = $1`

// issueStatus is that read made through read: under the issue's owner lock for the check that
// decides (lockIssue, ownerStatus), and through the pool for the check a comment makes before
// its transaction opens, which reads exactly what the locked check will. It refuses nothing:
// each write that a closed issue refuses decides that from open. An issue ctx marks as one its
// request's caller does not read (access.HidesIssue) answers pgx.ErrNoRows, as a key no issue has, reading
// nothing.
func IssueStatus(ctx context.Context, key string, read OwnerRead) (string, bool, error) {
	if access.HidesIssue(ctx, key) {
		return "", false, pgx.ErrNoRows
	}
	var status string
	var open bool
	if err := read(ctx, store.IssueOwner(key), issueStatusRead, []any{key}, &status, &open); err != nil {
		return "", false, err
	}
	return status, open, nil
}

// ClosedWrite says, of one write that takes the owner's lock through ownerStatus, whether a
// closed issue takes it. A closed issue still takes a comment that is not a suggestion, a
// message, their deliveries and an agent's reply to one (takenWhenClosed); every other write that
// asks here -- an ask, a suggestion, an upload, a document edit and a named version (before the
// document service is called), a handoff, a review, an action on an existing comment -- is
// refusedWhenClosed. The writes that read the issue row for themselves never reach this and
// refuse on their own: a claim (issue_claim.go), a PATCH outside a closed issue's allow-list
// (issue_patch.go), a check result, which a closed issue takes for an after_merge or
// default_branch check (results.go), and a document rebuild with supplied markdown
// (api/documents/artifact_rebuild.go), which the document service refuses with docs.ErrIssueClosed
// (docs/rebuild.go; writeHandlerError turns it into the same 409 ISSUE_CLOSED).
type ClosedWrite bool

const (
	RefusedWhenClosed ClosedWrite = true
)

// errIssueClosed is the refusal of a write that a closed issue does not take.
var ErrIssueClosed error = wirekit.Errorf(apicode.IssueClosed, "issue is closed")

// refuseClosed is the one place the writes that take the owner's lock through ownerStatus refuse
// a closed owner: the locked checks (RequireOpenOwnerStatus, lockCommentOwner, lockedComment) and
// the pooled pre-check a comment with mentions and an upload make before their transaction opens
// (refuseOwnerBeforeLocking) all decide here. It is not every closed-issue refusal the API
// makes: ClosedWrite names the writes that decide for themselves. open is what the owner's row
// read (ownerStatus, issueStatus): an issue is open until it closed, and a project document
// always is.
func RefuseClosed(open bool, write ClosedWrite) error {
	if write == RefusedWhenClosed && !open {
		return ErrIssueClosed
	}
	return nil
}
