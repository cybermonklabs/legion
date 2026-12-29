package main

import (
	"cmp"
	"context"
	"fmt"
	"maps"
	"net/url"
	"os"
	"slices"
	"strconv"
	"strings"

	"github.com/cybermonklabs/legion/packages/envoy/agentloop"
	_ "github.com/cybermonklabs/legion/packages/envoy/agentloop/protocols"
	"github.com/cybermonklabs/legion/packages/envoy/going"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/embed"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/modelpace"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/reviewer"
	"github.com/cybermonklabs/legion/packages/envoy/internal/redact"
)

const (
	modelKindAzure     = "azure"
	modelKindAnthropic = "anthropic"
)

type modelGroupSpec struct {
	prefix, whose, calls string
	replyBound           int
	leastPrompt          func(rules []reviewer.RuleSet) (int, error)
}

var rewriteDefineModelSpec = modelGroupSpec{"DISPATCH_REWRITE_DEFINE_MODEL_", "Rewrite and Define's", "rewrites and definitions", reviewer.DefaultOutputTokens,
	reviewerPrompts(reviewer.PurposeRewrite, reviewer.PurposeDefine)}

var commandBarModelSpec = modelGroupSpec{"DISPATCH_COMMAND_BAR_MODEL_", "the command bar's", "short answers", 0,
	func([]reviewer.RuleSet) (int, error) { return going.LeastCallChars(), nil }}

func reviewerPrompts(purposes ...string) func([]reviewer.RuleSet) (int, error) {
	return func(rules []reviewer.RuleSet) (int, error) {
		return reviewer.LeastSystemPromptRunes(rules, purposes...)
	}
}

func testModelSpec(kind string) modelGroupSpec {
	return modelGroupSpec{testModelPrefixes[kind], testModelsWhose(kind), "rewrites and definitions", reviewer.DefaultOutputTokens,
		reviewerPrompts(reviewer.PurposeRewrite, reviewer.PurposeDefine)}
}

func (s modelGroupSpec) leastCharge(rules []reviewer.RuleSet) (int, error) {
	least, err := s.leastPrompt(rules)
	if err != nil {
		return 0, fmt.Errorf("%s %s' shortest system prompt: %w", s.whose, s.calls, err)
	}
	return modelpace.Charge(least, s.replyBound), nil
}

