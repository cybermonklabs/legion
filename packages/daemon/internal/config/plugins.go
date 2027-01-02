package config

import (
	"fmt"
	"net/url"
	"path"
	"regexp"
	"strings"

	"gopkg.in/yaml.v3"

	"github.com/sjawhar/legion/daemon/internal/runtime"
)

// The blocks that name the pi-legion and pi-envoy pair a stale-plugin relaunch installs: into a
// kept pod under runtime kubernetes, into an actor's role under runtime actors.
const (
	kubernetesPluginsKey = kubernetesKey + ".plugins"
	actorsPluginsKey     = actorsKey + ".plugins"
)

// PluginsConfig is the exact pi-legion and pi-envoy pair a stale-plugin relaunch installs, each an
// exact version, an absolute tarball path or an http(s) URL.
type PluginsConfig struct {
	PiLegion, PiEnvoy string
}

var pluginVersion = regexp.MustCompile(`^[0-9]+\.[0-9]+\.[0-9]+(?:-[0-9A-Za-z.-]+)?(?:\+[0-9A-Za-z.-]+)?$`)

func readPlugins(value *yaml.Node, key string) (*PluginsConfig, error) {
	if value == nil {
		return nil, nil
	}
	if value.Kind != yaml.MappingNode {
		return nil, fmt.Errorf("%s must be a mapping", key)
	}
	fields, err := describedMembers(value, key, key)
	if err != nil {
		return nil, err
	}
	block := &PluginsConfig{}
	if block.PiLegion, err = readPluginSource(fields["pi_legion"], key+".pi_legion"); err != nil {
		return nil, err
	}
	if block.PiEnvoy, err = readPluginSource(fields["pi_envoy"], key+".pi_envoy"); err != nil {
		return nil, err
	}
	return block, nil
}

func readPluginSource(value *yaml.Node, key string) (string, error) {
	source, err := requiredString(value, key, "")
	if err != nil {
		return "", err
	}
	noHost := fmt.Errorf("%s names no host bun can fetch a tarball from", key)
	if strings.HasPrefix(source, "//") {
		return "", noHost
	}
	if path.IsAbs(source) {
		return source, nil
	}
	if u, err := url.Parse(source); err == nil && u.IsAbs() && (u.Scheme == "http" || u.Scheme == "https") {
		if u.Host == "" {
			return "", noHost
		}
		if why := pluginUserinfoPastHost(u); why != "" {
			return "", fmt.Errorf("%s cannot be read: %s", key, why)
		}
		return u.String(), nil
	}
	if !pluginVersion.MatchString(source) {
		return "", fmt.Errorf("%s must be an exact version (N.N.N), an absolute tarball path, or an http(s) URL — never an npm dist-tag or a range: the pair must be one release's exact versions", key)
	}
	return source, nil
}

func pluginUserinfoPastHost(u *url.URL) string {
	if strings.Contains(u.RawQuery, "@") || strings.Contains(u.Fragment, "@") {
		return `an "@" stands in its query or its fragment, as it does where a credential in its userinfo holds a "?" or "#": write such a credential percent-encoded (%3F, %23), or name a source whose query and fragment hold no "@"`
	}
	for _, segment := range strings.Split(u.Path, "/") {
		if strings.Contains(segment, "@") && segment != runtime.PluginScope {
			return `an "@" (or "%40") stands in its path other than as the plugins' scope ` + runtime.PluginScope + `, as it does where a credential in its userinfo holds a "/": write such a credential's "/" percent-encoded (%2F), and remove an "@" the path itself holds`
		}
	}
	return ""
}
