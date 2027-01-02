package launcher

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/sjawhar/legion/daemon/internal/shimwire"
)

func ReadProviderEnv(dir string, lookup func(string) (string, bool)) ([]string, error) {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return nil, fmt.Errorf("--provider-env-dir %s is unreadable: %w", dir, err)
	}
	var env []string
	brokerValue, _ := lookup(shimwire.DispatchTokenBrokerVariable)
	broker := brokerValue == "1"
	for _, entry := range entries {
		name := entry.Name()
		path := filepath.Join(dir, name)
		info, err := os.Stat(path)
		if err != nil {
			return nil, fmt.Errorf("--provider-env-dir entry %s is unreadable: %w", path, err)
		}
		if !info.Mode().IsRegular() {
			continue
		}
		if broker && (name == "DISPATCH_TOKEN" || name == "DISPATCH_TOKEN_FILE") {
			return nil, fmt.Errorf("--provider-env-dir key %s (%s) is a Dispatch credential, and the environment of the agent holds %s=1: "+
				"the role trades its pod's identity for its own Dispatch token, so the providers Secret may hold no shared one — remove the key", name, path, shimwire.DispatchTokenBrokerVariable)
		}
		if _, ok := lookup(name + "_FILE"); ok {
			continue
		}
		if _, ok := lookup(name); ok {
			return nil, fmt.Errorf("--provider-env-dir key %s (%s) is already a variable of the environment of the agent; "+
				"exporting it would silently override that value — rename or remove the providers-Secret key", name, path)
		}
		body, err := os.ReadFile(path)
		if err != nil {
			return nil, fmt.Errorf("--provider-env-dir key %s (%s) is unreadable: %w", name, path, err)
		}
		env = append(env, name+"="+strings.TrimSpace(string(body)))
	}
	return env, nil
}
