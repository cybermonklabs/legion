package sandbox

import "path"

func pluginRoots(genDir string) (envoy, legion string) {
	return genDir + "/node_modules/@sjawhar/pi-envoy", genDir + "/node_modules/@sjawhar/pi-legion"
}

func dispatchBeside(envoy string) string {
	return path.Dir(envoy) + "/pi-dispatch"
}
