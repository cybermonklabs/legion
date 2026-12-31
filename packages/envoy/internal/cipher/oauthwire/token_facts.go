package oauthwire

import "time"

// SessionUse is what a live token stores of the session that it was issued for. Each fact is null
// where the token holds none, which says that nothing is known of it, and an empty text or list says
// that the token names none.
type SessionUse struct {
	// Session is the session that the token's writes are recorded as.
	Session string `json:"session"`
	// Principal is the account that the token was issued to.
	Principal *string `json:"principal"`
	// Person is the person whom the token speaks for.
	Person *string `json:"person"`
	// Service is the service that a token without a person speaks for.
	Service *string `json:"service"`
	// HeldFor is the person who held the session's name when a machine's token was issued under it, or
	// for whom the machine that held it acted.
	HeldFor *string `json:"held_for"`
	// ProjectScope is the word that says what Projects means.
	ProjectScope *string `json:"project_scope"`
	// Projects are the projects that the token is held to. An empty list is a token held to none, as one
	// for each project of Person is.
	Projects *[]string `json:"projects"`
}

// TokenUse is one distinct set that tokens of a session were issued for. A null says that the
// tokens' rows did not hold the claim, so nothing is known of it, and an empty text that they
// named none.
type TokenUse struct {
	// Person is the person whom the tokens spoke for.
	Person *string `json:"person"`
	// Service is the service that tokens without a person spoke for.
	Service *string `json:"service"`
	// HeldFor is the person who held the session's name when a machine's tokens were issued under it, or
	// for whom the machine that held it acted.
	HeldFor *string `json:"held_for"`
	// ProjectScope is the word that says what Projects means.
	ProjectScope *string `json:"project_scope"`
	// Projects are the projects that the tokens were held to. An empty list is tokens held to none, as those
	// for each project of Person are.
	Projects *[]string `json:"projects"`
	// FirstTokenAt is when the first of the tokens was asked for. Null where nobody knows it.
	FirstTokenAt *time.Time `json:"first_token_at"`
}
