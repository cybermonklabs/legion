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

	"github.com/sjawhar/envoy/agentloop"
	// Rewrite and Define support Anthropic model groups, whose SDK this registers (agentloop/doc.go).
	_ "github.com/sjawhar/envoy/agentloop/protocols"
	"github.com/sjawhar/envoy/going"
	"github.com/sjawhar/envoy/internal/dispatch/embed"
	"github.com/sjawhar/envoy/internal/dispatch/modelpace"
	"github.com/sjawhar/envoy/internal/dispatch/reviewer"
	"github.com/sjawhar/envoy/internal/redact"
)

// writing_settings.go reads the settings of a person's Rewrite and Define and of the command bar's
// card: the rule sets Rewrite and Define apply, the model groups they and the card call, the
// deployments' quotas, and a test process's stand-in model and test models. It reads them into
// writingSettings, and a model group into the model it calls and its share of the pacer
// (modelGroup.agentloopModel, modelGroup.pace); it calls nothing and reads no file, so a model
// service that is down, or a key file not written yet, never refuses boot.

// The kinds of a model group.
const (
	// modelKindAzure is a chat deployment of an Azure AI Foundry resource, signed in to with the
	// shared Azure sign-in.
	modelKindAzure = "azure"
	// modelKindAnthropic is an Anthropic Messages service, such as the operator's model gateway,
	// which takes the key a file holds.
	modelKindAnthropic = "anthropic"
)

// modelGroupSpec is one model group's settings: the prefix of its settings, whose group it is and
// what its calls are, as a refusal names them, and what each of its calls is charged on the pacer
// at the least (modelpace.Charge), which a minute's quota must be more than
// (refuseQuotaNoCallFits): the reply bound of its calls, the most tokens one reply may hold, and
// the shortest system prompt of the calls it sends under the rule sets of DISPATCH_REVIEWER_RULES
// (leastPrompt). soleKind is the one kind a group takes, empty for a group that takes either, and
// listed says a list that names the group (DISPATCH_TEST_MODELS) requires it (resolveModelGroup).
type modelGroupSpec struct {
	prefix, whose, calls string
	replyBound           int
	leastPrompt          func(rules []reviewer.RuleSet) (int, error)
	soleKind             string
	listed               bool
}

// rewriteDefineModelSpec is Rewrite and Define's model group, which sends rewrites and
// definitions.
var rewriteDefineModelSpec = modelGroupSpec{
	prefix: "DISPATCH_REWRITE_DEFINE_MODEL_", whose: "Rewrite and Define's", calls: "rewrites and definitions",
	replyBound: reviewer.DefaultOutputTokens, leastPrompt: reviewerPrompts(reviewer.PurposeRewrite, reviewer.PurposeDefine),
}

// commandBarModelSpec is the command bar's model group, which the card's short answers call. Its
// calls have no reply bound: each reserves what every call of a card's run sends, the rules and
// the seed's frame (going.LeastCallChars), and settles to its reported usage after the call. The
// card's calls carry cache marks only on the Anthropic protocol (agentloop/doc.go), so it takes
// anthropic alone.
var commandBarModelSpec = modelGroupSpec{
	prefix: "DISPATCH_COMMAND_BAR_MODEL_", whose: "the command bar's", calls: "short answers",
	leastPrompt: func([]reviewer.RuleSet) (int, error) { return going.LeastCallChars(), nil }, soleKind: modelKindAnthropic,
}

// reviewerPrompts is the shortest system prompt of the reviewer package's calls of purposes under
// rules (reviewer.LeastSystemPromptRunes).
func reviewerPrompts(purposes ...string) func([]reviewer.RuleSet) (int, error) {
	return func(rules []reviewer.RuleSet) (int, error) {
		return reviewer.LeastSystemPromptRunes(rules, purposes...)
	}
}

// testModelSpec is the spec of the test models of kind (DISPATCH_TEST_MODELS_<KIND>_*). A test
// model is named in place of Rewrite and Define's group, so it sends rewrites and definitions too,
// and DISPATCH_TEST_MODELS, which lists the kind, requires its group.
func testModelSpec(kind string) modelGroupSpec {
	spec := rewriteDefineModelSpec
	spec.prefix, spec.whose, spec.soleKind, spec.listed = testModelPrefixes[kind], testModelsWhose(kind), kind, true
	return spec
}

