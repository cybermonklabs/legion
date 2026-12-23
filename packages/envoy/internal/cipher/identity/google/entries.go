package google

import "github.com/sjawhar/envoy/internal/cipher/exchange"

type GoogleEntry struct {
	Account      string
	Service      string
	CloudProject string
	Instance     string
	Project      string
	Person       string
	Job          exchange.JobProjects
	Session      string
}
