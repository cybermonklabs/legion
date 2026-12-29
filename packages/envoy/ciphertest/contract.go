package ciphertest

import (
	"testing"

	"github.com/sjawhar/envoy/internal/cipher/ciphertest/brokercontract"
	"github.com/sjawhar/envoy/internal/cipher/judge"
	"github.com/sjawhar/envoy/internal/cipher/requests"
)

type (
	ContractConfig = brokercontract.Config
	ContractBroker = brokercontract.Broker
	JudgeRun       = brokercontract.JudgeRun
	JudgeRead      = brokercontract.JudgeRead
	JudgeRunner    = brokercontract.JudgeRunner
	ExchangeConfig = brokercontract.ExchangeConfig
	ExchangeRead   = brokercontract.ExchangeRead
	JudgeDispatch  = judge.Dispatch
	JudgeData      = judge.Data
)

var (
	ErrJudgeNoIssue = judge.ErrNoIssue
	ErrJudgeNoAsk   = judge.ErrNoAsk
)

const AssigneeUnreadMessage = requests.AssigneeUnreadMessage

func NewContractBroker(t *testing.T, cfg ContractConfig) *ContractBroker {
	return brokercontract.New(t, cfg)
}

func NewExchangeBroker(t *testing.T, cfg ExchangeConfig) string {
	return brokercontract.NewExchangeBroker(t, cfg)
}
