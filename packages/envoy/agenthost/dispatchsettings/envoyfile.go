package dispatchsettings

type dispatchSection struct {
	Enabled   *bool
	ServerURL *string
	Token     *string
}

type checkoutConfig struct {
	Path     string
	Invalid  bool
	Error    string
	Dispatch dispatchSection
}

type envoyConfig struct {
	Path     string
	Failed   bool
	Error    string
	Dispatch dispatchSection
	Checkout *checkoutConfig
	Missing  *Missing
	Warnings []string
}

func readEnvoyConfig(filePath string, env Env, cwd string) envoyConfig {
	return envoyConfig{Path: filePath, Missing: &Missing{}}
}
