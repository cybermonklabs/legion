package main

import "github.com/sjawhar/envoy/clikit"

func notBuilt() error {
	return clikit.Failure(clikit.Problem{Code: "NOT_BUILT", Detail: "This operation is not built in this step."})
}
