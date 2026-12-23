//go:build !testhooks

package main

// testModelGroups holds no state: only dispatchd-test can configure a test model.
type testModelGroups struct{}

// resolveWritingTestSettings reads nothing: DISPATCH_TEST_MODEL_URL and the DISPATCH_TEST_MODELS
// settings are dispatchd-test's, and refuseTestSettings has refused each of them by then, so the
// production build's model groups call their own endpoints alone.
func resolveWritingTestSettings(settingValues, *writingSettings, *settingProblems) standInModel {
	return standInModel{}
}

// refuseTestModelQuotas weighs nothing: the production build has no test model to weigh.
func refuseTestModelQuotas(writingSettings, func(modelGroupSpec, modelGroup, string, string)) {}

// testModelsReadSignIn answers false: the production build has no test model to read the shared
// Azure sign-in.
func testModelsReadSignIn(settingValues, bool) bool { return false }