// leastCharge is the least any call of the group is charged on the pacer under rules: its
// shortest system prompt and its reply bound (modelpace.Charge).
func (s modelGroupSpec) leastCharge(rules []reviewer.RuleSet) (int, error) {
	least, err := s.leastPrompt(rules)
	if err != nil {
		return 0, fmt.Errorf("%s %s' shortest system prompt: %w", s.whose, s.calls, err)
	}
	return modelpace.Charge(least, s.replyBound), nil
}

// leastChargeUnderAnyRules is the least any call of the group is charged under any list
// DISPATCH_REVIEWER_RULES may name: the least leastCharge of every subset of reviewer.AllRuleSets,
// the empty one included, which a list of commas alone names (listSetting). An unset list is
// reviewer.DefaultRules, one of those subsets, and the order of a list changes no prompt.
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

// The reply bound of Rewrite and Define's calls, and the least the calls of their group, of the
// test models and of the command bar's group are charged under the default rule sets, as the
// settings table's descriptions state them.
var (
	rewriteDefineReplyBound  = strconv.Itoa(rewriteDefineModelSpec.replyBound)
	rewriteDefineLeastCharge = leastChargeText(rewriteDefineModelSpec)
	testModelsLeastCharge    = leastChargeText(testModelSpec(modelKindAzure))
	commandBarLeastCharge    = leastChargeText(commandBarModelSpec)
)

// quotaServesNoCall is why a minute's quota no larger than the least a call is charged is refused.
const quotaServesNoCall = "each call is charged its prompt's estimated tokens and its whole reply bound before it is sent, so a minute's quota no larger could serve no call"

// ceilingServesNoCall is the refusal of tokens, the ceiling or quota the setting holds, where it is
// not more than charged, the least the calls it paces are charged, as a refusal names it.
func ceilingServesNoCall(setting string, tokens int, charged string) error {
	return fmt.Errorf("%s=%d is not more than %s: %s", setting, tokens, charged, quotaServesNoCall)
}

// leastChargeText is the least the calls of spec are charged under reviewer.DefaultRules.
func leastChargeText(spec modelGroupSpec) string {
	charge, err := spec.leastCharge(reviewer.DefaultRules)
	if err != nil {
		panic(err)
	}
	return strconv.Itoa(charge)
}

// ruleSetNames is the names of sets, as a setting spells them.
func ruleSetNames(sets ...reviewer.RuleSet) []string {
	names := make([]string, len(sets))
	for i, set := range sets {
		names[i] = string(set)
	}
	return names
}

// writingSettings are the settings of Rewrite and Define, as resolveWritingSettings checked them.
// Every default keeps them off: their model group is unset.
type writingSettings struct {
	// ReviewerRules are the rule sets Rewrite and Define apply (DISPATCH_REVIEWER_RULES).
	ReviewerRules []reviewer.RuleSet
	// RewriteDefineModel is Rewrite and Define's model group (DISPATCH_REWRITE_DEFINE_MODEL_*),
	// the zero modelGroup where it is unset: no model.
	RewriteDefineModel modelGroup
	// CommandBarModel is the model group the command bar's card answers with
	// (DISPATCH_COMMAND_BAR_MODEL_*), anthropic alone. Its Kind is "" where it is unset: no model,
	// and the card says so.
	CommandBarModel modelGroup
	// DeploymentQuotas is each deployment's tokens-per-minute quota by its name
	// (DISPATCH_MODEL_DEPLOYMENT_QUOTAS), which the process's pacer (modelpace) takes.
	DeploymentQuotas map[string]int
	// TestModelURL is DISPATCH_TEST_MODEL_URL, read only under the test hooks: the stand-in
	// model every set group's Endpoint is.
	TestModelURL string
	// TestModels are the models a test request may name in its Dispatch-Test-Model header
	// (DISPATCH_TEST_MODELS), read only under the test hooks, by name: each is the group of its
	// kind's DISPATCH_TEST_MODELS_<KIND>_* settings with the name's id as its Deployment and the
	// name's effort, if it names one, as its Effort. A refused list retains ceilings alone for
	// the independent quota judgment.
	TestModels   map[string]modelGroup
	standIn      standInModel
	signInGroups []modelSignInGroup
}

