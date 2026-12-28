// Package cedarsource is the broker's policy store: the snapshot of each committed revision's
// Cedar rows, and the one conversion of the inputs that came before them. It is the package the
// policy load reads its rows through (policy.PolicySource), apart from internal/cipher/policy
// because it reads the database, the GitHub App values, the owner table and the groups, which
// policy must not import: `agent-secrets` links policy, and cedarconvert, policygate and
// ghrequest all import cedarpolicy.
package cedarsource
