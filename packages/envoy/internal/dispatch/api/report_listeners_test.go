package api

func withReportListeners(options testServerOptions, machines map[ServiceSubject]string) testServerOptions {
	options.listenerAccounts = machines
	return options
}