func (s modelGroupSpec) leastChargeUnderAnyRules() (int, error) {
	sets := reviewer.AllRuleSets
	rules := make([]reviewer.RuleSet, 0, len(sets))
	least := -1
	for subset := 0; subset < 1<<len(sets); subset++ {
		rules = rules[:0]
		for i, set := range sets {
			if subset&(1<<i) != 0 {
				rules = append(rules, set)
			}
		}
		charge, err := s.leastCharge(rules)
		if err != nil {
			return 0, err
		}
		if least < 0 || charge < least {
			least = charge
		}
	}
	return least, nil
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

type standInModel struct {
	URL     string
	Unknown bool
}

func resolveWritingSettings(env settingValues, testHooksEnabled bool, problems *settingProblems) writingSettings {
	var cfg writingSettings
	refused := testHookURL(env, "DISPATCH_TEST_MODEL_URL", testHooksEnabled, &cfg.TestModelURL)
	problems.invalid("DISPATCH_TEST_MODEL_URL", refused)
	if problems.stop() {
		return cfg
	}
	standIn := standInModel{URL: cfg.TestModelURL, Unknown: refused != nil && testHooksEnabled}
	cfg.TestModels = resolveTestModels(env, testHooksEnabled, standIn, problems)
	if problems.stop() {
		return cfg
	}
	spec := rewriteDefineModelSpec
	cfg.RewriteDefineModel = resolveModelGroup(env, spec.prefix, spec.whose, "", standIn, problems)
	if problems.stop() {
		return cfg
	}
	spec = commandBarModelSpec
	asGroup := maps.Clone(env)
	for _, field := range []string{"API_VERSION", "SCOPE"} {
		asGroup[spec.prefix+field] = settingValue{}
	}
	kindRefused := false
	if kind := strings.TrimSpace(env.get(spec.prefix + "KIND")); kind != "" && kind != modelKindAnthropic {
		problems.invalid(spec.prefix+"KIND", fmt.Errorf("%sKIND=%q (expected anthropic)", spec.prefix, kind))
		if problems.stop() {
			return cfg
		}
		kindRefused = true
		asGroup[spec.prefix+"KIND"] = settingValue{value: modelKindAnthropic, set: true}
	}
	cfg.CommandBarModel = resolveModelGroup(asGroup, spec.prefix, spec.whose, modelKindAnthropic, standIn, problems)
	if kindRefused {
		read := cfg.CommandBarModel
		cfg.CommandBarModel = modelGroup{Endpoint: read.Endpoint, StandIn: read.StandIn, Deployment: read.Deployment, TokensPerMinute: read.TokensPerMinute}
	}
	if problems.stop() {
		return cfg
	}
	var err error
	cfg.ReviewerRules, err = listSetting(env, "DISPATCH_REVIEWER_RULES", reviewer.AllRuleSets, reviewer.DefaultRules)
	problems.invalid("DISPATCH_REVIEWER_RULES", err)
	if problems.stop() {
		return cfg
	}
	cfg.DeploymentQuotas, err = deploymentQuotas(env)
	problems.invalid(deploymentQuotasSetting, err)
	if !problems.stop() {
		refuseQuotaNoCallFits(cfg, problems)
	}
	return cfg
}

func refuseQuotaNoCallFits(cfg writingSettings, problems *settingProblems) {
	rulesRefused := problems.has("DISPATCH_REVIEWER_RULES")
	refuse := func(spec modelGroupSpec, group modelGroup, ceiling, deployment string) {
		if group == (modelGroup{}) || problems.stop() {
			return
		}
		asked, err := group.share()
		if err != nil {
			problems.invalid(spec.prefix+"ENDPOINT", err)
			return
		}
		var least int
		under := ""
		if rulesRefused {
			least, err = spec.leastChargeUnderAnyRules()
			under = " under any rule sets"
		} else {
			least, err = spec.leastCharge(cfg.ReviewerRules)
		}
		if err != nil {
			problems.invalid("DISPATCH_REVIEWER_RULES", err)
			return
		}
		bound := fmt.Sprintf("a reply bound of %d tokens and the shortest system prompt of those calls", spec.replyBound)
		if spec.replyBound == 0 {
			bound = "what every one of those calls sends, and no reply bound"
		}
		charged := fmt.Sprintf("%d, the least %s %s are charged%s (%s)", least, spec.whose, spec.calls, under, bound)
		if 0 < asked.TokensPerMinute && asked.TokensPerMinute <= least {
			problems.invalid(ceiling, ceilingServesNoCall(ceiling, asked.TokensPerMinute, charged))
		}
		if quota, named := cfg.DeploymentQuotas[asked.Deployment.Name]; named && quota <= least {
			problems.invalid(deploymentQuotasSetting, fmt.Errorf("%s names %s=%d, not more than %s, which go to that deployment (%s): %s",
				deploymentQuotasSetting, asked.Deployment.Name, quota, charged, deployment, quotaServesNoCall))
		}
	}
	for _, set := range []struct {
		spec  modelGroupSpec
		group modelGroup
	}{{rewriteDefineModelSpec, cfg.RewriteDefineModel}, {commandBarModelSpec, cfg.CommandBarModel}} {
		refuse(set.spec, set.group, set.spec.prefix+"TOKENS_PER_MINUTE", set.spec.prefix+"DEPLOYMENT")
	}
	for _, name := range slices.Sorted(maps.Keys(cfg.TestModels)) {
		group := cfg.TestModels[name]
		spec := testModelSpec(group.Kind)
		refuse(spec, group, spec.prefix+"TOKENS_PER_MINUTE", testModelsSetting)
	}
}

func pacedDeployment(kind, endpoint, name string) (modelpace.Deployment, error) {
	parsed, err := url.Parse(endpoint)
	if err != nil {
		return modelpace.Deployment{}, err
	}
	return modelpace.Deployment{Kind: kind, Host: parsed.Host, Name: name}, nil
}

func signInHasNoReader(env settingValues, embedderPlace string, testHooksEnabled bool, problems *settingProblems) {
	var unread string
	switch {
	case embedderPlace != "" && embedderPlace != embed.PlaceAzure:
		unread = "DISPATCH_EMBEDDER is not azure and no model group's kind is azure: the shared Azure sign-in is read by an azure embedder and by each azure model group"
	case embedderPlace == "":
		if _, keySet := azureEmbedKey(env); keySet {
			unread = "a refused embedder setting leaves the embedder's place open and no model group's kind is azure: DISPATCH_EMBEDDER=azure takes the sign-in or " + azureKeyNames + " alone, and no other place reads it"
		}
	}
	if unread == "" || modelGroupsReadSignIn(env, testHooksEnabled, problems.firstOnly) {
		return
	}
	if set := readAzureSignIn(env).set; len(set) > 0 {
		problems.group("conflict", fmt.Errorf("%s set, but %s", strings.Join(set, ", "), unread), set...)
	}
}

func modelGroupsReadSignIn(env settingValues, testHooksEnabled, firstOnly bool) bool {
	prefix := rewriteDefineModelSpec.prefix
	if len(settingsSet(env, prefix)) > 0 && strings.TrimSpace(env.get(prefix+"KIND")) != modelKindAnthropic {
		return true
	}
	raw := env.get(testModelsSetting)
	if firstOnly {
		for _, entry := range strings.Split(raw, ",") {
			if _, kind, found := strings.Cut(entry, "="); found && strings.TrimSpace(kind) != modelKindAnthropic {
				return true
			}
		}
		return false
	}
	if !testHooksEnabled {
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

func resolveModelGroup(env settingValues, prefix, whose, soleKind string, standIn standInModel, problems *settingProblems) modelGroup {
	set := settingsSet(env, prefix)
	if len(set) == 0 {
		return modelGroup{}
	}
	before := len(problems.found)
	value := func(field string) string { return strings.TrimSpace(env.get(prefix + field)) }
	group := modelGroup{Kind: value("KIND"), Deployment: value("DEPLOYMENT"), APIVersion: value("API_VERSION")}
	refusedGroup := func() modelGroup {
		refused := func(field string) bool {
			return slices.ContainsFunc(problems.found[before:], func(problem settingProblem) bool { return problem.Name == prefix+field })
		}
		read := modelGroup{TokensPerMinute: group.TokensPerMinute}
		if !refused("KIND") {
			read.Kind = group.Kind
		}
		if !refused("ENDPOINT") {
			read.Endpoint, read.StandIn = group.Endpoint, group.StandIn
		}
		if !refused("DEPLOYMENT") {
			read.Deployment = group.Deployment
		}
		return read
	}
	kind, known := modelKinds[group.Kind]
	if group.Kind != "" && !known {
		problems.invalid(prefix+"KIND", fmt.Errorf("%sKIND=%q (expected azure or anthropic)", prefix, group.Kind))
		if problems.stop() {
			return refusedGroup()
		}
	}
	needed := []string{"KIND", "ENDPOINT", "DEPLOYMENT", "TOKENS_PER_MINUTE"}
	switch {
	case standIn.URL != "" || standIn.Unknown:
		needed = slices.DeleteFunc(needed, func(field string) bool { return field == "ENDPOINT" })
	case cmp.Or(group.Kind, soleKind) == modelKindAnthropic:
		needed = append(needed, "KEY_FILE")
	}
	var missing []string
	for _, field := range needed {
		if value(field) == "" {
			missing = append(missing, prefix+field)
		}
	}
	if len(missing) > 0 {
		problems.group("required", fmt.Errorf("%s set, but %s missing: %s model group is set whole or not at all", strings.Join(set, ", "), strings.Join(missing, ", "), whose), missing...)
		if problems.stop() {
			return refusedGroup()
		}
	}
	for _, field := range kind.notRead {
		if value(field) != "" {
			problems.add(prefix+field, "conflict", fmt.Errorf("%s%s set, but %sKIND is %s: %s", prefix, field, prefix, group.Kind, kind.why))
		}
	}
	if value("TOKENS_PER_MINUTE") != "" {
		var err error
		group.TokensPerMinute, err = positiveSetting(env, prefix+"TOKENS_PER_MINUTE")
		problems.invalid(prefix+"TOKENS_PER_MINUTE", err)
	}
	rules := kind
	if !known {
		rules = modelKinds[modelKindAnthropic]
	}
	endpointRefusal := func(endpoint string) error {
		if err := credentialURLRefusal(prefix+"ENDPOINT", "an endpoint's URL", endpoint); err != nil {
			return err
		}
		parsed, err := url.Parse(endpoint)
		switch {
		case err != nil || !slices.Contains(rules.schemes, parsed.Scheme) || parsed.Host == "" || strings.ContainsAny(endpoint, "?#"):
			return fmt.Errorf("%sENDPOINT=%q (expected an absolute %s URL with a host and no query or fragment, the base URL %s is appended to)",
				prefix, redact.URL(endpoint), strings.Join(rules.schemes, " or "), rules.route)
		case parsed.Scheme == "http" && !embed.ClusterLocalHost(parsed.Hostname()):
			return fmt.Errorf("%sENDPOINT=%q is http to a host outside the cluster, which would carry %s model group's key in clear text: use https, or http to localhost, a loopback address or a cluster Service (*.svc, *.cluster.local)",
				prefix, redact.URL(endpoint), whose)
		}
		return nil
	}
	switch {
	case standIn.Unknown:
		if endpoint := value("ENDPOINT"); endpoint != "" {
			problems.invalid(prefix+"ENDPOINT", endpointRefusal(endpoint))
		}
	case standIn.URL != "":
		for _, field := range []string{"ENDPOINT", "KEY_FILE", "SCOPE"} {
			if value(field) != "" {
				problems.add(prefix+field, "conflict", fmt.Errorf("%s%s set beside DISPATCH_TEST_MODEL_URL: the stand-in model takes the place of the group's endpoint and credential, so set one or the other", prefix, field))
			}
		}
		group.Endpoint, group.StandIn = standIn.URL, true
	default:
		group.Endpoint = value("ENDPOINT")
		if group.Endpoint != "" {
			problems.invalid(prefix+"ENDPOINT", endpointRefusal(group.Endpoint))
		}
		switch group.Kind {
		case modelKindAnthropic:
			group.KeyFile = value("KEY_FILE")
		case modelKindAzure:
			group.Scope = cmp.Or(value("SCOPE"), embed.DefaultEntraScope)
			signIn := readAzureSignIn(env)
			group.TenantID, group.ClientID, group.FederatedToken = signIn.TenantID, signIn.ClientID, signIn.TokenFile
			switch {
			case len(signIn.set) == 0:
				problems.group("required", fmt.Errorf("%sKIND=azure needs the keyless Azure sign-in (%s): %s model group takes no API key", prefix, azureKeylessNames, whose), signIn.missing...)
			case len(signIn.missing) > 0:
				problems.group("required", signIn.refusePartial(), signIn.missing...)
			}
		}
	}
	if len(problems.found) != before || standIn.Unknown {
		return refusedGroup()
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

func resolveTestModels(env settingValues, testHooksEnabled bool, standIn standInModel, problems *settingProblems) map[string]modelGroup {
	raw := strings.TrimSpace(env.get(testModelsSetting))
	if raw != "" && !testHooksEnabled {
		problems.invalid(testModelsSetting, fmt.Errorf("DISPATCH_TEST_HOOKS=1 required with %s", testModelsSetting))
		if problems.stop() {
			return nil
		}
		refuseUnlistedTestModelKinds(env, nil, problems)
		return nil
	}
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
