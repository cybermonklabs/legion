//go:build testhooks

package main

import (
	"strconv"

	"github.com/sjawhar/envoy/internal/dispatch/store"
)

func init() {
	taggedFileSettingCases["DISPATCH_TEST_MODELS_ANTHROPIC_KEY_FILE"] = fileSettingCase{
		inMode: func(o map[string]string) map[string]string {
			return signInEnvironment(withOverrides(mapWithout(testModelsEnv(nil), "DISPATCH_TEST_MODELS_ANTHROPIC_KEY_FILE"), o))
		},
		outOfMode:               signInEnvironment,
		outOfModeMissingRefusal: "DISPATCH_TEST_MODELS_ANTHROPIC_KEY_FILE set, but DISPATCH_TEST_MODELS names no anthropic model",
	}
	taggedFileSettingCases["DISPATCH_TEST_GOING_FROZEN_SEARCH_FILE"] = fileSettingCase{
		inMode:     signInEnvironment,
		outOfMode:  signInEnvironment,
		alwaysRead: true,
	}
	taggedIntegerSettingCases["DISPATCH_TEST_HNSW_FREEZE_THRESHOLD"] = integerSettingCase{digits: "150000000"}
	taggedIntegerSettingCases["DISPATCH_TEST_LARGE_TABLE_BYTES"] = integerSettingCase{digits: "4096"}
	taggedIntegerSettingCases["DISPATCH_TEST_POOL_BUDGET"] = integerSettingCase{digits: strconv.Itoa(store.MinBudget())}
	taggedIntegerSettingCases["DISPATCH_TEST_MODELS_AZURE_TOKENS_PER_MINUTE"] = integerSettingCase{beside: testModelsEnv(nil), digits: "60000"}
	taggedIntegerSettingCases["DISPATCH_TEST_MODELS_ANTHROPIC_TOKENS_PER_MINUTE"] = integerSettingCase{beside: testModelsEnv(nil), digits: "40000"}
}
