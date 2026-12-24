package main

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"net/url"
	"os"
	"slices"
	"strconv"
	"strings"
	"sync"

	"github.com/sjawhar/envoy/agentloop"
	_ "github.com/sjawhar/envoy/agentloop/protocols"
	"github.com/sjawhar/envoy/going"
	"github.com/sjawhar/envoy/internal/dispatch/embed"
	"github.com/sjawhar/envoy/internal/dispatch/modelpace"
	"github.com/sjawhar/envoy/internal/dispatch/reviewer"
	"github.com/sjawhar/envoy/internal/redact"
)

const (
	modelKindAzure     = "azure"
	modelKindAnthropic = "anthropic"
)

type modelGroupSpec struct {
	prefix, whose, calls string
	replyBound           int
	leastPrompt          func(rules []reviewer.RuleSet) (int, error)
	soleKind             string
	listed               bool
	ruleChargeBounds     func() (int, int, error)
}

var rewriteDefineModelSpec = (modelGroupSpec{
	prefix: "DISPATCH_REWRITE_DEFINE_MODEL_", whose: "Rewrite and Define's", calls: "rewrites and definitions",
	replyBound: reviewer.DefaultOutputTokens, leastPrompt: reviewerPrompts(reviewer.PurposeRewrite, reviewer.PurposeDefine),
}).withRules()

var commandBarModelSpec = modelGroupSpec{
	prefix: "DISPATCH_COMMAND_BAR_MODEL_", whose: "the command bar's", calls: "short answers",
	leastPrompt: func([]reviewer.RuleSet) (int, error) { return going.LeastCallChars(), nil }, soleKind: modelKindAnthropic,
}

func reviewerPrompts(purposes ...string) func([]reviewer.RuleSet) (int, error) {
	return func(rules []reviewer.RuleSet) (int, error) {
		return reviewer.LeastSystemPromptRunes(rules, purposes...)
	}
}

func testModelSpec(kind string) modelGroupSpec {
	spec := rewriteDefineModelSpec
	spec.prefix, spec.whose, spec.soleKind, spec.listed = testModelPrefixes[kind], testModelsWhose(kind), kind, true
	return spec
}

func (s modelGroupSpec) leastCharge(rules []reviewer.RuleSet) (int, error) {
	least, err := s.leastPrompt(rules)
	if err != nil {
		return 0, fmt.Errorf("%s %s' shortest system prompt: %w", s.whose, s.calls, err)
	}
	return modelpace.Charge(least, s.replyBound), nil
}

func (s modelGroupSpec) withRules() modelGroupSpec {
	bounds := sync.OnceValues(func() ([2]int, error) {
		least, most, err := s.chargeBounds()
		return [2]int{least, most}, err
	})
	s.ruleChargeBounds = func() (int, int, error) {
		charges, err := bounds()
		return charges[0], charges[1], err
	}
	return s
}

func (s modelGroupSpec) chargeBounds() (int, int, error) {
	sets := reviewer.AllRuleSets
	rules := make([]reviewer.RuleSet, 0, len(sets))
	least, most := -1, 0
	for subset := range 1 << len(sets) {
		rules = rules[:0]
		for i, set := range sets {
			if subset&(1<<i) != 0 {
				rules = append(rules, set)
			}
		}
		charge, err := s.leastCharge(rules)
		if err != nil {
			return 0, 0, err
		}
		if least < 0 || charge < least {
			least = charge
		}
		most = max(most, charge)
	}
	return least, most, nil
}

var (
	rewriteDefineReplyBound  = strconv.Itoa(rewriteDefineModelSpec.replyBound)
	rewriteDefineLeastCharge = leastChargeText(rewriteDefineModelSpec)
	testModelsLeastCharge    = leastChargeText(testModelSpec(modelKindAzure))
	commandBarLeastCharge    = leastChargeText(commandBarModelSpec)
)

const quotaServesNoCall = "each call is charged its prompt's estimated tokens and its whole reply bound before it is sent, so a minute's quota no larger could serve no call"

func ceilingServesNoCall(setting string, tokens int, charged string) error {
	return fmt.Errorf("%s=%d is not more than %s: %s", setting, tokens, charged, quotaServesNoCall)
}

