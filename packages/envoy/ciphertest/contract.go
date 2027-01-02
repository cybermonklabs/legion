package ciphertest

import (
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/ciphertest/brokercontract"
)

type (
	ContractConfig = brokercontract.Config
	ContractBroker = brokercontract.Broker
	ExchangeConfig = brokercontract.ExchangeConfig
	ExchangeRead   = brokercontract.ExchangeRead
)

func NewContractBroker(t *testing.T, cfg ContractConfig) *ContractBroker {
	return brokercontract.New(t, cfg)
}

func NewExchangeBroker(t *testing.T, cfg ExchangeConfig) string {
	return brokercontract.NewExchangeBroker(t, cfg)
}
