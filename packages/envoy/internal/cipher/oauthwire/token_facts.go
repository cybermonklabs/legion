package oauthwire

import "time"

// TokenUse is one distinct set that tokens of a session were issued for. A null says that the
// tokens' rows did not hold the claim, so nothing is known of it, and an empty text that they
// named none.
type TokenUse struct {
	Person       *string    `json:"person"`
	Service      *string    `json:"service"`
	HeldFor      *string    `json:"held_for"`
	ProjectScope *string    `json:"project_scope"`
	Projects     *[]string  `json:"projects"`
	FirstTokenAt *time.Time `json:"first_token_at"`
}
