//go:build testhooks

package main

import (
	"fmt"
	"maps"
	"slices"
	"strings"

	"github.com/sjawhar/envoy/internal/dispatch/reviewer"
)

// testModelGroups is dispatchd-test's configured models, by the name a request may select.
// The production build's twin is empty.
type testModelGroups map[string]modelGroup

// writing_settings_testhooks.go holds dispatchd-test's part of the settings of Rewrite and Define:
// the stand-in model (DISPATCH_TEST_MODEL_URL) and the test models a request may name in its
// Dispatch-Test-Model header (DISPATCH_TEST_MODELS, DISPATCH_TEST_MODELS_<KIND>_*). The production
// build refuses each of those settings by name (refuseTestSettings), and its twins
// (writing_settings_nohooks.go) read none of them.

// The least the calls of the test models are charged under the default rule sets, as the
// DISPATCH_TEST_MODELS_<KIND>_TOKENS_PER_MINUTE rows state it.
var testModelsLeastCharge = leastChargeText(testModelSpec(modelKindAzure))

// resolveWritingTestSettings reads dispatchd-test's settings of Rewrite and Define into cfg: the
// stand-in model every set group then calls (DISPATCH_TEST_MODEL_URL), and the test models
// (resolveTestModels). resolveWritingSettings calls it before it reads any model group, since a
// group beside the stand-in reads its settings otherwise.
func resolveWritingTestSettings(env settingValues, cfg *writingSettings) error {
	if err := testHookURL(env, "DISPATCH_TEST_MODEL_URL", &cfg.TestModelURL); err != nil {
		return err
	}
	var err error
	cfg.TestModels, err = resolveTestModels(env, cfg.TestModelURL)
	return err
}

// refuseTestModelQuotas weighs each test model's ceiling and its deployment's quota as
// refuseQuotaNoCallFits weighs Rewrite and Define's group, with refuse, its weighing of one group.
func refuseTestModelQuotas(cfg writingSettings, refuse func(spec modelGroupSpec, group modelGroup, ceiling, deployment string) error) error {
	for _, name := range slices.Sorted(maps.Keys(cfg.TestModels)) {
		group := cfg.TestModels[name]
		spec := testModelSpec(group.Kind)
		if err := refuse(spec, group, spec.prefix+"TOKENS_PER_MINUTE", testModelsSetting); err != nil {
			return err
		}
	}
	return nil
}

// testModelsReadSignIn reports whether DISPATCH_TEST_MODELS lists a model whose kind is not
// anthropic, which reads the shared Azure sign-in (modelGroupsReadSignIn).
func testModelsReadSignIn(env settingValues) bool {
	for _, entry := range strings.Split(env.get(testModelsSetting), ",") {
		if _, kind, found := strings.Cut(entry, "="); found && strings.TrimSpace(kind) != modelKindAnthropic {
			return true
		}
	}
	return false
}

// testModelSpec is the spec of the test models of kind (DISPATCH_TEST_MODELS_<KIND>_*). A test
// model is named in place of Rewrite and Define's group, so it sends rewrites and definitions too.
func testModelSpec(kind string) modelGroupSpec {
	return modelGroupSpec{testModelPrefixes[kind], testModelsWhose(kind), "rewrites and definitions", reviewer.DefaultOutputTokens,
		reviewerPrompts(reviewer.PurposeRewrite, reviewer.PurposeDefine)}
}

// testModelsSetting lists the models a test request may name in its Dispatch-Test-Model header.
const testModelsSetting = "DISPATCH_TEST_MODELS"

// testModelPrefixes are the prefixes of the settings of the test models of each kind
// (DISPATCH_TEST_MODELS_<KIND>_*): where a test model of the kind is called, with what credential,
// and the ceiling of its share of its deployment.
var testModelPrefixes = map[string]string{
	modelKindAzure:     "DISPATCH_TEST_MODELS_AZURE_",
	modelKindAnthropic: "DISPATCH_TEST_MODELS_ANTHROPIC_",
}

// testModelsWhose is whose group the test models of kind are, as a refusal names it.
func testModelsWhose(kind string) string {
	return "the " + kind + " test models'"
}

