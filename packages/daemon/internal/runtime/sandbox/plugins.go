package sandbox

import "github.com/sjawhar/legion/daemon/internal/runtime/rolestart"

func pluginGenDir(stateHome string, generation uint64) string {
	return rolestart.PluginGenDir(stateHome, generation)
}

func pluginRoots(genDir string) (envoy, legion string) {
	return genDir + "/node_modules/@sjawhar/pi-envoy", genDir + "/node_modules/@sjawhar/pi-legion"
}

func claudeCodeBinary(stateHome string, generation uint64) string {
	return rolestart.ClaudeCodeBinary(stateHome, generation)
}
