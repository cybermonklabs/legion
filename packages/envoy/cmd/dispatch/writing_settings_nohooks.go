//go:build !testhooks

package main

import "context"

type writingTestSettings struct{}

type modelGroupTestSettings struct{}

type standInModel struct{}

func resolveWritingTestSettings(settingValues, *writingSettings, *settingProblems) standInModel {
	return standInModel{}
}

func (writingTestSettings) refuseTestModelQuotas(func(modelGroupSpec, modelGroup, string, string)) {}

func (modelGroupTestSettings) effort(effort string) string { return effort }

func (modelGroupTestSettings) standInToken() func(context.Context) (string, error) { return nil }

func (standInModel) takesEndpoint() bool { return false }

func (standInModel) unknown() bool { return false }

func (standInModel) giveEndpoint(*modelGroup, string, func(string) string, func(string) error, *settingProblems) {
}

func testModelsReadSignIn(settingValues, bool) bool { return false }