func leastChargeText(spec modelGroupSpec) string {
	charge, err := spec.leastCharge(reviewer.DefaultRules)
	if err != nil {
		panic(err)
	}
	return strconv.Itoa(charge)
}

func ruleSetNames(sets ...reviewer.RuleSet) []string {
	names := make([]string, len(sets))
	for i, set := range sets {
		names[i] = string(set)
	}
	return names
}

type writingSettings struct {
	ReviewerRules      []reviewer.RuleSet
	RewriteDefineModel modelGroup
	CommandBarModel    modelGroup
	DeploymentQuotas   map[string]int
	TestModelURL       string
	TestModels         map[string]modelGroup
}

type modelGroup struct {
	Kind            string
	Endpoint        string
	Deployment      string
	APIVersion      string
	Scope           string
	KeyFile         string
	TokensPerMinute int
	TenantID        string
	ClientID        string
	FederatedToken  string
	StandIn         bool
	Effort          string
}

const standInToken = "stand-in"

func (g modelGroup) agentloopModel() (agentloop.Model, error) {
	var token func(context.Context) (string, error)
	switch {
	case g.StandIn:
		token = func(context.Context) (string, error) { return standInToken, nil }
	case g.Kind == modelKindAzure:
		source, err := embed.NewEntraTokenSource(embed.EntraConfig{
			TenantID: g.TenantID, ClientID: g.ClientID, TokenFile: g.FederatedToken, Scope: g.Scope,
		})
		if err != nil {
			return agentloop.Model{}, err
		}
		token = source.Token
	case g.Kind == modelKindAnthropic:
		keyFile := g.KeyFile
		token = func(context.Context) (string, error) {
			key, err := os.ReadFile(keyFile)
			if err != nil {
				return "", fmt.Errorf("read the model group's key file: %w", err)
			}
			return strings.TrimSpace(string(key)), nil
		}
	}
	endpoint := agentloop.Endpoint{BaseURL: strings.TrimRight(g.Endpoint, "/"), Token: token}
	var effort string
	switch g.Kind {
	case modelKindAzure:
		endpoint.Kind = agentloop.OpenAIChat
		if g.APIVersion != "" {
			endpoint.Query = url.Values{"api-version": {g.APIVersion}}
		}
		effort = ""
	case modelKindAnthropic:
		endpoint.Kind = agentloop.AnthropicMessages
		effort = "off"
	default:
		return agentloop.Model{}, fmt.Errorf("a model group of kind %q calls no model", g.Kind)
	}
	if g.Effort != "" {
		effort = g.Effort
	}
	return agentloop.Model{Endpoint: endpoint, ID: g.Deployment, Effort: effort}, nil
}

func (g modelGroup) share() (modelpace.Share, error) {
	deployment, err := pacedDeployment(g.Kind, g.Endpoint, g.Deployment)
	if err != nil {
		return modelpace.Share{}, fmt.Errorf("the model group's endpoint %q is not a URL", g.Endpoint)
	}
	return modelpace.Share{Deployment: deployment, TokensPerMinute: g.TokensPerMinute}, nil
}

func (g modelGroup) pace(pacer *modelpace.Pacer) (*modelpace.Caller, error) {
	share, err := g.share()
	if err != nil {
		return nil, err
	}
	return pacer.Join(share), nil
}

func resolveWritingSettings(env settingValues, problems *settingProblems) writingSettings {
	var cfg writingSettings
	problems.judge(env, "DISPATCH_TEST_MODEL_URL", "invalid", func(env settingValues) error {
		return testHookURL(env, "DISPATCH_TEST_MODEL_URL", &cfg.TestModelURL)
	})
	problems.judge(env, "DISPATCH_REVIEWER_RULES", "invalid", func(env settingValues) error {
		var err error
		cfg.ReviewerRules, err = listSetting(env, "DISPATCH_REVIEWER_RULES", reviewer.AllRuleSets, reviewer.DefaultRules)
		return err
	})
	problems.judge(env, deploymentQuotasSetting, "invalid", func(env settingValues) error {
		var err error
		cfg.DeploymentQuotas, err = deploymentQuotas(env)
		return err
	})
	cfg.TestModels = resolveTestModels(env, problems)
	cfg.RewriteDefineModel = resolveModelGroup(env, rewriteDefineModelSpec, problems)
	cfg.CommandBarModel = resolveModelGroup(env, commandBarModelSpec, problems)
	refuseQuotaNoCallFits(env, problems)
	return cfg
}