// A refused run never builds its model clients. Partial groups retain the parsed ceiling and
// deployment so quota judgments do not depend on whether their other settings were accepted.
type modelGroup struct {
	Kind string
	// Endpoint is the base URL the kind's route is appended to: the group's own, or the stand-in
	// model's (StandIn).
	Endpoint string
	// Deployment is what each request names as its model: the Azure deployment's name or the
	// Anthropic model's id.
	Deployment string
	// APIVersion is the api-version query value of an azure group's requests, "" for none.
	APIVersion string
	// Scope is the token scope an azure group's sign-in asks for.
	Scope string
	// KeyFile is the file holding an anthropic group's key, read on each call.
	KeyFile string
	// TokensPerMinute is the group's ceiling on its share of its deployment's quota.
	TokensPerMinute int
	// TenantID, ClientID and FederatedToken are the shared Azure sign-in an azure group signs in
	// with.
	TenantID       string
	ClientID       string
	FederatedToken string
	// StandIn says Endpoint is DISPATCH_TEST_MODEL_URL's stand-in, called with no credential.
	StandIn bool
	// Effort is the reasoning effort a test model's name asks for (`<id>:<effort>`,
	// DISPATCH_TEST_MODELS), one of testModelEfforts. It is "" for a model group and for a test
	// model named by its id alone, which ask for their kind's own (agentloopModel).
	Effort string
}

// standInToken is the credential every call to the stand-in model presents (DISPATCH_TEST_MODEL_URL),
// which reads none.
const standInToken = "stand-in"

// agentloopModel is the model a set group calls through agentloop: an azure group's chat
// deployment (agentloop.OpenAIChat), its api-version on every request and a token of the shared
// Azure sign-in at its scope; an anthropic group's Messages service (agentloop.AnthropicMessages),
// its key file read on each call, so a key rewritten under the process is the next call's. A group
// beside the stand-in model presents no credential of its own. An anthropic group asks for no
// thinking (effort "off"). An azure group sends no reasoning effort at all. A
// test model whose name asks for an effort (`<id>:<effort>`, DISPATCH_TEST_MODELS) asks for that
// one on either kind. It reads no file and calls nothing.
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
		// agentloop sends the effort "off" as `none` on Chat Completions, and a Foundry chat
		// deployment refuses `none` (measured on grok-4.7), so an azure group sends no reasoning
		// effort at all.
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

// share is what the group asks of its deployment on the pacer: the deployment as the pacer keys
// it (pacedDeployment), with the group's tokens-per-minute setting the ceiling on its share. The
// boot weighs this same share against the least the group's calls are charged
// (refuseQuotaNoCallFits).
func (g modelGroup) share() (modelpace.Share, error) {
	deployment, err := pacedDeployment(g.Kind, g.Endpoint, g.Deployment)
	if err != nil {
		return modelpace.Share{}, fmt.Errorf("the model group's endpoint %q is not a URL", g.Endpoint)
	}
	return modelpace.Share{Deployment: deployment, TokensPerMinute: g.TokensPerMinute}, nil
}

// pace is the group's share of its deployment on pacer, the process's one pacer (modelpace): its
// tokens-per-minute setting is the ceiling on that share.
func (g modelGroup) pace(pacer *modelpace.Pacer) (*modelpace.Caller, error) {
	share, err := g.share()
	if err != nil {
		return nil, err
	}
	return pacer.Join(share), nil
}

// A malformed stand-in URL leaves endpoint and credential use open: fixing it may replace them
// with a stand-in, or leave the stand-in unset.
type standInModel struct {
	URL     string
	Unknown bool
}

// Model credentials are read on use, not at boot, so a projected key file need not exist yet.
func resolveWritingSettings(env settingValues, testHooksEnabled bool, problems *settingProblems) writingSettings {
	var cfg writingSettings
	refused := testHookURL(env, "DISPATCH_TEST_MODEL_URL", testHooksEnabled, &cfg.TestModelURL)
	problems.invalid("DISPATCH_TEST_MODEL_URL", refused)
	cfg.standIn = standInModel{URL: cfg.TestModelURL, Unknown: refused != nil && testHooksEnabled}
	reading := groupReading{standIn: cfg.standIn}
	var err error
	cfg.ReviewerRules, err = listSetting(env, "DISPATCH_REVIEWER_RULES", reviewer.AllRuleSets, reviewer.DefaultRules)
	problems.invalid("DISPATCH_REVIEWER_RULES", err)
	cfg.DeploymentQuotas, err = deploymentQuotas(env)
	problems.invalid(deploymentQuotasSetting, err)
	cfg.TestModels, cfg.signInGroups = resolveTestModels(env, testHooksEnabled, reading, problems)
	var signIn modelSignInGroup
	cfg.RewriteDefineModel, signIn = resolveModelGroup(env, rewriteDefineModelSpec, reading, problems)
	if signIn.group != nil {
		cfg.signInGroups = append(cfg.signInGroups, signIn)
	}
	cfg.CommandBarModel, _ = resolveModelGroup(env, commandBarModelSpec, reading, problems)
	refuseQuotaNoCallFits(cfg, problems)
	return cfg
}

