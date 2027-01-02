package testnats

import (
	"fmt"
	"strings"
	"testing"
)

var stampModules = []string{envoyGoMod, "packages/daemon/go.mod", "packages/envoy/infra/go.mod"}

func linkedReleasesOf(goMods map[string]string, stampFile string) (map[string]linkedRelease, error) {
	releases := map[string]linkedRelease{}
	var stock []string
	for _, name := range stampModules {
		release, err := linkedReleaseOf(name, goMods[name], stampFile)
		if err != nil {
			return nil, err
		}
		releases[name] = release
		if !release.replaced {
			stock = append(stock, name)
		}
	}
	if len(stock) > 0 && len(stock) < len(stampModules) {
		return nil, fmt.Errorf("no replace of nats-server in %s, and one in the rest of %s; want one in each or in none", strings.Join(stock, ", "), strings.Join(stampModules, ", "))
	}
	return releases, nil
}

func repositoryGoMods(t *testing.T) map[string]string {
	t.Helper()
	goMods := map[string]string{}
	for _, name := range stampModules {
		goMods[name] = repositoryFile(t, name)
	}
	return goMods
}

func replacedRelease(t *testing.T) (version, commit string) {
	t.Helper()
	releases, err := linkedReleasesOf(repositoryGoMods(t), repositoryFile(t, stampValueFile))
	if err != nil {
		t.Fatal(err)
	}
	envoy := releases[envoyGoMod]
	return envoy.version, envoy.commit
}
