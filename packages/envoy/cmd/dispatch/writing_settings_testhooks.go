//go:build testhooks

package main

import (
	"cmp"
	"context"
	"fmt"
	"maps"
	"slices"
	"strings"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/reviewer"
)

type writingTestSettings struct {
	TestModelURL string
	TestModels   map[string]modelGroup
}

type modelGroupTestSettings struct {
	StandIn bool
	Effort  string
}

func (g modelGroupTestSettings) effort(effort string) string { return cmp.Or(g.Effort, effort) }

func (g modelGroupTestSettings) standInToken() func(context.Context) (string, error) {
	if !g.StandIn {
		return nil
	}
	return func(context.Context) (string, error) { return "stand-in", nil }
}

type standInModel struct {
	URL     string
	Unknown bool
}

func (s standInModel) takesEndpoint() bool { return s.URL != "" || s.Unknown }

func (s standInModel) unknown() bool { return s.Unknown }

func (s standInModel) afterNeeded(needed []string) []string {
	if !s.takesEndpoint() {
		return needed
	}
	return slices.DeleteFunc(needed, func(field string) bool { return field == "ENDPOINT" || field == "KEY_FILE" })
}

func (s standInModel) aroundEndpoint(group *modelGroup, prefix string, value func(string) string, refusal func(string) error, problems *settingProblems, read func()) func() {
	if !s.takesEndpoint() {
		return read
	}
	return func() { s.giveEndpoint(group, prefix, value, refusal, problems) }
}

func (s standInModel) giveEndpoint(group *modelGroup, prefix string, value func(string) string, refusal func(string) error, problems *settingProblems) {
	if s.Unknown {
		if endpoint := value("ENDPOINT"); endpoint != "" {
			problems.invalid(prefix+"ENDPOINT", refusal(endpoint))
		}
		return
	}
	for _, field := range []string{"ENDPOINT", "KEY_FILE", "SCOPE"} {
		if value(field) != "" {
			problems.add(prefix+field, "conflict", fmt.Errorf("%s%s set beside DISPATCH_TEST_MODEL_URL: the stand-in model takes the place of the group's endpoint and credential, so set one or the other", prefix, field))
		}
	}
	group.Endpoint, group.StandIn = s.URL, true
}

var testModelsLeastCharge = leastChargeText(testModelSpec(modelKindAzure))

func resolveWritingTestSettings(env settingValues, cfg *writingSettings, problems *settingProblems) standInModel {
	refused := testHookURL(env, "DISPATCH_TEST_MODEL_URL", &cfg.TestModelURL)
	problems.invalid("DISPATCH_TEST_MODEL_URL", refused)
	standIn := standInModel{URL: cfg.TestModelURL, Unknown: refused != nil}
	if problems.stop() {
		return standIn
	}
	cfg.TestModels = resolveTestModels(env, standIn, problems)
	return standIn
}

func (s writingTestSettings) refuseTestModelQuotas(refuse func(spec modelGroupSpec, group modelGroup, ceiling, deployment string)) {
	for _, name := range slices.Sorted(maps.Keys(s.TestModels)) {
		group := s.TestModels[name]
		spec := testModelSpec(group.Kind)
		refuse(spec, group, spec.prefix+"TOKENS_PER_MINUTE", testModelsSetting)
	}
}

func testModelsReadSignIn(env settingValues, firstOnly bool) bool {
	raw := env.get(testModelsSetting)
	if firstOnly {
		for _, entry := range strings.Split(raw, ",") {
			if _, kind, found := strings.Cut(entry, "="); found && strings.TrimSpace(kind) != modelKindAnthropic {
				return true
			}
		}
		return false
	}
	seen := map[string]bool{}
	for _, entry := range strings.Split(raw, ",") {
		if entry = strings.TrimSpace(entry); entry == "" {
			continue
		}
		if parsed, err := parseTestModelEntry(entry, seen); err != nil || parsed.kind != modelKindAnthropic {
			return true
		}
	}
	return false
}

func testModelSpec(kind string) modelGroupSpec {
	return modelGroupSpec{testModelPrefixes[kind], testModelsWhose(kind), "rewrites and definitions", reviewer.DefaultOutputTokens,
		reviewerPrompts(reviewer.PurposeRewrite, reviewer.PurposeDefine)}
}

const testModelsSetting = "DISPATCH_TEST_MODELS"

var testModelPrefixes = map[string]string{
	modelKindAzure:     "DISPATCH_TEST_MODELS_AZURE_",
	modelKindAnthropic: "DISPATCH_TEST_MODELS_ANTHROPIC_",
}

func testModelsWhose(kind string) string {
	return "the " + kind + " test models'"
}

var testModelEfforts = []string{"off", "minimal", "low", "medium", "high"}

type testModelEntry struct {
	name, id, effort, kind string
}