func quotaChargeText(spec modelGroupSpec, least int, under string) string {
	bound := fmt.Sprintf("a reply bound of %d tokens and the shortest system prompt of those calls", spec.replyBound)
	if spec.replyBound == 0 {
		bound = "what every one of those calls sends, and no reply bound"
	}
	return fmt.Sprintf("%d, the least %s %s are charged%s (%s)", least, spec.whose, spec.calls, under, bound)
}

func quotaLeastCharge(env settingValues, spec modelGroupSpec, invariant bool, tokens int) (int, string, error) {
	if spec.ruleChargeBounds == nil {
		least, err := spec.leastCharge(nil)
		return least, "", err
	}
	least, most, err := spec.ruleChargeBounds()
	if err != nil {
		return 0, "", err
	}
	if invariant || tokens <= least {
		return least, " under any rule sets", nil
	}
	if tokens > most {
		return most, " under any rule sets", nil
	}
	rules, err := listSetting(env, "DISPATCH_REVIEWER_RULES", reviewer.AllRuleSets, reviewer.DefaultRules)
	if err != nil {
		return least, " under any rule sets", nil
	}
	least, err = spec.leastCharge(rules)
	return least, "", err
}

func refuseQuotaNoCallFits(env settingValues, problems *settingProblems) {
	for _, spec := range []modelGroupSpec{rewriteDefineModelSpec, commandBarModelSpec, testModelSpec(modelKindAnthropic), testModelSpec(modelKindAzure)} {
		ceiling := spec.prefix + "TOKENS_PER_MINUTE"
		for _, invariant := range []bool{true, false} {
			if !invariant && spec.ruleChargeBounds == nil {
				continue
			}
			problems.judge(env, ceiling, "invalid", func(env settingValues) error {
				tokens, err := positiveSetting(env, ceiling)
				if err != nil || tokens == 0 {
					return nil
				}
				least, under, err := quotaLeastCharge(env, spec, invariant, tokens)
				if err != nil {
					return err
				}
				if tokens <= least {
					return ceilingServesNoCall(ceiling, tokens, quotaChargeText(spec, least, under))
				}
				return nil
			})
			problems.judge(env, deploymentQuotasSetting, "invalid", func(env settingValues) error {
				quotas, err := deploymentQuotas(env)
				if err != nil || len(quotas) == 0 {
					return nil
				}
				deployment := spec.prefix + "DEPLOYMENT"
				var names []string
				if spec.listed {
					deployment = testModelsSetting
					for _, entry := range testModelsOfKind(env, spec.soleKind) {
						names = append(names, entry.id)
					}
				} else {
					names = append(names, strings.TrimSpace(env.get(deployment)))
				}
				leastQuota := 0
				for _, name := range names {
					if quota, set := quotas[name]; set && (leastQuota == 0 || quota < leastQuota) {
						leastQuota = quota
					}
				}
				if leastQuota == 0 {
					return nil
				}
				least, under, err := quotaLeastCharge(env, spec, invariant, leastQuota)
				if err != nil {
					return err
				}
				for _, name := range names {
					if quota, set := quotas[name]; set && quota <= least {
						return fmt.Errorf("%s names %s=%d, not more than %s, which go to that deployment (%s): %s",
							deploymentQuotasSetting, name, quota, quotaChargeText(spec, least, under), deployment, quotaServesNoCall)
					}
				}
				return nil
			})
		}
	}
}

func pacedDeployment(kind, endpoint, name string) (modelpace.Deployment, error) {
	parsed, err := url.Parse(endpoint)
	if err != nil {
		return modelpace.Deployment{}, err
	}
	return modelpace.Deployment{Kind: kind, Host: parsed.Host, Name: name}, nil
}

type azureModelReading int

const (
	noAzureModel azureModelReading = iota
	azureTestModel
	azureRewriteDefine
)

