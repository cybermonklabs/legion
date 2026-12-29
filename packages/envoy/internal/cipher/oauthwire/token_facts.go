package oauthwire

import "time"

// MaxTokenFactsSessions is the most session names one read of token facts (POST
// /v1/oauth/token-facts) asks about. A caller with more sends them in more than one call.
const MaxTokenFactsSessions = 4096

// MaxTokenFactsSessionBytes is the most bytes each of those names holds.
const MaxTokenFactsSessionBytes = 255

// The words of SessionTokenFacts.History. A reader takes a word it does not know as
// TokenHistoryUnknown.
const (
	// TokenHistoryRecorded is a session whose uses are every one its tokens were issued for: the
	// broker did not know the name when it began to keep token facts, and issued tokens under it
	// since.
	TokenHistoryRecorded = "recorded"
	// TokenHistoryBeforeRecords is a session the broker knew when it began to keep token facts: a
	// token of it can be gone without a fact, so its uses can lack one, and an empty list is not
	// proof that nobody used it.
	TokenHistoryBeforeRecords = "before_records"
	// TokenHistoryUnknown is a name the broker holds no token, no kept fact and no mark of. It is
	// not an answer that nobody used the session.
	TokenHistoryUnknown = "unknown"
)

// TokenFactsRequest is the body of a read of token facts: the sessions to read.
type TokenFactsRequest struct {
	// The Envoy session names to read: 1 to 4096 of them, each 1 to 255 bytes with no NUL among
	// them.
	Sessions []string `json:"sessions"`
}

// TokenFacts is the answer of a read of token facts: what the access tokens of each named session
// were issued for, those whose rows are deleted included, as one moment of the broker's database
// after the request arrived holds it. It names persons and projects, so a reader writes it into no
// log.
type TokenFacts struct {
	// One item for each name of the request, in the request's order, a name sent twice included.
	Sessions []SessionTokenFacts `json:"sessions"`
}

// SessionTokenFacts is what the broker holds of one session's tokens.
type SessionTokenFacts struct {
	// The session name, as the request sent it.
	Session string `json:"session"`
	// What the uses can leave out. "recorded": nothing, since the broker did not know the name
	// when it began to keep token facts. "before_records": the uses of tokens that were gone by
	// then, since the broker knew the name already. "unknown": the broker holds no token, no kept
	// fact and no mark of the name, which is not an answer that nobody used it.
	History string `json:"history" enum:"recorded,before_records,unknown"`
	// Every distinct set that a token of the session was issued for, live, ended or deleted: a set
	// whose first token has no time that reads first, and then the oldest first. Empty, never
	// null, where the broker holds none.
	Uses []TokenUse `json:"uses"`
	// Every identity that a source named for a "before_records" session when the broker began to
	// keep token facts, sorted, as the broker's session bindings spell it:
	// account:<ServiceAccount subject>, person:<email>, consented:<email>:<sign-in>,
	// google:<subject>, workflow:<workflow> or another. Empty, never null, where none named one,
	// and for every other session.
	Principals []string `json:"principals"`
}

// TokenUse is one distinct set that tokens of a session were issued for. A null says that the
// tokens' rows did not hold the claim, so nothing is known of it, and an empty text that they
// named none.
type TokenUse struct {
	// The person the tokens act for.
	Person *string `json:"person"`
	// The service that tokens naming no person are.
	Service *string `json:"service"`
	// The person who held the session name when a machine's token was issued under it; null for a
	// token held for nobody.
	HeldFor *string `json:"held_for"`
	// What the projects mean: the project_scope word that introspection answers.
	ProjectScope *string `json:"project_scope"`
	// The projects the tokens named, sorted, each once. Empty: they named none, and project_scope
	// says whether that is no project or every project their person sees.
	Projects *[]string `json:"projects"`
	// When the first of these tokens was requested. Null: the row of one of them held no time that
	// reads, so the first is not known.
	FirstTokenAt *time.Time `json:"first_token_at"`
}
