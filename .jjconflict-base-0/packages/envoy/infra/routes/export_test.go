package routes

func OpenKubectlWithEnv(target Target, env []string, caFile string) (Source, error) {
	return openKubectl(target, env, caFile)
}

func OpenKubectlJSONWithEnv(target Target, env []string, caFile string) (JSONReader, error) {
	return openKubectl(target, env, caFile)
}
