// packages/envoy/internal/cipher/secrets/tokenscope.go
// The scope of one GitHub installation token a minter made or handed over: whose installation it
// is of. The airlock proxy reads it to name the installation a call went out under, and requests'
// routed releases to put each account's token in that account's slot with its installation's id.
package secrets

// TokenScope is what a minter knows of one installation token it answered: the account the
// installation is on, lower-cased as GitHub compares logins, and the installation's id. A
// github-app or github-app-kms Mint fills it from the installation it minted for, and a
// github-installations Mint from the stored entry's installation_id (Minted.Scopes).
type TokenScope struct {
	Account        string
	InstallationID int64
}