func (reading azureModelReading) String() string {
	switch reading {
	case azureTestModel:
		return testModelsSetting
	case azureRewriteDefine:
		return rewriteDefineModelSpec.prefix + "KIND=azure"
	}
	return ""
}

func modelSignInReader(env settingValues) azureModelReading {
	unrecorded := env.unrecorded()
	if standIn, _ := usableStandIn(unrecorded); standIn != "" {
		if azureModelReader(unrecorded) != noAzureModel {
			_, _ = usableStandIn(env)
		}
		return noAzureModel
	}
	reader := azureModelReader(env)
	if reader != noAzureModel {
		_, _ = usableStandIn(env)
	}
	return reader
}

func azureModelReader(env settingValues) azureModelReading {
	if kind, _ := env.fact(rewriteDefineModelSpec.prefix+"KIND", nil); strings.TrimSpace(kind) != modelKindAzure {
		if entries := testModelsOfKind(env, modelKindAzure); len(entries) > 0 {
			return azureTestModel
		}
	}
	kind, _ := modelGroupKind(env, rewriteDefineModelSpec)
	switch kind {
	case modelKindAzure:
		return azureRewriteDefine
	case "":
		// An unset kind is required once any other member of the group is set and
		// accepted, so the members decide the kind together and are read jointly.
		settingsSet(env, rewriteDefineModelSpec.prefix)
	}
	return noAzureModel
}

func usableStandIn(env settingValues) (string, error) {
	const name = "DISPATCH_TEST_MODEL_URL"
	if raw, _ := env.fact(name, nil); strings.TrimSpace(raw) == "" {
		return "", nil
	}
	if env.get("DISPATCH_TEST_HOOKS") != "1" {
		return "", nil
	}
	var standIn string
	err := testHookURL(env, name, &standIn)
	return standIn, err
}

func signInHasNoReader(env settingValues, problems *settingProblems) {
	signIn := readAzureSignIn(env)
	for _, name := range append(slices.Clone(signIn.set), signIn.missing...) {
		problems.judge(env, name, "conflict", func(env settingValues) error {
			if strings.TrimSpace(env.get(name)) == "" {
				return nil
			}
			if place, _ := env.fact("DISPATCH_EMBEDDER", nil); strings.TrimSpace(place) == embed.PlaceAzure {
				return nil
			}
			const keySetting = "DISPATCH_AZURE_EMBED_KEY"
			key, _ := env.fact(keySetting, nil)
			if strings.TrimSpace(key) == "" || modelSignInReader(env) != noAzureModel {
				return nil
			}
			// The conflict waits on the embedder: a repair of it to azure makes the embedder the sign-in's reader.
			if strings.TrimSpace(env.get("DISPATCH_EMBEDDER")) == embed.PlaceAzure {
				return nil
			}
			return azureCredentialConflict(keySetting, azureSignInPresent(env))
		})
		problems.judge(env, name, "conflict", func(env settingValues) error {
			if strings.TrimSpace(env.get(name)) == "" {
				return nil
			}
			if place, _ := env.fact("DISPATCH_EMBEDDER", nil); strings.TrimSpace(place) == embed.PlaceAzure {
				return nil
			}
			const keyFileSetting = "DISPATCH_AZURE_EMBED_KEY_FILE"
			file, readable := env.fact(keyFileSetting, azureKeyFileReadable(env))
			if strings.TrimSpace(file) == "" || !readable || modelSignInReader(env) != noAzureModel {
				return nil
			}
			if strings.TrimSpace(env.get("DISPATCH_EMBEDDER")) == embed.PlaceAzure {
				return nil
			}
			return azureCredentialConflict(keyFileSetting, azureSignInPresent(env))
		})
		problems.judge(env, name, "conflict", func(env settingValues) error {
			if strings.TrimSpace(env.get(name)) == "" {
				return nil
			}
			if !usableDevEmbedder(env) || modelSignInReader(env) != noAzureModel {
				return nil
			}
			return fmt.Errorf("%s set, but DISPATCH_DEV_EMBEDDER=1: the shared Azure sign-in is read by an azure embedder and by each azure model group", strings.Join(azureSignInPresent(env), ", "))
		})
		problems.judge(env, name, "conflict", func(env settingValues) error {
			if strings.TrimSpace(env.get(name)) == "" {
				return nil
			}
			place, _ := env.fact("DISPATCH_EMBEDDER", nil)
			groups := env
			if strings.TrimSpace(place) == embed.PlaceAzure {
				groups = env.unrecorded()
			}
			if modelSignInReader(groups) != noAzureModel {
				return nil
			}
			if strings.TrimSpace(env.get("DISPATCH_EMBEDDER")) == embed.PlaceAzure {
				return nil
			}
			return fmt.Errorf("%s set, but DISPATCH_EMBEDDER is not azure and no model group's kind is azure: the shared Azure sign-in is read by an azure embedder and by each azure model group", strings.Join(azureSignInPresent(env), ", "))
		})
	}
	kind, _ := modelGroupKind(env, rewriteDefineModelSpec)
	azureEntries := testModelsOfKind(env, modelKindAzure)
	listedAzure := len(azureEntries) > 0
	standIn, standInErr := usableStandIn(env)
	neededBy := modelSignInReader(env)
	testHooks := env.get("DISPATCH_TEST_HOOKS") == "1"
	signIn.require(problems, func(accepted func(string) bool) bool {
		if standIn != "" || standInErr != nil || testHooks && !accepted("DISPATCH_TEST_MODEL_URL") {
			return false
		}
		return kind == modelKindAzure && accepted(rewriteDefineModelSpec.prefix+"KIND") ||
			listedAzure && accepted(testModelsSetting)
	}, fmt.Errorf("%s needs the keyless Azure sign-in (%s): an azure model group takes no API key", neededBy, azureKeylessNames))
}