func parseTestModelEntry(entry string, seen map[string]bool) (testModelEntry, error) {
	name, kind, found := strings.Cut(entry, "=")
	name, kind = strings.TrimSpace(name), strings.TrimSpace(kind)
	id, effort, named := strings.Cut(name, ":")
	_, known := testModelPrefixes[kind]
	switch {
	case !found || id == "" || !known:
		return testModelEntry{}, fmt.Errorf("%s names %q (expected a comma list of name=kind, each a model's name and its kind, azure or anthropic)", testModelsSetting, entry)
	case named && !slices.Contains(testModelEfforts, effort):
		return testModelEntry{}, fmt.Errorf("%s names %s, whose effort %q is not one agentloop takes (expected <id> or <id>:<effort>, the effort one of %s)",
			testModelsSetting, name, effort, strings.Join(testModelEfforts, ", "))
	case seen[name]:
		return testModelEntry{}, fmt.Errorf("%s names %s twice", testModelsSetting, name)
	}
	seen[name] = true
	return testModelEntry{name: name, id: id, effort: effort, kind: kind}, nil
}

func resolveTestModels(env settingValues, standIn standInModel, problems *settingProblems) map[string]modelGroup {
	raw := strings.TrimSpace(env.get(testModelsSetting))
	read := problems
	if !problems.firstOnly {
		read = &settingProblems{logger: problems.logger}
	}
	models := map[string]modelGroup{}
	kinds := map[string]modelGroup{}
	seen := map[string]bool{}
	for _, entry := range strings.Split(raw, ",") {
		if entry = strings.TrimSpace(entry); entry == "" {
			continue
		}
		parsed, err := parseTestModelEntry(entry, seen)
		if err != nil {
			read.invalid(testModelsSetting, err)
			continue
		}
		group, resolved := kinds[parsed.kind]
		if !resolved {
			group = resolveTestModelKind(env, testModelPrefixes[parsed.kind], parsed.kind, standIn, read)
			kinds[parsed.kind] = group
		}
		group.Deployment, group.Effort = parsed.id, parsed.effort
		models[parsed.name] = group
		if read.stop() {
			return nil
		}
	}
	refused := read.has(testModelsSetting)
	if read != problems && refused {
		for _, problem := range read.found {
			if problem.Name == testModelsSetting {
				problems.found = append(problems.found, problem)
			}
		}
		ceilings := map[string]modelGroup{}
		for _, kind := range slices.Sorted(maps.Keys(testModelPrefixes)) {
			prefix := testModelPrefixes[kind]
			set := settingsSet(env, prefix)
			if len(set) == 0 {
				continue
			}
			listed := settingProblems{logger: problems.logger}
			group := resolveTestModelKind(env, prefix, kind, standIn, &listed)
			for _, problem := range listed.found {
				if slices.Contains(set, problem.Name) {
					problems.found = append(problems.found, problem)
				}
			}
			if group.TokensPerMinute > 0 {
				ceilings[kind] = modelGroup{Kind: kind, TokensPerMinute: group.TokensPerMinute}
			}
		}
		return ceilings
	}
	if read != problems {
		problems.found = append(problems.found, read.found...)
	}
	if !refused {
		refuseUnlistedTestModelKinds(env, kinds, problems)
	}
	if len(models) == 0 {
		return nil
	}
	return models
}

func refuseUnlistedTestModelKinds(env settingValues, listed map[string]modelGroup, problems *settingProblems) {
	for _, kind := range slices.Sorted(maps.Keys(testModelPrefixes)) {
		if _, ok := listed[kind]; ok {
			continue
		}
		if set := settingsSet(env, testModelPrefixes[kind]); len(set) > 0 {
			problems.group("conflict", fmt.Errorf("%s set, but %s names no %s model", strings.Join(set, ", "), testModelsSetting, kind), set...)
		}
	}
}

func resolveTestModelKind(env settingValues, prefix, kind string, standIn standInModel, problems *settingProblems) modelGroup {
	whose := testModelsWhose(kind)
	if len(settingsSet(env, prefix)) == 0 {
		missing := []string{prefix + "TOKENS_PER_MINUTE"}
		if !standIn.takesEndpoint() {
			missing = append(missing, prefix+"ENDPOINT")
			if kind == modelKindAnthropic {
				missing = append(missing, prefix+"KEY_FILE")
			}
		}
		problems.group("required", fmt.Errorf("%s names an %s model, but no %s* setting is set: %s group is set whole or not at all", testModelsSetting, kind, prefix, whose), missing...)
		return modelGroup{Kind: kind}
	}
	asGroup := maps.Clone(env)
	for _, field := range []string{"ENDPOINT", "API_VERSION", "SCOPE", "KEY_FILE", "TOKENS_PER_MINUTE"} {
		if _, listed := asGroup[prefix+field]; !listed {
			asGroup[prefix+field] = settingValue{}
		}
	}
	asGroup[prefix+"KIND"] = settingValue{value: kind, set: true}
	asGroup[prefix+"DEPLOYMENT"] = settingValue{value: testModelsSetting, set: true}
	return resolveModelGroup(asGroup, prefix, whose, kind, standIn, problems)
}
