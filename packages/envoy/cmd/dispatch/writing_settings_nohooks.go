//go:build !testhooks

package main

type writingTestSettings struct{}

func resolveWritingTestSettings(settingValues, *writingSettings, *settingProblems) standInModel {
	return standInModel{}
}

func refuseTestModelQuotas(writingSettings, func(modelGroupSpec, modelGroup, string, string)) {}

func testModelsReadSignIn(settingValues, bool) bool { return false }