// A quota must exceed the least call charge because every call also holds some user text.
// Refused rule sets leave only the lower bound shared by every possible rule-set choice.
func refuseQuotaNoCallFits(cfg writingSettings, problems *settingProblems) {
	rulesRefused := problems.has("DISPATCH_REVIEWER_RULES")
	refuse := func(spec modelGroupSpec, groups []modelGroup, deployment string) {
		if !slices.ContainsFunc(groups, func(group modelGroup) bool {
			_, quota := cfg.DeploymentQuotas[group.Deployment]
			return group.TokensPerMinute > 0 || quota
		}) {
			return
		}
		var least int
		var err error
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
		ceiling := spec.prefix + "TOKENS_PER_MINUTE"
		if tokens := groups[0].TokensPerMinute; 0 < tokens && tokens <= least {
			problems.invalid(ceiling, ceilingServesNoCall(ceiling, tokens, charged))
		}
		for _, group := range groups {
			if quota, named := cfg.DeploymentQuotas[group.Deployment]; named && quota <= least {
				problems.beside(deploymentQuotasSetting, "invalid", fmt.Errorf("%s names %s=%d, not more than %s, which go to that deployment (%s): %s",
					deploymentQuotasSetting, group.Deployment, quota, charged, deployment, quotaServesNoCall), deployment)
			}
		}
	}
	refuse(rewriteDefineModelSpec, []modelGroup{cfg.RewriteDefineModel}, rewriteDefineModelSpec.prefix+"DEPLOYMENT")
	refuse(commandBarModelSpec, []modelGroup{cfg.CommandBarModel}, commandBarModelSpec.prefix+"DEPLOYMENT")
	names := slices.Sorted(maps.Keys(cfg.TestModels))
	for _, kind := range []string{modelKindAnthropic, modelKindAzure} {
		var groups []modelGroup
		for _, name := range names {
			if group := cfg.TestModels[name]; group.Kind == kind {
				groups = append(groups, group)
			}
		}
		refuse(testModelSpec(kind), groups, testModelsSetting)
	}
}

// pacedDeployment is a caller's deployment as the pacer keys it: the caller's kind, the host of
// its endpoint and the deployment's name or the model's id. Every model group builds its key here
// (modelGroup.share), so two callers share one limiter exactly where their keys are equal.
func pacedDeployment(kind, endpoint, name string) (modelpace.Deployment, error) {
	parsed, err := url.Parse(endpoint)
	if err != nil {
		return modelpace.Deployment{}, err
	}
	return modelpace.Deployment{Kind: kind, Host: parsed.Host, Name: name}, nil
}

type modelSignInGroup struct {
	group       *togetherGroup
	kind        string
	kindSetting string
}

