//go:build testhooks

package main

import (
	"fmt"
	"maps"
	"slices"
	"strings"

	"github.com/sjawhar/envoy/internal/dispatch/reviewer"
)

// writing_settings_testhooks.go holds dispatchd-test's part of the settings of Rewrite and Define:
// the stand-in model (DISPATCH_TEST_MODEL_URL) and the test models a request may name in its
// Dispatch-Test-Model header (DISPATCH_TEST_MODELS, DISPATCH_TEST_MODELS_<KIND>_*). The production
// build refuses each of those settings by name (refuseTestSettings), and its twins
// (writing_settings_nohooks.go) read none of them.

// testModelGroups is dispatchd-test's configured models, by the name a request may select.
// The production build's twin is empty.
type testModelGroups map[string]modelGroup

// The least the calls of the test models are charged under the default rule sets, as the
// DISPATCH_TEST_MODELS_<KIND>_TOKENS_PER_MINUTE rows state it.
var testModelsLeastCharge = leastChargeText(testModelSpec(modelKindAzure))

// resolveWritingTestSettings reads dispatchd-test's settings of Rewrite and Define into cfg: the
// stand-in model every set group then calls (DISPATCH_TEST_MODEL_URL), and the test models
// (resolveTestModels), and returns the stand-in as a model group reads it. resolveWritingSettings
// calls it before it reads any model group, since a group beside the stand-in reads its settings
// otherwise. A stand-in URL it refuses, which only config check and migrate read on beside, reads
// as unknown (standInModel).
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

// refuseTestModelQuotas weighs each test model's ceiling and its deployment's quota as
// refuseQuotaNoCallFits weighs Rewrite and Define's group, with refuse, its weighing of one group.
func refuseTestModelQuotas(cfg writingSettings, refuse func(spec modelGroupSpec, group modelGroup, ceiling, deployment string)) {
	for _, name := range slices.Sorted(maps.Keys(cfg.TestModels)) {
		group := cfg.TestModels[name]
		// A test model's kind is never withheld: resolveTestModelKind sets it, and beside a
		// refused list resolveTestModels does, so no refusal of the group names it.
		spec := testModelSpec(group.Kind)
		refuse(spec, group, spec.prefix+"TOKENS_PER_MINUTE", testModelsSetting)
	}
}

// testModelsReadSignIn reports whether DISPATCH_TEST_MODELS lists a model whose kind is not
// anthropic, which reads the shared Azure sign-in (modelGroupsReadSignIn). The boot (firstOnly)
// counts each entry of the list as given, whose own refusal it reads after. Config check and
// migrate count what holds whatever the list is fixed to: a list parseTestModelEntry refuses may
// be fixed to list an azure model, so it reads the sign-in, and a list it takes reads it where it
// lists an azure model.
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

// testModelEntry is one entry of DISPATCH_TEST_MODELS, name=kind: the model's name, the id and the
// effort the name holds (`<id>` or `<id>:<effort>`), and its kind.
type testModelEntry struct {
	name, id, effort, kind string
}

// parseTestModelEntry reads entry, one entry of DISPATCH_TEST_MODELS, trimmed and not empty. It
// refuses an entry that is not name=kind with a name that holds an id and a kind that is azure or
// anthropic, a name whose effort is not one of testModelEfforts, and a name seen holds; it adds
// the name of an entry it takes to seen. It reads nothing else, so resolveTestModels and
// modelGroupsReadSignIn refuse a list alike.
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

// resolveTestModels reads DISPATCH_TEST_MODELS: a comma list of name=kind, each name once, kind
// azure or anthropic. A name is a model's id, or `<id>:<effort>`
// with effort one of testModelEfforts, which asks that model for that effort; an effort not in
// that list is refused, naming it (parseTestModelEntry). The test models of one kind are that
// kind's DISPATCH_TEST_MODELS_<KIND>_* settings read as a model group of the kind
// (resolveTestModelKind), each with its name's id as the deployment its requests name. The
// settings of a kind that no listed model has are refused. Unset, it is nil.
//
// The boot stops at its first refusal. Config check and migrate read on beside a refused list and
// name what every fix of it refuses. A fix may list each kind and each model or leave it out, so
// they hold no model a request may name, and name a set setting of a kind where the kind's listed reading refuses it
// (resolveTestModelKind): a malformed ceiling, an endpoint the kind refuses, and an endpoint, a
// key file or a scope set beside the stand-in model. A fix that leaves the kind out refuses each
// of its set settings, so each of those is refused whatever the list is fixed to. So is a ceiling
// that parsed but that no call of its kind fits in: a fix that lists the kind weighs the ceiling
// against the least a call of the kind is charged, whatever model it names (testModelSpec), so
// they hold each kind's ceiling alone, keyed by the kind, as a group with no endpoint and no
// deployment, which refuseQuotaNoCallFits weighs as it weighs a listed model.
func resolveTestModels(env settingValues, standIn standInModel, problems *settingProblems) map[string]modelGroup {
	raw := strings.TrimSpace(env.get(testModelsSetting))
	// The boot reads the list into problems. Config check and migrate read it into a collector of
	// its own, so that beside a refusal of the list they keep only what every fix refuses.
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
		// Each kind's listed reading goes to a collector of its own, so that only what it refuses
		// among the kind's set settings reaches problems: a fix that leaves the kind out refuses
		// each of them as set, so whatever the listed reading refuses of them every fix refuses.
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

// refuseUnlistedTestModelKinds refuses the settings set of each kind of test model that listed
// does not hold, which no listed model reads.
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

// resolveTestModelKind reads the settings of the test models of kind under prefix as
// resolveModelGroup reads a model group of that kind, so it refuses each shape a group is refused
// for: its endpoint, an anthropic model's key file and the ceiling are needed, and beside the
// stand-in model the ceiling alone, every call then going to the stand-in, as beside a stand-in
// that is unknown (standInModel), which may take their place. A kind has no row for a field its
// group would not read (an azure key file, an anthropic api-version or scope), so each such field
// reads as unset. A kind none of whose settings is set comes back refused with its kind alone, so
// the quota list is still weighed for its models.
func resolveTestModelKind(env settingValues, prefix, kind string, standIn standInModel, problems *settingProblems) modelGroup {
	whose := testModelsWhose(kind)
	if len(settingsSet(env, prefix)) == 0 {
		missing := []string{prefix + "TOKENS_PER_MINUTE"}
		if standIn.URL == "" && !standIn.Unknown {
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
