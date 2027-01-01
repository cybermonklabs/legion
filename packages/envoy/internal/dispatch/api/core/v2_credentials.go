package core

import (
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
)

type BrokerMappedRefusal struct {
	Status int
	Name   string
	Code   apicode.Code
}