// Sign-in readers are decided after every outside fence and quota judgment. A refused or open
// choice may become Azure when fixed, but cannot require any sign-in companion in this run.
func signInHasNoReader(env settingValues, embedder embedderConfig, writing writingSettings, problems *settingProblems) {
	accepted := problems.accepted()
	reads, needs := false, false
	var neededBy string
	var openBases []string
	for _, reader := range writing.signInGroups {
		if writing.standIn.URL != "" {
			continue
		}
		if reader.kind == modelKindAnthropic && accepted(reader.kindSetting) {
			continue
		}
		switch {
		case writing.standIn.Unknown:
			openBases = append(openBases, "DISPATCH_TEST_MODEL_URL")
		case !accepted(reader.kindSetting):
			openBases = append(openBases, reader.kindSetting)
		case reader.kind == "":
			openBases = append(openBases, reader.kindSetting)
		case reader.kind == modelKindAzure && reader.group.needed(accepted):
			reads, needs = true, true
			if neededBy == "" || reader.kindSetting == rewriteDefineModelSpec.prefix+"KIND" {
				neededBy = reader.kindSetting
				if reader.kindSetting != testModelsSetting {
					neededBy += "=azure"
				}
			}
		}
	}
	modelOpen := len(openBases) > 0
	keySet := false
	if embedder.key != nil {
		_, keySet = azureEmbedKey(env, embedder.key)
	}
	switch {
	case embedder.Place == embed.PlaceAzure && embedder.group != nil && embedder.group.needed(accepted):
		if !keySet {
			if embedder.key != nil && embedder.key.err != nil {
				openBases = append(openBases, embedder.key.err.name)
			} else {
				reads = true
			}
		}
	case embedder.Place == embed.PlaceDev && !accepted("DISPATCH_DEV_EMBEDDER"):
		if place := strings.TrimSpace(env.get("DISPATCH_EMBEDDER")); place != "" && place != embed.PlaceBedrock {
			openBases = append(openBases, "DISPATCH_DEV_EMBEDDER")
		}
	case embedder.Place == "":
		if !keySet {
			for _, name := range []string{"DISPATCH_EMBEDDER", "DISPATCH_DEV_EMBEDDER"} {
				if !accepted(name) {
					openBases = append(openBases, name)
				}
			}
		}
	}
	signIn := readAzureSignIn(env)
	switch {
	case !reads && len(openBases) > 0 && (!keySet || modelOpen):
		for _, name := range signIn.set {
			problems.beside(name, "conflict", nil, openBases...)
		}
	case !reads:
		unread := "DISPATCH_EMBEDDER is not azure and no model group's kind is azure: the shared Azure sign-in is read by an azure embedder and by each azure model group"
		if embedder.Place == "" && keySet {
			unread = "a refused embedder setting leaves the embedder's place open and no model group's kind is azure: DISPATCH_EMBEDDER=azure takes the sign-in or " + azureKeyNames + " alone, and no other place reads it"
		}
		if len(signIn.set) > 0 && !problems.has(signIn.set...) {
			err := fmt.Errorf("%s set, but %s", strings.Join(signIn.set, ", "), unread)
			if keySet {
				key, _ := azureEmbedKey(env, embedder.key)
				err = azureCredentialConflict(key, signIn)
			}
			problems.group("conflict", err, signIn.set...)
		}
	case reads:
		signIn.require(problems, func(func(string) bool) bool { return needs }, fmt.Errorf("%s needs the keyless Azure sign-in (%s): an azure model group takes no API key", neededBy, azureKeylessNames))
	}
}

// modelKinds is what each kind of model group reads: the schemes its endpoint may have, the route
// its client appends to the endpoint, and the settings of a group it takes no value from, with
// why.
var modelKinds = map[string]struct {
	schemes []string
	route   string
	notRead []string
	why     string
}{
	modelKindAzure: {schemes: []string{"https"}, route: "/chat/completions", notRead: []string{"KEY_FILE"},
		why: "an azure group signs in with the shared Azure sign-in and presents no key"},
	// The model gateway serves plain HTTP inside the cluster: http is taken for a cluster-local
	// host alone (embed.ClusterLocalHost).
	modelKindAnthropic: {schemes: []string{"http", "https"}, route: "/v1/messages", notRead: []string{"API_VERSION", "SCOPE"},
		why: "an anthropic group sends no api-version and asks for no Azure token"},
}

type groupReading struct {
	standIn standInModel
	listed  bool
}

