package config

import "github.com/sjawhar/legion/daemon/internal/runtime"

// RoleProfile selects a project's built-in prompts, skills, agents and controller input policy.
// The zero value is legacy: deploying a release alone changes no project's roles.
type RoleProfile string

// RoleProfileLegacy is runtime.LegacyRoleProfile, the profile a launch told none runs, and
// RoleProfileVariable runtime.RoleProfileVariable, the variable every launch is told the profile
// in: the runtimes, which this package reads, name both, so each word is written once.
const (
	RoleProfileLegacy   RoleProfile = runtime.LegacyRoleProfile
	RoleProfileRebuilt  RoleProfile = runtime.RebuiltRoleProfile
	RoleProfileVariable             = runtime.RoleProfileVariable
)

// Word is the resolved setting, including legacy for an omitted key.
func (p RoleProfile) Word() string {
	if p == "" {
		return string(RoleProfileLegacy)
	}
	return string(p)
}

// Known reports whether p selects a supported catalog, including the omitted legacy default.
func (p RoleProfile) Known() bool {
	return p == "" || p == RoleProfileLegacy || p == RoleProfileRebuilt
}
