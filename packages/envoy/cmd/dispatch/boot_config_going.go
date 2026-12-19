package main

// goingBootConfig holds the going module's part of bootConfig.
type goingBootConfig struct {
	// Answerer is where the server generates text (DISPATCH_ANSWERER, and the DISPATCH_AZURE_CHAT_*
	// or DISPATCH_CHAT_* settings of the place it names), checked whole; an empty Place is no
	// model configured, which the server says at boot rather than refusing to start.
	Answerer answererConfig
}

func resolveBootGoingFeatures(env settingValues, boot bootConfig) (bootConfig, error) {
	var err error
	boot.Answerer, err = resolveAnswerer(env, boot.Embedder.Place)
	if err != nil {
		return bootConfig{}, err
	}
	return boot, nil
}
