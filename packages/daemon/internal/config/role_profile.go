package config

// RoleProfile selects a project's built-in prompts, skills, agents and controller input policy.
// The zero value is legacy: deploying a release alone changes no project's roles.
type RoleProfile string

const (
	RoleProfileLegacy   RoleProfile = "legacy"
	RoleProfileRebuilt  RoleProfile = "rebuilt"
	RoleProfileVariable             = "LEGION_ROLE_PROFILE"
)

// Word is the resolved setting, including legacy for an omitted key.
func (p RoleProfile) Word() string {
	if p == "" {
		return string(RoleProfileLegacy)
	}
	return string(p)
}
