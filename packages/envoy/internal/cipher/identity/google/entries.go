package google

import "github.com/sjawhar/envoy/internal/cipher/exchange"

type GoogleEntry struct {
	Account      string
	UniqueID     string
	Service      string
	CloudProject string
	InstanceID   string
	Project      string
	Person       string
	Job          exchange.JobProjects
	Session      string
}
