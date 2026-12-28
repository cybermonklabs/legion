// Package policywrite is Cipher's one checked write path for the Cedar policy store: a person
// proposes a change, Cipher validates it, dry-runs it against the decisions it has recorded, and
// the author confirms it in a browser session that the store holds inside the write transaction.
// Nothing else writes a policy row.
//
// It imports neither the API nor the approval page: a validation refusal is an error carrying
// PolicyRefusal, which both read with errors.As, and the browser session arrives through
// Service.BrowserSession, which the boot sets to approval.PolicyBrowserSession. Service satisfies
// approval.PolicyChanges.
package policywrite
