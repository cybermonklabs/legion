package oauthwire

// IssuedLoginPath is the address at which Dispatch records a login that the broker is about to hand out.
const IssuedLoginPath = "/api/internal/access/logins"

// IssuedLogin is the body sent there: the session and the person of the login, and the projects it names.
type IssuedLogin struct {
	Session      string   `json:"session"`
	Person       string   `json:"person"`
	Projects     []string `json:"projects"`
	ProjectScope string   `json:"project_scope"`
}

// IssuedLoginOf is the record of a login with claims, and whether there is one: a login that names no
// project hides its agent from nobody, and a row without a project would bring an unknown agent into sight.
func IssuedLoginOf(claims Claims) (IssuedLogin, bool) {
	return IssuedLogin{
		Session: claims.Session, Person: claims.Person, Projects: claims.Projects,
		ProjectScope: BaseProjectScope(claims.ProjectScope),
	}, claims.Session != "" && len(claims.Projects) > 0
}