// Endpoint syntax common to both kinds is judged without the kind. Azure's stricter scheme
// check rests on KIND, while endpoint and credential use rest on a stand-in that may replace
// them. This keeps independent refusals without accepting a value beside a refused choice.
func resolveModelGroup(env settingValues, spec modelGroupSpec, reading groupReading, problems *settingProblems) (modelGroup, modelSignInGroup) {
	prefix, whose, standIn := spec.prefix, spec.whose, reading.standIn
	set := settingsSet(env, prefix)
	if len(set) == 0 && !spec.listed {
		return modelGroup{}, modelSignInGroup{}
	}
	value := func(field string) string {
		switch {
		case spec.listed && field == "KIND":
			return spec.soleKind
		case spec.listed && field == "DEPLOYMENT":
			return ""
		case spec.soleKind == modelKindAnthropic && (field == "API_VERSION" || field == "SCOPE"):
			return ""
		case spec.listed && spec.soleKind == modelKindAzure && field == "KEY_FILE":
			return ""
		}
		return strings.TrimSpace(env.get(prefix + field))
	}
	group := modelGroup{Kind: value("KIND"), Deployment: value("DEPLOYMENT"), APIVersion: value("API_VERSION")}
	kind, known := modelKinds[group.Kind]
	if group.Kind != "" && (!known || spec.soleKind != "" && group.Kind != spec.soleKind) {
		expected := "azure or anthropic"
		if spec.soleKind != "" {
			expected = spec.soleKind
		}
		problems.invalid(prefix+"KIND", fmt.Errorf("%sKIND=%q (expected %s)", prefix, group.Kind, expected))
		kind, known = modelKinds[spec.soleKind]
	}
	kindSetting := prefix + "KIND"
	if spec.listed {
		kindSetting = testModelsSetting
	}
	endpointRefusal := func(endpoint string, schemes []string, route string) error {
		if err := credentialURLRefusal(prefix+"ENDPOINT", "an endpoint's URL", endpoint); err != nil {
			return err
		}
		parsed, err := url.Parse(endpoint)
		switch {
		case err != nil || !slices.Contains(schemes, parsed.Scheme) || parsed.Host == "" || strings.ContainsAny(endpoint, "?#"):
			return fmt.Errorf("%sENDPOINT=%q (expected an absolute %s URL with a host and no query or fragment, the base URL %s is appended to)",
				prefix, redact.URL(endpoint), strings.Join(schemes, " or "), route)
		case parsed.Scheme == "http" && !embed.ClusterLocalHost(parsed.Hostname()):
			return fmt.Errorf("%sENDPOINT=%q is http to a host outside the cluster, which would carry %s model group's key in clear text: use https, or http to localhost, a loopback address or a cluster Service (*.svc, *.cluster.local)",
				prefix, redact.URL(endpoint), whose)
		}
		return nil
	}
	if endpoint := value("ENDPOINT"); endpoint != "" && standIn.URL == "" {
		rules := modelKinds[modelKindAnthropic]
		if spec.listed && known {
			rules = kind
		}
		own := endpointRefusal(endpoint, rules.schemes, rules.route)
		if known && !spec.listed {
			beside := endpointRefusal(endpoint, kind.schemes, kind.route)
			if own != nil {
				own = beside
			}
			problems.beside(prefix+"ENDPOINT", "invalid", beside, kindSetting)
		}
		problems.invalid(prefix+"ENDPOINT", own)
	}
	for _, field := range []string{"API_VERSION", "SCOPE", "KEY_FILE"} {
		if value(field) == "" {
			continue
		}
		var refusal error
		if slices.Contains(kind.notRead, field) {
			refusal = fmt.Errorf("%s%s set, but %sKIND is %s: %s", prefix, field, prefix, group.Kind, kind.why)
		}
		if spec.listed {
			problems.add(prefix+field, "conflict", refusal)
		} else {
			problems.beside(prefix+field, "conflict", refusal, kindSetting)
		}
	}
	if value("TOKENS_PER_MINUTE") != "" {
		var err error
		group.TokensPerMinute, err = positiveSetting(env, prefix+"TOKENS_PER_MINUTE")
		problems.invalid(prefix+"TOKENS_PER_MINUTE", err)
	}
	for _, field := range []string{"ENDPOINT", "KEY_FILE", "SCOPE"} {
		if value(field) == "" || standIn.URL == "" && !standIn.Unknown {
			continue
		}
		var refusal error
		if standIn.URL != "" {
			refusal = fmt.Errorf("%s%s set beside DISPATCH_TEST_MODEL_URL: the stand-in model takes the place of the group's endpoint and credential, so set one or the other", prefix, field)
		}
		problems.beside(prefix+field, "conflict", refusal, "DISPATCH_TEST_MODEL_URL")
	}
	if spec.listed {
		for _, name := range set {
			problems.beside(name, "conflict", nil, testModelsSetting)
		}
	}
	needed := []string{"KIND", "ENDPOINT", "DEPLOYMENT", "TOKENS_PER_MINUTE"}
	if spec.listed {
		needed = []string{"ENDPOINT", "TOKENS_PER_MINUTE"}
	}
	if standIn.URL != "" || standIn.Unknown {
		needed = slices.DeleteFunc(needed, func(field string) bool { return field == "ENDPOINT" })
	} else if cmp.Or(spec.soleKind, group.Kind) == modelKindAnthropic {
		needed = append(needed, "KEY_FILE")
	}
	members := make([]togetherMember, 0, len(needed)+len(set))
	for _, field := range needed {
		members = append(members, member(prefix+field, value(field) != ""))
	}
	for _, name := range set {
		if !slices.Contains(needed, strings.TrimPrefix(name, prefix)) {
			members = append(members, member(name, true))
		}
	}
	together := problems.setTogether(members, func(accepted func(string) bool) bool {
		return spec.listed && reading.listed && accepted(testModelsSetting)
	}, func(missing []string) error {
		if spec.listed && len(set) == 0 {
			return fmt.Errorf("%s names an %s model, but no %s* setting is set: %s group is set whole or not at all", testModelsSetting, spec.soleKind, prefix, whose)
		}
		return fmt.Errorf("%s set, but %s missing: %s model group is set whole or not at all", strings.Join(set, ", "), strings.Join(missing, ", "), whose)
	})
	if standIn.URL != "" {
		group.Endpoint, group.StandIn = standIn.URL, true
	} else if !standIn.Unknown {
		group.Endpoint = value("ENDPOINT")
		switch group.Kind {
		case modelKindAnthropic:
			group.KeyFile = value("KEY_FILE")
		case modelKindAzure:
			group.Scope = cmp.Or(value("SCOPE"), embed.DefaultEntraScope)
			signIn := readAzureSignIn(env)
			group.TenantID, group.ClientID, group.FederatedToken = signIn.TenantID, signIn.ClientID, signIn.TokenFile
		}
	}
	signIn := modelSignInGroup{group: together, kind: group.Kind, kindSetting: kindSetting}
	return group, signIn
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

// A model name may ask for an effort on either protocol; the list is parsed whole before any
// listed kind can enable companion requirements.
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

// A malformed list may omit either kind when fixed. Its groups keep only independent value
// judgments and ceilings; no entry from a valid prefix of the list enables a requirement.
func resolveTestModels(env settingValues, testHooksEnabled bool, reading groupReading, problems *settingProblems) (map[string]modelGroup, []modelSignInGroup) {
	raw := strings.TrimSpace(env.get(testModelsSetting))
	if raw != "" && !testHooksEnabled {
		problems.invalid(testModelsSetting, testHooksRequired(testModelsSetting))
		refuseUnlistedTestModelKinds(env, nil, problems)
		return nil, nil
	}
	var entries []testModelEntry
	seen := map[string]bool{}
	refused := false
	for _, entry := range strings.Split(raw, ",") {
		if entry = strings.TrimSpace(entry); entry == "" {
			continue
		}
		parsed, err := parseTestModelEntry(entry, seen)
		if err != nil {
			problems.invalid(testModelsSetting, err)
			refused = true
		} else {
			entries = append(entries, parsed)
		}
	}
	if refused {
		ceilings := map[string]modelGroup{}
		var readers []modelSignInGroup
		for _, kind := range []string{modelKindAnthropic, modelKindAzure} {
			group, reader := resolveModelGroup(env, testModelSpec(kind), reading, problems)
			readers = append(readers, reader)
			if group.TokensPerMinute > 0 {
				ceilings[kind] = modelGroup{Kind: kind, TokensPerMinute: group.TokensPerMinute}
			}
		}
		return ceilings, readers
	}
	reading.listed = true
	var models map[string]modelGroup
	kinds := map[string]modelGroup{}
	var readers []modelSignInGroup
	for _, entry := range entries {
		group, resolved := kinds[entry.kind]
		if !resolved {
			var reader modelSignInGroup
			group, reader = resolveModelGroup(env, testModelSpec(entry.kind), reading, problems)
			kinds[entry.kind] = group
			readers = append(readers, reader)
		}
		group.Deployment, group.Effort = entry.id, entry.effort
		if models == nil {
			models = make(map[string]modelGroup, len(entries))
		}
		models[entry.name] = group
	}
	refuseUnlistedTestModelKinds(env, kinds, problems)
	return models, readers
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

// deploymentQuotasSetting gives each deployment's tokens-per-minute quota, by the deployment's
// name.
const deploymentQuotasSetting = "DISPATCH_MODEL_DEPLOYMENT_QUOTAS"

// deploymentQuotas reads DISPATCH_MODEL_DEPLOYMENT_QUOTAS: a comma list of name=tokens_per_minute,
// each name once, each quota a positive integer. Unset, it is nil.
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

// listSetting reads a comma list of rule sets from known, each once in the order given; unset or
// empty, it is fallback.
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
