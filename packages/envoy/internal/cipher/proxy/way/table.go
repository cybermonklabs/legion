// packages/envoy/internal/cipher/proxy/way/table.go
// The airlock's table of ways: a row per way, in the order a refusal names them.
package way

import (
	"github.com/sjawhar/envoy/internal/cipher/policy"
	"github.com/sjawhar/envoy/internal/cipher/proxyrules"
	"github.com/sjawhar/envoy/internal/cipher/slot"
)

// New is the airlock's one table of ways, each row holding its code, built with s. The rows are in
// the order proxyrules' refusals name them (swap, mint, sign, exchange, dpop):
//
//   - swap: a stored value, swapped into the headers its kind names; the one row that carries a
//     Limited name, held to a post to a channel its project's owner named;
//   - mint: a github-app, github-installations, google-login, google-service-account or
//     anthropic-federation secret's token, minted or taken from its stored tokens by the broker's
//     read of the grant, and swapped in as a stored value is;
//   - sign: a stored AWS key pair, whose fields fill the three AWS slots, signed into the call
//     again with the real key; a stored value takes it under a kind whose ways hold sign and not
//     swap;
//   - exchange: an azure-login secret's federated token, exchanged at the token authority for an
//     access token, which is swapped in;
//   - dpop: a capability the broker mints and holds, never a stored secret's release, sent with a
//     DPoP proof of the pod's own key; NoKind leaves it as it is.
//
// Each call makes fresh code: a hashing budget and an access cache of its own.
func New(s Settings) Table {
	return Table{
		{Name: proxyrules.WaySwap, Types: []string{""}, Limits: true, Code: headerSwap{}},
		{
			Name:  proxyrules.WayMint,
			Types: []string{policy.TypeGitHubApp, policy.TypeGitHubInstallations, policy.TypeGoogleLogin, policy.TypeGoogleServiceAccount, policy.TypeAnthropicFederation},
			Code:  headerSwap{},
		},
		{
			Name:  proxyrules.WaySign,
			Types: []string{""},
			Stored: &StoredFields{
				Required: map[string]string{"access_key_id": slot.AWSAccessKeyID, "secret_access_key": slot.AWSSecretAccessKey},
				Optional: map[string]string{"session_token": slot.AWSSessionToken},
			},
			Code: newSign(s.HashBudget),
		},
		{Name: proxyrules.WayExchange, Types: []string{policy.TypeAzureLogin}, Code: newExchange(s.AzureAuthority)},
		{Name: proxyrules.WayDPoP, MintedOnly: true, KeptUnderNoKind: true, Code: newDPoP(s.DPoPKey, s.GrantTokens, s.GrantKey)},
	}
}
