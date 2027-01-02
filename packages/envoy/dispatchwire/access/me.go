// Package access holds the wire types for Dispatch caller access and identity.
package access

// MeV2 is the answer to GET /api/v2/me.
type MeV2 struct {
	Kind           string   `json:"kind" enum:"user,agent"`
	Person         *string  `json:"person"`
	Session        *string  `json:"session"`
	Service        *string  `json:"service"`
	Project        *string  `json:"project"`
	ProjectScope   *string  `json:"project_scope"`
	ProjectLost    bool     `json:"project_lost,omitempty" description:"True for a token that was held to one project and lost it. Dispatch refuses it everything in a private project and, unlike a token that was never held to one, every write that belongs to the whole deployment. The lost project is not named. Absent for every other credential, and from a Dispatch older than the field."`
	Scopes         []string `json:"scopes"`
	Cut            *string  `json:"cut"`
	MemberKind     *string  `json:"member_kind" enum:"full,restricted"`
	SignInRequired bool     `json:"sign_in_required"`
	Admin          bool     `json:"admin"`
	Origins        []string `json:"origins,omitempty" description:"The origins this Dispatch answers at and reads dashboard links of, as GET /auth/whoami names them: the canonical origin (DISPATCH_SERVER_URL), then each served address (DISPATCH_SERVED_ORIGINS) and each former address (DISPATCH_FORMER_ORIGINS). Absent where the server is configured with neither list. A link at any of these origins names the item its path names."`
}
