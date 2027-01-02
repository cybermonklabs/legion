package config

import "github.com/sjawhar/envoy/rolefront"

// RoleFrontEnvVar, RoleGroupEnvVar and RolePrincipalPrefixEnvVar name the listener's role front
// settings: the mode, unset, off or enforce; the group address of a role with rolefront.RolePlace
// where the role goes; and the start of every workload principal's name.
const (
	RoleFrontEnvVar           = "ENVOY_ROLE_FRONT"
	RoleGroupEnvVar           = "ENVOY_ROLE_GROUP"
	RolePrincipalPrefixEnvVar = "ENVOY_ROLE_PRINCIPAL_PREFIX"
)

// ListenerRoleFront reads the listener's role front from its three settings (rolefront.Load).
func ListenerRoleFront(getenv func(string) string) (rolefront.Front, error) {
	return rolefront.Load(getenv, RoleFrontEnvVar, RoleGroupEnvVar, RolePrincipalPrefixEnvVar)
}
