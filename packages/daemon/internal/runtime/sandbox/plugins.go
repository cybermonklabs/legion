package sandbox

func pluginRoots(genDir string) (envoy, legion string) {
	return genDir + "/node_modules/@sjawhar/pi-envoy", genDir + "/node_modules/@sjawhar/pi-legion"
}
