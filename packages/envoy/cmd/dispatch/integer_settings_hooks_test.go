//go:build testhooks

package main

import (
	"strconv"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store"
)

func init() {
	taggedIntegerSettingCases["DISPATCH_TEST_HNSW_FREEZE_THRESHOLD"] = integerSettingCase{digits: "150000000"}
	taggedIntegerSettingCases["DISPATCH_TEST_POOL_BUDGET"] = integerSettingCase{digits: strconv.Itoa(store.MinBudget())}
	taggedIntegerSettingCases["DISPATCH_TEST_MODELS_AZURE_TOKENS_PER_MINUTE"] = integerSettingCase{beside: testModelsEnv(nil), digits: "60000"}
	taggedIntegerSettingCases["DISPATCH_TEST_MODELS_ANTHROPIC_TOKENS_PER_MINUTE"] = integerSettingCase{beside: testModelsEnv(nil), digits: "40000"}
}
