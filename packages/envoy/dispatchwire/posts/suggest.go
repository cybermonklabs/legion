package posts

import "github.com/sjawhar/envoy/dispatchwire/issues"

// SuggestionPost is a suggested change on a passage of a document with its writer, the body of POST
// /api/v2/issues/{key}/comments and POST /api/v2/artifacts/{id}/comments that comment suggest
// sends. Body is the optional rationale and is left out when the caller gives none. Anchor names
// the document and the quoted passage, and Suggestion the text that replaces it.
type SuggestionPost struct {
	Body       *string          `json:"body,omitempty"`
	Anchor     *AnchorInput     `json:"anchor"`
	Suggestion SuggestionChange `json:"suggestion"`
	Actor      *issues.Actor    `json:"actor,omitempty"`
}

// SuggestionChange is the replacement text of a suggested change. An empty ReplaceWith suggests
// removing the quoted passage.
type SuggestionChange struct {
	ReplaceWith string `json:"replace_with"`
}
