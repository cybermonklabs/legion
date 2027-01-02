package ciphertest

import (
	"testing"

	"github.com/sjawhar/envoy/internal/cipher/ciphertest/brokercontract"
)

type (
	ContractConfig = brokercontract.Config
	ContractBroker = brokercontract.Broker
)

func NewContractBroker(t *testing.T, cfg ContractConfig) *ContractBroker {
	return brokercontract.New(t, cfg)
}