var modelKinds = map[string]struct {
	schemes []string
	route   string
	notRead []string
	why     string
}{
	modelKindAzure: {schemes: []string{"https"}, route: "/chat/completions", notRead: []string{"KEY_FILE"},
		why: "an azure group signs in with the shared Azure sign-in and presents no key"},
	modelKindAnthropic: {schemes: []string{"http", "https"}, route: "/v1/messages", notRead: []string{"API_VERSION", "SCOPE"},
		why: "an anthropic group sends no api-version and asks for no Azure token"},
}

func (s modelGroupSpec) reads(field string) bool {
	switch {
	case s.listed && (field == "KIND" || field == "DEPLOYMENT"):
		return false
	case s.soleKind == modelKindAnthropic && (field == "API_VERSION" || field == "SCOPE"):
		return false
	case s.listed && s.soleKind == modelKindAzure && field == "KEY_FILE":
		return false
	}
	return true
}

func modelGroupValue(env settingValues, spec modelGroupSpec, field string) string {
	if spec.listed && field == "KIND" {
		return spec.soleKind
	}
	if !spec.reads(field) {
		return ""
	}
	return strings.TrimSpace(env.get(spec.prefix + field))
}

func modelGroupKind(env settingValues, spec modelGroupSpec) (string, error) {
	kind := modelGroupValue(env, spec, "KIND")
	_, known := modelKinds[kind]
	if kind != "" && (!known || spec.soleKind != "" && kind != spec.soleKind) {
		expected := cmp.Or(spec.soleKind, "azure or anthropic")
		return kind, fmt.Errorf("%sKIND=%q (expected %s)", spec.prefix, kind, expected)
	}
	return kind, nil
}

func modelEndpointRefusal(spec modelGroupSpec, endpoint, kind string, localHTTP bool) error {
	if endpoint == "" {
		return nil
	}
	if err := credentialURLRefusal(spec.prefix+"ENDPOINT", "an endpoint's URL", endpoint); err != nil {
		return err
	}
	rules, known := modelKinds[kind]
	if !known {
		rules = modelKinds[modelKindAnthropic]
	}
	parsed, err := url.Parse(endpoint)
	switch {
	case err != nil || !slices.Contains(rules.schemes, parsed.Scheme) || parsed.Host == "" || strings.ContainsAny(endpoint, "?#"):
		return fmt.Errorf("%sENDPOINT=%q (expected an absolute %s URL with a host and no query or fragment, the base URL %s is appended to)",
			spec.prefix, redact.URL(endpoint), strings.Join(rules.schemes, " or "), rules.route)
	case localHTTP && parsed.Scheme == "http" && !embed.ClusterLocalHost(parsed.Hostname()):
		return fmt.Errorf("%sENDPOINT=%q is http to a host outside the cluster, which would carry %s model group's key in clear text: use https, or http to localhost, a loopback address or a cluster Service (*.svc, *.cluster.local)",
			spec.prefix, redact.URL(endpoint), spec.whose)
	}
	return nil
}

