package gcp

import (
	"errors"

	"github.com/sjawhar/envoy/infra/core"
	"github.com/sjawhar/envoy/internal/config"
	"github.com/sjawhar/envoy/rolefront"
)

type roleFrontInput struct{ name, value string }

func listenerRoleFrontEnv(front, group, principalPrefix roleFrontInput) ([]string, error) {
	_, env, err := listenerRoleFront(front, group, principalPrefix)
	return env, err
}

func listenerRoleFront(front, group, principalPrefix roleFrontInput) (rolefront.Front, []string, error) {
	inputs := []struct {
		roleFrontInput
		setting string
	}{{front, config.RoleFrontEnvVar}, {group, config.RoleGroupEnvVar}, {principalPrefix, config.RolePrincipalPrefixEnvVar}}
	values := make(map[string]string, len(inputs))
	for _, in := range inputs {
		values[in.name] = in.value
	}
	loaded, err := rolefront.Load(func(name string) string { return values[name] }, front.name, group.name, principalPrefix.name)
	if err != nil {
		var setting *rolefront.SettingError
		if errors.As(err, &setting) {
			return rolefront.Front{}, nil, core.InputErrorf(setting.Setting, "%v", err)
		}
		return rolefront.Front{}, nil, err
	}
	var env []string
	for _, in := range inputs {
		if in.value != "" {
			env = append(env, in.setting+"="+in.value)
		}
	}
	return loaded, env, nil
}
