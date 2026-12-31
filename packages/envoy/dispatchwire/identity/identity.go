// Package identity holds the public JSON shapes of who a caller of Dispatch is.
package identity

// MeV2 is who Dispatch reads the caller as. Kind user is a signed-in person, and agent each other
// caller.
type MeV2 struct {
	Kind           string   `json:"kind" enum:"user,agent"`
	Person         *string  `json:"person"`
	Session        *string  `json:"session"`
	Service        *string  `json:"service"`
	Project        *string  `json:"project"`
	ProjectScope   *string  `json:"project_scope"`
	Scopes         []string `json:"scopes"`
	Cut            *string  `json:"cut"`
	MemberKind     *string  `json:"member_kind" enum:"full,restricted"`
	SignInRequired bool     `json:"sign_in_required"`
	Admin          bool     `json:"admin"`
	Origins        []string `json:"origins,omitempty" description:"The origins this Dispatch answers at and reads dashboard links of, as GET /auth/whoami names them: the canonical origin (DISPATCH_SERVER_URL), then each served address (DISPATCH_SERVED_ORIGINS) and each former address (DISPATCH_FORMER_ORIGINS). Absent where the server is configured with neither list. A link at any of these origins names the item its path names."`
}
