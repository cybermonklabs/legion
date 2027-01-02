//go:build testhooks

package main

func init() {
	taggedFileSettingCases["DISPATCH_TEST_MODELS_ANTHROPIC_KEY_FILE"] = fileSettingCase{
		inMode: func(o map[string]string) map[string]string {
			return signInEnvironment(withOverrides(mapWithout(testModelsEnv(nil), "DISPATCH_TEST_MODELS_ANTHROPIC_KEY_FILE"), o))
		},
		outOfMode:               signInEnvironment,
		outOfModeMissingRefusal: "DISPATCH_TEST_MODELS_ANTHROPIC_KEY_FILE set, but DISPATCH_TEST_MODELS names no anthropic model",
	}
	taggedFileSettingCases["DISPATCH_TEST_GOING_FROZEN_SEARCH_FILE"] = fileSettingCase{
		inMode:         signInEnvironment,
		outOfMode:      signInEnvironment,
		alwaysRead:     true,
		validFileValue: `{"words":"fixture search","reads":[{"answer":{}}]}`,
	}
}