func resolveModelGroup(env settingValues, spec modelGroupSpec, problems *settingProblems) modelGroup {
	prefix := spec.prefix
	var group modelGroup
	if spec.listed {
		group.Kind = spec.soleKind
	} else {
		problems.judge(env, prefix+"KIND", "invalid", func(env settingValues) error {
			var err error
			group.Kind, err = modelGroupKind(env, spec)
			return err
		})
		problems.judge(env, prefix+"DEPLOYMENT", "invalid", func(env settingValues) error {
			group.Deployment = modelGroupValue(env, spec, "DEPLOYMENT")
			return nil
		})
	}
	for _, field := range []string{"API_VERSION", "SCOPE", "KEY_FILE"} {
		if !spec.reads(field) {
			continue
		}
		name := prefix + field
		problems.judge(env, name, "invalid", func(env settingValues) error {
			value := modelGroupValue(env, spec, field)
			switch field {
			case "API_VERSION":
				group.APIVersion = value
			case "SCOPE":
				group.Scope = value
			case "KEY_FILE":
				group.KeyFile = value
			}
			return nil
		})
		problems.judge(env, name, "conflict", func(env settingValues) error {
			if modelGroupValue(env, spec, field) == "" {
				return nil
			}
			kind := spec.soleKind
			if kind == "" {
				kind, _ = modelGroupKind(env, spec)
			}
			if rules := modelKinds[kind]; slices.Contains(rules.notRead, field) {
				return fmt.Errorf("%s set, but %sKIND is %s: %s", name, prefix, kind, rules.why)
			}
			return nil
		})
	}
	problems.judge(env, prefix+"TOKENS_PER_MINUTE", "invalid", func(env settingValues) error {
		var err error
		group.TokensPerMinute, err = positiveSetting(env, prefix+"TOKENS_PER_MINUTE")
		return err
	})
	problems.judge(env, prefix+"ENDPOINT", "invalid", func(env settingValues) error {
		group.Endpoint = modelGroupValue(env, spec, "ENDPOINT")
		return modelEndpointRefusal(spec, group.Endpoint, spec.soleKind, spec.listed || spec.soleKind != "")
	})
	if !spec.listed && spec.soleKind == "" {
		problems.judge(env, prefix+"ENDPOINT", "invalid", func(env settingValues) error {
			endpoint := modelGroupValue(env, spec, "ENDPOINT")
			refusing := 0
			for kind := range modelKinds {
				if modelEndpointRefusal(spec, endpoint, kind, true) != nil {
					refusing++
				}
			}
			switch refusing {
			case 0:
				return nil
			case len(modelKinds):
				// Every kind refuses this endpoint, so KIND chooses only the refusal's words and is no read of the verdict.
				return modelEndpointRefusal(spec, endpoint, strings.TrimSpace(env.unrecorded().get(prefix+"KIND")), true)
			}
			kind, _ := modelGroupKind(env, spec)
			return modelEndpointRefusal(spec, endpoint, kind, true)
		})
	}
	for _, field := range []string{"ENDPOINT", "KEY_FILE", "SCOPE"} {
		if !spec.reads(field) {
			continue
		}
		name := prefix + field
		problems.judge(env, name, "conflict", func(env settingValues) error {
			if modelGroupValue(env, spec, field) == "" {
				return nil
			}
			if standIn, _ := usableStandIn(env); standIn != "" {
				return fmt.Errorf("%s set beside DISPATCH_TEST_MODEL_URL: the stand-in model takes the place of the group's endpoint and credential, so set one or the other", name)
			}
			return nil
		})
	}
	set := settingsSet(env, prefix)
	listed := false
	if spec.listed {
		refuseUnlistedTestModelKind(env, spec, problems)
		entries := testModelsOfKind(env, spec.soleKind)
		listed = len(entries) > 0
	}
	needed := []string{"KIND", "ENDPOINT", "DEPLOYMENT", "TOKENS_PER_MINUTE"}
	if spec.listed {
		needed = []string{"ENDPOINT", "TOKENS_PER_MINUTE"}
	}
	standIn, standInErr := usableStandIn(env)
	if standIn != "" || standInErr != nil {
		needed = slices.DeleteFunc(needed, func(field string) bool { return field == "ENDPOINT" })
	} else if cmp.Or(spec.soleKind, group.Kind) == modelKindAnthropic {
		needed = append(needed, "KEY_FILE")
	}
	members := make([]togetherMember, 0, len(needed)+len(set))
	for _, field := range needed {
		members = append(members, newTogetherMember(prefix+field, modelGroupValue(env, spec, field) != ""))
	}
	for _, name := range set {
		if !slices.Contains(needed, strings.TrimPrefix(name, prefix)) {
			members = append(members, newTogetherMember(name, true))
		}
	}
	problems.setTogether(members, func(accepted func(string) bool) bool {
		return listed && accepted(testModelsSetting)
	}, func(missing []string) error {
		if spec.listed && len(set) == 0 {
			return fmt.Errorf("%s names an %s model, but no %s* setting is set: %s group is set whole or not at all", testModelsSetting, spec.soleKind, prefix, spec.whose)
		}
		return fmt.Errorf("%s set, but %s missing: %s model group is set whole or not at all", strings.Join(set, ", "), strings.Join(missing, ", "), spec.whose)
	})
	if len(set) == 0 && !spec.listed {
		return modelGroup{}
	}
	if standIn != "" {
		group.Endpoint, group.KeyFile, group.Scope, group.StandIn = standIn, "", "", true
	} else if standInErr == nil && group.Kind == modelKindAzure {
		group.KeyFile = ""
		group.Scope = cmp.Or(group.Scope, embed.DefaultEntraScope)
		signIn := readAzureSignIn(env)
		group.TenantID, group.ClientID, group.FederatedToken = signIn.TenantID, signIn.ClientID, signIn.TokenFile
	}
	return group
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

func parseTestModels(env settingValues) ([]testModelEntry, error) {
	return parseTestModelList(env.get(testModelsSetting))
}

func parseTestModelList(list string) ([]testModelEntry, error) {
	var entries []testModelEntry
	var refusals []error
	seen := map[string]bool{}
	for _, entry := range strings.Split(strings.TrimSpace(list), ",") {
		if entry = strings.TrimSpace(entry); entry == "" {
			continue
		}
		parsed, err := parseTestModelEntry(entry, seen)
		if err != nil {
			refusals = append(refusals, err)
		} else {
			entries = append(entries, parsed)
		}
	}
	if len(refusals) > 0 {
		return nil, errors.Join(refusals...)
	}
	return entries, nil
}

// testModelsOfKind gives the listed models of kind to a reader that takes a
// refused list as no models: the hooks gate can change its answer only where the
// list parses and names that kind.
func testModelsOfKind(env settingValues, kind string) []testModelEntry {
	entries, _ := readTestModelsOfKind(env, kind, func(listed []testModelEntry, err error) bool {
		return err == nil && len(listed) > 0
	})
	return entries
}

func readTestModelsOfKind(env settingValues, kind string, gateDecides func([]testModelEntry, error) bool) ([]testModelEntry, error) {
	list, _ := env.fact(testModelsSetting, nil)
	hooks, _ := env.fact("DISPATCH_TEST_HOOKS", nil)
	listed, err := parseTestModelList(list)
	listed = testModelEntriesOfKind(listed, kind)
	if strings.TrimSpace(list) != "" && gateDecides(listed, err) {
		hooks = env.get("DISPATCH_TEST_HOOKS")
	}
	if hooks != "1" {
		return nil, nil
	}
	env.get(testModelsSetting)
	if err != nil {
		return nil, err
	}
	return listed, nil
}

func testModelEntriesOfKind(entries []testModelEntry, kind string) []testModelEntry {
	return slices.DeleteFunc(entries, func(entry testModelEntry) bool { return entry.kind != kind })
}

func resolveTestModels(env settingValues, problems *settingProblems) map[string]modelGroup {
	var entries []testModelEntry
	problems.judge(env, testModelsSetting, "invalid", func(env settingValues) error {
		var err error
		entries, err = parseTestModels(env)
		return err
	})
	problems.judge(env, testModelsSetting, "invalid", func(env settingValues) error {
		if strings.TrimSpace(env.get(testModelsSetting)) != "" && env.get("DISPATCH_TEST_HOOKS") != "1" {
			return testHooksRequired(testModelsSetting)
		}
		return nil
	})
	kinds := map[string]modelGroup{}
	for _, kind := range []string{modelKindAnthropic, modelKindAzure} {
		kinds[kind] = resolveModelGroup(env, testModelSpec(kind), problems)
	}
	var models map[string]modelGroup
	for _, entry := range entries {
		group := kinds[entry.kind]
		group.Deployment, group.Effort = entry.id, entry.effort
		if models == nil {
			models = make(map[string]modelGroup, len(entries))
		}
		models[entry.name] = group
	}
	return models
}

func refuseUnlistedTestModelKind(env settingValues, spec modelGroupSpec, problems *settingProblems) {
	for _, row := range settings() {
		if !strings.HasPrefix(row.Name, spec.prefix) {
			continue
		}
		name := row.Name
		problems.judge(env, name, "conflict", func(env settingValues) error {
			if strings.TrimSpace(env.get(name)) == "" {
				return nil
			}
			// With the hooks off a refused list reads as no models, so the gate can change
			// this verdict wherever the list is set, unless it parses and names no model of kind.
			entries, err := readTestModelsOfKind(env, spec.soleKind, func(listed []testModelEntry, err error) bool {
				return err != nil || len(listed) > 0
			})
			if err != nil {
				return nil
			}
			if len(entries) == 0 {
				return fmt.Errorf("%s set, but %s names no %s model", name, testModelsSetting, spec.soleKind)
			}
			return nil
		})
	}
}

const deploymentQuotasSetting = "DISPATCH_MODEL_DEPLOYMENT_QUOTAS"

func deploymentQuotas(env settingValues) (map[string]int, error) {
	raw := strings.TrimSpace(env.get(deploymentQuotasSetting))
	if raw == "" {
		return nil, nil
	}
	quotas := map[string]int{}
	for _, entry := range strings.Split(raw, ",") {
		entry = strings.TrimSpace(entry)
		if entry == "" {
			continue
		}
		deployment, tokens, found := strings.Cut(entry, "=")
		deployment, tokens = strings.TrimSpace(deployment), strings.TrimSpace(tokens)
		quota, err := strconv.Atoi(tokens)
		if !found || deployment == "" || err != nil || strings.TrimLeft(tokens, "0123456789") != "" || quota < 1 {
			return nil, fmt.Errorf("%s names %q (expected a comma list of name=tokens_per_minute, each a deployment's name and its quota, a positive integer)", deploymentQuotasSetting, entry)
		}
		if _, twice := quotas[deployment]; twice {
			return nil, fmt.Errorf("%s names %s twice", deploymentQuotasSetting, deployment)
		}
		quotas[deployment] = quota
	}
	return quotas, nil
}

func listSetting(env settingValues, name string, known, fallback []reviewer.RuleSet) ([]reviewer.RuleSet, error) {
	raw := strings.TrimSpace(env.get(name))
	if raw == "" {
		return slices.Clone(fallback), nil
	}
	list := []reviewer.RuleSet{}
	for _, entry := range strings.Split(raw, ",") {
		item := reviewer.RuleSet(strings.TrimSpace(entry))
		if item == "" || slices.Contains(list, item) {
			continue
		}
		if !slices.Contains(known, item) {
			return nil, fmt.Errorf("%s names %q, which is not one of %s", name, item, strings.Join(ruleSetNames(known...), ", "))
		}
		list = append(list, item)
	}
	return list, nil
}
