package gcp

import (
	"errors"

	"github.com/sjawhar/envoy/infra/core"
	"github.com/sjawhar/envoy/internal/config"
	"github.com/sjawhar/envoy/rolefront"
)

type roleFrontInput struct{ name, value string }

func listenerRoleFrontEnv(front, group, principalPrefix roleFrontInput) ([]string, error) {
	inputs := []struct {
		roleFrontInput
		setting string
	}{{front, config.RoleFrontEnvVar}, {group, config.RoleGroupEnvVar}, {principalPrefix, config.RolePrincipalPrefixEnvVar}}
	values := make(map[string]string, len(inputs))
	for _, in := range inputs {
		values[in.name] = in.value
	}
	if _, err := rolefront.Load(func(name string) string { return values[name] }, front.name, group.name, principalPrefix.name); err != nil {
		var setting *rolefront.SettingError
		if errors.As(err, &setting) {
			return nil, core.InputErrorf(setting.Setting, "%v", err)
		}
		return nil, err
	}
	var env []string
	for _, in := range inputs {
		if in.value != "" {
			env = append(env, in.setting+"="+in.value)
		}
	}
	return env, nil
}