// testModelEfforts are the reasoning efforts a test model's name may ask for: the words agentloop
// reads on each protocol it speaks. off asks for no reasoning (OpenAI's protocols send it as
// `none`, Anthropic's turn thinking off), minimal is Anthropic's low, and low, medium and high are
// each provider's own.
var testModelEfforts = []string{"off", "minimal", "low", "medium", "high"}

// resolveTestModels reads DISPATCH_TEST_MODELS: a comma list of name=kind, each name once, kind
// azure or anthropic. A name is a model's id, or `<id>:<effort>` with effort one of
// testModelEfforts, which asks that model for that effort; an effort not in that list is refused,
// naming it. The test models of one kind are that kind's DISPATCH_TEST_MODELS_<KIND>_* settings
// read as a model group of the kind (resolveTestModelKind), each with its name's id as the
// deployment its requests name. The settings of a kind that no listed model has are refused.
// Unset, it is nil.
func resolveTestModels(env settingValues, testModelURL string) (map[string]modelGroup, error) {
	raw := strings.TrimSpace(env.get(testModelsSetting))
	models := map[string]modelGroup{}
	kinds := map[string]modelGroup{}
	for _, entry := range strings.Split(raw, ",") {
		if entry = strings.TrimSpace(entry); entry == "" {
			continue
		}
		name, kind, found := strings.Cut(entry, "=")
		name, kind = strings.TrimSpace(name), strings.TrimSpace(kind)
		id, effort, named := strings.Cut(name, ":")
		prefix, known := testModelPrefixes[kind]
		if !found || id == "" || !known {
			return nil, fmt.Errorf("%s names %q (expected a comma list of name=kind, each a model's name and its kind, azure or anthropic)", testModelsSetting, entry)
		}
		if named && !slices.Contains(testModelEfforts, effort) {
			return nil, fmt.Errorf("%s names %s, whose effort %q is not one agentloop takes (expected <id> or <id>:<effort>, the effort one of %s)",
				testModelsSetting, name, effort, strings.Join(testModelEfforts, ", "))
		}
		if _, twice := models[name]; twice {
			return nil, fmt.Errorf("%s names %s twice", testModelsSetting, name)
		}
		group, resolved := kinds[kind]
		if !resolved {
			var err error
			if group, err = resolveTestModelKind(env, prefix, kind, testModelURL); err != nil {
				return nil, err
			}
			kinds[kind] = group
		}
		group.Deployment, group.Effort = id, effort
		models[name] = group
	}
	for kind, prefix := range testModelPrefixes {
		if _, listed := kinds[kind]; !listed {
			if set := settingsSet(env, prefix); len(set) > 0 {
				return nil, fmt.Errorf("%s set, but %s names no %s model", strings.Join(set, ", "), testModelsSetting, kind)
			}
		}
	}
	if len(models) == 0 {
		return nil, nil
	}
	return models, nil
}

// resolveTestModelKind reads the settings of the test models of kind under prefix as
// resolveModelGroup reads a model group of that kind, so it refuses each shape a group is refused
// for: its endpoint, an anthropic model's key file and the ceiling are needed, and beside the
// stand-in model (testModelURL) the ceiling alone, every call then going to the stand-in. A kind
// has no row for a field its group would not read (an azure key file, an anthropic api-version or
// scope), so each such field reads as unset.
func resolveTestModelKind(env settingValues, prefix, kind, testModelURL string) (modelGroup, error) {
	whose := testModelsWhose(kind)
	if len(settingsSet(env, prefix)) == 0 {
		return modelGroup{}, fmt.Errorf("%s names an %s model, but no %s* setting is set: %s group is set whole or not at all", testModelsSetting, kind, prefix, whose)
	}
	asGroup := maps.Clone(env)
	for _, field := range []string{"ENDPOINT", "API_VERSION", "SCOPE", "KEY_FILE", "TOKENS_PER_MINUTE"} {
		if _, listed := asGroup[prefix+field]; !listed {
			asGroup[prefix+field] = settingValue{}
		}
	}
	asGroup[prefix+"KIND"] = settingValue{value: kind, set: true}
	asGroup[prefix+"DEPLOYMENT"] = settingValue{value: testModelsSetting, set: true}
	return resolveModelGroup(asGroup, prefix, whose, testModelURL)
}
