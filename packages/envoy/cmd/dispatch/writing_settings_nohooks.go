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

func (standInModel) afterNeeded(needed []string) []string { return needed }

func (standInModel) unknown() bool { return false }

func (standInModel) aroundEndpoint(_ *modelGroup, _ string, _ func(string) string, _ func(string) error, _ *settingProblems, read func()) func() {
	return read
}

func testModelsReadSignIn(settingValues, bool) bool { return false }
