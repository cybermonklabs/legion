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
	// name's effort, if it names one, as its Effort. Beside a list refused under the hooks, which
	// only config check and migrate read on beside, it holds each kind's ceiling alone, keyed by
	// the kind (resolveTestModels).
	TestModels map[string]modelGroup
}

// modelGroup is one model group as resolveModelGroup checked it. The zero modelGroup is an unset
// group, and a set group holds its Kind's fields alone. A refused group, and one read beside a
// stand-in that is unknown (standInModel), which only config check and migrate hold, keeps only
// its ceiling and the kind, endpoint and deployment no refusal of it names (resolveModelGroup's
// refusedGroup), so its Kind can be "" beside a ceiling, an endpoint or a deployment.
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

// standInModel is DISPATCH_TEST_MODEL_URL as a model group reads it. URL is the stand-in model a
// set group calls in place of its own endpoint and credential, "" for none. Unknown says the URL
// was refused under the test hooks, which only config check and migrate read on beside: a fix may
// leave it unset or set a stand-in, so whether a stand-in takes a group's place is unknown. A URL
// refused for want of the hooks has unset as its only fix, so it reads as unset.
type standInModel struct {
	URL     string
	Unknown bool
}

// resolveWritingSettings reads the settings of Rewrite and Define and of the command bar's model
// group, and refuses, naming the setting, every value they could not run on: a rule set they do
// not apply, a malformed quota, a model group set in part (resolveModelGroup), a command bar group
// of any kind but anthropic, a minute's quota no call of the calls it paces fits in
// (refuseQuotaNoCallFits), and DISPATCH_TEST_MODEL_URL and DISPATCH_TEST_MODELS without the test
// hooks. DISPATCH_REVIEWER_RULES left unset is the default the reviewer package exports, the one
// place that default is written. Beside a DISPATCH_TEST_MODEL_URL refused under the hooks, which
// only config check and migrate read on beside, each group reads the stand-in as unknown
// (standInModel).
func resolveWritingSettings(env settingValues, testHooksEnabled bool, problems *settingProblems) writingSettings {
	var cfg writingSettings
	refused := testHookURL(env, "DISPATCH_TEST_MODEL_URL", testHooksEnabled, &cfg.TestModelURL)
	problems.invalid("DISPATCH_TEST_MODEL_URL", refused)
	if problems.stop() {
		return cfg
	}
	// The rules are read before the groups, and refused after them, so that each group weighs its
	// ceiling against the least its calls are charged, as refuseQuotaNoCallFits does.
	rules, rulesErr := listSetting(env, "DISPATCH_REVIEWER_RULES", reviewer.AllRuleSets, reviewer.DefaultRules)
	reading := groupReading{
		standIn: standInModel{URL: cfg.TestModelURL, Unknown: refused != nil && testHooksEnabled},
		leastCharge: func(spec modelGroupSpec) int {
			least, err := spec.leastCharge(rules)
			if rulesErr != nil {
				least, err = spec.leastChargeUnderAnyRules()
			}
			if err != nil {
				return 0
			}
			return least
		},
	}
	cfg.TestModels = resolveTestModels(env, testHooksEnabled, reading, problems)
	if problems.stop() {
		return cfg
	}
	cfg.RewriteDefineModel = resolveModelGroup(env, rewriteDefineModelSpec, reading, problems)
	if problems.stop() {
		return cfg
	}
	// The command bar's group has no row for the fields only an azure group reads (its api-version
	// and scope), so each reads as unset, as a test model kind's does (resolveTestModelKind).
	spec := commandBarModelSpec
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
		// Every fix of the kind is anthropic or unset, which a group of anthropic alone reads as
		// anthropic (soleKind), so config check and migrate read the group with its kind unset:
		// anthropic, to name what that fix refuses, and with the refused kind counted toward no
		// partial set.
		kindRefused = true
		asGroup[spec.prefix+"KIND"] = settingValue{}
	}
	cfg.CommandBarModel = resolveModelGroup(asGroup, spec, reading, problems)
	if kindRefused {
		// A group whose kind is refused keeps what resolveModelGroup's refusedGroup keeps: its
		// ceiling, its endpoint and its deployment, and no kind and no credential.
		read := cfg.CommandBarModel
		cfg.CommandBarModel = modelGroup{Endpoint: read.Endpoint, StandIn: read.StandIn, Deployment: read.Deployment, TokensPerMinute: read.TokensPerMinute}
	}
	if problems.stop() {
		return cfg
	}
	cfg.ReviewerRules = rules
	problems.invalid("DISPATCH_REVIEWER_RULES", rulesErr)
	if problems.stop() {
		return cfg
	}
	var err error
	cfg.DeploymentQuotas, err = deploymentQuotas(env)
	problems.invalid(deploymentQuotasSetting, err)
	if !problems.stop() {
		refuseQuotaNoCallFits(cfg, problems)
	}
	return cfg
}

// refuseQuotaNoCallFits refuses a minute's quota that could serve no call of a model group or of a
// test model: one at or under the least any of the calls the group sends is charged. A group's
// least is its reply bound and the estimated tokens of the shortest system prompt of its calls
// (modelGroupSpec.leastCharge, modelpace.Charge, the charge the pacer takes): Rewrite and Define's
// rewrites and definitions under DISPATCH_REVIEWER_RULES, and the command bar's short answers,
// whose least is what every call of a card's run sends, the rules and the seed's frame
// (going.LeastCallChars), each call's reservation settled to its reported usage later. The pacer
// charges a call its prompt and its whole reply bound before the call is sent, and refuses for
// good a call that costs more than a minute's whole quota; every call's user message holds some
// of the text. Under such a quota every call would fail with nothing at boot saying why. Two
// settings can be a group's quota, and each is weighed as the pacer reads it, from the shares main
// joins the pacer with (modelGroup.share):
//
//   - the group's own _TOKENS_PER_MINUTE ceiling;
//   - the quota DISPATCH_MODEL_DEPLOYMENT_QUOTAS names for the group's deployment, which is then
//     the deployment's rate.
//
// A test model serves Rewrite and Define's rewrites and definitions, so it is held to the shortest
// of them. A quota for a deployment that no group and no test model names is not weighed.
//
// The boot stops at its first refusal, so it weighs no quota beside any refusal. Config check and
// migrate collect every refusal, and beside each they weigh what holds whatever the refused
// setting is fixed to. A fix of a refused setting is any value its own reader takes; a rule that
// joins that setting to another does not narrow the fixes, since the operator may change either
// side. So a set setting is named beside a refused one only where every such fix refuses it.
// While the rules are refused, each group and each test model is weighed
// against the least its calls are charged under any rule sets
// (modelGroupSpec.leastChargeUnderAnyRules): a fix may name any of them, so only a quota no larger
// than that is refused whatever the rules are fixed to. While the quotas are refused, a group's
// own ceiling is still weighed, and the refused list holds no quota to weigh beside it
// (deploymentQuotas).
//
// Beside a refused setting of a group, a caller's own ceiling is weighed wherever it parsed, and
// the quota DISPATCH_MODEL_DEPLOYMENT_QUOTAS names for its deployment wherever the deployment's
// name was read, since the pacer looks a quota up by that name alone.
func refuseQuotaNoCallFits(cfg writingSettings, problems *settingProblems) {
	// Read before anything is weighed: a refusal of the rules below comes from a list that was
	// read, and leaves the next group weighed against it.
	rulesRefused := problems.has("DISPATCH_REVIEWER_RULES")
	// refuse weighs a group's ceiling, then the quota DISPATCH_MODEL_DEPLOYMENT_QUOTAS names for
	// its deployment, against the least its calls are charged. ceiling and deployment are the
	// settings that name the group's two. A share of no tokens sets no ceiling, as the pacer reads
	// it, and a deployment whose name was not read is "", for which the list names no quota
	// (deploymentQuotas).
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
		// A test model's kind is never withheld: resolveTestModelKind sets it, and beside a
		// refused list resolveTestModels does, so no refusal of the group names it.
		spec := testModelSpec(group.Kind)
		refuse(spec, group, spec.prefix+"TOKENS_PER_MINUTE", testModelsSetting)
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

// signInHasNoReader refuses the shared Azure sign-in set where nothing reads it: neither the
// embedder (embedder.Place) nor any model group is azure (modelGroupsReadSignIn, which reads the
// test models of DISPATCH_TEST_MODELS as the boot reads them or, in config check and migrate, as
// whatever the list is fixed to would read them, with or without the test hooks,
// testHooksEnabled). It is checked once the embedder is resolved, since either reads it. Where a
// refused embedder setting leaves open whether a fix makes the embedder azure, embedder.Place "",
// a set row of the sign-in is refused where every fix leaves an Azure embedding key
// (azureEmbedKey, from the key resolveEmbedder read) and no model group reads the sign-in, since
// every fix refuses it then: the azure place takes one credential, and every other place reads no
// sign-in.
func signInHasNoReader(env settingValues, embedder embedderConfig, testHooksEnabled bool, problems *settingProblems) {
	var unread string
	switch {
	case embedder.Place != "" && embedder.Place != embed.PlaceAzure:
		unread = "DISPATCH_EMBEDDER is not azure and no model group's kind is azure: the shared Azure sign-in is read by an azure embedder and by each azure model group"
	case embedder.Place == "" && embedder.key != nil:
		if _, keySet := azureEmbedKey(env, embedder.key); keySet {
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

// modelGroupsReadSignIn reports whether a model group reads the shared Azure sign-in beside an
// azure embedder: Rewrite and Define's group set with a kind that is not anthropic, or a test
// model of DISPATCH_TEST_MODELS whose kind is not. An azure group reads it, and a group whose kind
// is missing or unknown is counted too, so resolveModelGroup's refusal of that kind is the one an
// operator reads, not a refusal of the sign-in beside it. The command bar's group is anthropic
// alone and never reads it. The boot (firstOnly) counts each entry of the list as given, whose own
// refusal it reads after. Config check and migrate count what holds whatever the list is fixed to:
// without the test hooks (testHooksEnabled) its one fix is unset, so no entry reads the sign-in;
// under them a list parseTestModelEntry refuses may be fixed to list an azure model, so it reads
// the sign-in, and a list it takes reads it where it lists an azure model.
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

// groupReading is what a model group is read beside: the stand-in model (standInModel), and
// leastCharge, the least the calls of a spec's group are charged as refuseQuotaNoCallFits weighs a
// ceiling (under the rules, or under any rule sets while the rules are refused), which a ceiling
// must be more than to serve a call; 0 where neither could be read.
type groupReading struct {
	standIn     standInModel
	leastCharge func(modelGroupSpec) int
}

// resolveModelGroup reads the model group spec names. A group none of whose settings is set is
// unset, which is no model. A set group is refused, naming the settings, when its kind is neither
// azure nor anthropic; when it sets one its kind does not read (an azure group's key file, an
// anthropic group's api-version or scope); when its endpoint or its ceiling is malformed, or its
// endpoint is http on a host outside the cluster (embed.ClusterLocalHost); when it is missing a
// setting it needs (its kind, its endpoint, its deployment, its tokens-per-minute ceiling, and an
// anthropic group's key file), by the set-together rule (setTogether), which a list that names the
// group (spec.listed) requires whatever its settings hold; and when an azure group finds the
// shared Azure sign-in unset or set in part. A set one is taken where nothing in the run refuses
// it: a ceiling not more than the least its calls are charged (reading.leastCharge), which
// refuseQuotaNoCallFits refuses, is not. Beside a stand-in model (standIn.URL), the stand-in takes
// the place of the group's endpoint and credential: the group needs neither, refuses its endpoint,
// key file and scope, and reads no sign-in. Beside a stand-in that is unknown (standIn.Unknown),
// which a fix may set or leave unset, the group needs no endpoint and no key file, takes none of
// them, since a set stand-in refuses each, refuses none of them as set beside the stand-in, and
// reads no sign-in; it judges its endpoint by the rules that judge it unset, so that what it
// refuses holds under both fixes. Beside a kind it does not know, or none, it reads on unless it
// stops at the first refusal, and refuses what both kinds would: a setting both need missing, a
// malformed ceiling, a setting the stand-in takes the place of, and an endpoint anthropic's rules
// refuse, since they take every endpoint azure's take. Only a kind it knows reads a key file, a
// scope or the sign-in. A group that takes one kind alone (spec.soleKind) and sets no kind needs
// what that kind needs beside its kind, since every fix of the missing kind is that kind. Each set
// one's own refusal is filed before the requirement, so the boot names it first.
func resolveModelGroup(env settingValues, spec modelGroupSpec, reading groupReading, problems *settingProblems) modelGroup {
	prefix, whose, standIn := spec.prefix, spec.whose, reading.standIn
	set := settingsSet(env, prefix)
	if len(set) == 0 {
		return modelGroup{}
	}
	before := len(problems.found)
	value := func(field string) string { return strings.TrimSpace(env.get(prefix + field)) }
	group := modelGroup{Kind: value("KIND"), Deployment: value("DEPLOYMENT"), APIVersion: value("API_VERSION")}
	// refusedGroup is what a refused group keeps, for refuseQuotaNoCallFits to weigh beside the
	// refusal, and so is a group read beside a stand-in that is unknown, whose endpoint is unread.
	// Nothing builds it: the boot stops at its first refusal, and config check and migrate exit
	// before they build anything. It keeps only the ceiling and the kind, endpoint and deployment
	// that no refusal recorded while this group was read names, and no credential: a name
	// recorded before, a setting outside the table or a removed one, withholds nothing.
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
	// Past a kind refused or missing, which only config check and migrate read on beside, the
	// endpoint is judged by anthropic's rules: they take every endpoint azure's take, so what they
	// refuse both kinds refuse.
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
	for _, field := range kind.notRead {
		if value(field) != "" {
			problems.add(prefix+field, "conflict", fmt.Errorf("%s%s set, but %sKIND is %s: %s", prefix, field, prefix, group.Kind, kind.why))
		}
	}
	var ceilingErr error
	if value("TOKENS_PER_MINUTE") != "" {
		group.TokensPerMinute, ceilingErr = positiveSetting(env, prefix+"TOKENS_PER_MINUTE")
		problems.invalid(prefix+"TOKENS_PER_MINUTE", ceilingErr)
	}
	switch {
	case standIn.Unknown:
		// A fix may set a stand-in, beside which the endpoint, the key file and the scope are
		// refused and no sign-in is read, or leave it unset, where each is read. An endpoint the
		// rules refuse is refused under both fixes, so it is named. The key file, the scope and
		// the sign-in, which only the unset fix reads, are not judged.
		if endpoint := value("ENDPOINT"); endpoint != "" {
			problems.invalid(prefix+"ENDPOINT", endpointRefusal(endpoint))
		}
	case standIn.URL != "":
		for _, field := range []string{"ENDPOINT", "KEY_FILE", "SCOPE"} {
			if value(field) != "" {
				problems.add(prefix+field, "conflict", fmt.Errorf("%s%s set beside DISPATCH_TEST_MODEL_URL: the stand-in model takes the place of the group's endpoint and credential, so set one or the other", prefix, field))
			}
		}
	default:
		if endpoint := value("ENDPOINT"); endpoint != "" {
			problems.invalid(prefix+"ENDPOINT", endpointRefusal(endpoint))
		}
	}
	standsIn := standIn.URL != "" || standIn.Unknown
	takes := func(field string) bool {
		switch {
		case field == "KIND":
			return known
		case standsIn && (field == "ENDPOINT" || field == "KEY_FILE" || field == "SCOPE"):
			return false
		case field == "ENDPOINT":
			return endpointRefusal(value(field)) == nil
		case field == "TOKENS_PER_MINUTE":
			return ceilingErr == nil && group.TokensPerMinute > reading.leastCharge(spec)
		}
		return !slices.Contains(kind.notRead, field)
	}
	needed := []string{"KIND", "ENDPOINT", "DEPLOYMENT", "TOKENS_PER_MINUTE"}
	switch {
	case standsIn:
		needed = slices.DeleteFunc(needed, func(field string) bool { return field == "ENDPOINT" })
	case cmp.Or(group.Kind, spec.soleKind) == modelKindAnthropic:
		needed = append(needed, "KEY_FILE")
	}
	var members []togetherMember
	for _, field := range needed {
		members = append(members, togetherMember{prefix + field, value(field) != "", value(field) != "" && takes(field)})
	}
	for _, name := range set {
		if field := strings.TrimPrefix(name, prefix); !slices.Contains(needed, field) {
			members = append(members, togetherMember{name, true, takes(field)})
		}
	}
	problems.setTogether(members, spec.listed, func(missing []string) error {
		return fmt.Errorf("%s set, but %s missing: %s model group is set whole or not at all", strings.Join(set, ", "), strings.Join(missing, ", "), whose)
	})
	if problems.stop() {
		return refusedGroup()
	}
	switch {
	case standIn.Unknown:
	case standIn.URL != "":
		group.Endpoint, group.StandIn = standIn.URL, true
	default:
		group.Endpoint = value("ENDPOINT")
		switch group.Kind {
		case modelKindAnthropic:
			group.KeyFile = value("KEY_FILE")
		case modelKindAzure:
			group.Scope = cmp.Or(value("SCOPE"), embed.DefaultEntraScope)
			signIn := readAzureSignIn(env)
			group.TenantID, group.ClientID, group.FederatedToken = signIn.TenantID, signIn.ClientID, signIn.TokenFile
			signIn.require(problems, true, fmt.Errorf("%sKIND=azure needs the keyless Azure sign-in (%s): %s model group takes no API key", prefix, azureKeylessNames, whose))
		}
	}
	if len(problems.found) != before || standIn.Unknown {
		return refusedGroup()
	}
	return group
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
// azure or anthropic, refused without the test hooks. A name is a model's id, or `<id>:<effort>`
// with effort one of testModelEfforts, which asks that model for that effort; an effort not in
// that list is refused, naming it (parseTestModelEntry). The test models of one kind are that
// kind's DISPATCH_TEST_MODELS_<KIND>_* settings read as a model group of the kind
// (resolveTestModelKind), each with its name's id as the deployment its requests name. The
// settings of a kind that no listed model has are refused. Unset, it is nil.
//
// The boot stops at its first refusal. Config check and migrate read on beside a refused list and
// name what every fix of it refuses. Without the hooks its one fix is unset, so they read it as
// unset: no model, and each set setting of a kind refused as no listed model's. Under the hooks a
// fix may list each kind and each model or leave it out, so they hold no model a request may
// name, and name a set setting of a kind where the kind's listed reading refuses it
// (resolveTestModelKind): a malformed ceiling, an endpoint the kind refuses, and an endpoint, a
// key file or a scope set beside the stand-in model. A fix that leaves the kind out refuses each
// of its set settings, so each of those is refused whatever the list is fixed to. So is a ceiling
// that parsed but that no call of its kind fits in: a fix that lists the kind weighs the ceiling
// against the least a call of the kind is charged, whatever model it names (testModelSpec), so
// they hold each kind's ceiling alone, keyed by the kind, as a group with no endpoint and no
// deployment, which refuseQuotaNoCallFits weighs as it weighs a listed model.
func resolveTestModels(env settingValues, testHooksEnabled bool, reading groupReading, problems *settingProblems) map[string]modelGroup {
	raw := strings.TrimSpace(env.get(testModelsSetting))
	if raw != "" && !testHooksEnabled {
		problems.invalid(testModelsSetting, fmt.Errorf("DISPATCH_TEST_HOOKS=1 required with %s", testModelsSetting))
		if problems.stop() {
			return nil
		}
		refuseUnlistedTestModelKinds(env, nil, problems)
		return nil
	}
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
			group = resolveTestModelKind(env, parsed.kind, reading, read)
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
			group := resolveTestModelKind(env, kind, reading, &listed)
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
func resolveTestModelKind(env settingValues, kind string, reading groupReading, problems *settingProblems) modelGroup {
	spec := testModelSpec(kind)
	prefix, whose, standIn := spec.prefix, spec.whose, reading.standIn
	if len(settingsSet(env, prefix)) == 0 {
		members := []togetherMember{{name: prefix + "TOKENS_PER_MINUTE"}}
		if standIn.URL == "" && !standIn.Unknown {
			members = append(members, togetherMember{name: prefix + "ENDPOINT"})
			if kind == modelKindAnthropic {
				members = append(members, togetherMember{name: prefix + "KEY_FILE"})
			}
		}
		problems.setTogether(members, spec.listed, func([]string) error {
			return fmt.Errorf("%s names an %s model, but no %s* setting is set: %s group is set whole or not at all", testModelsSetting, kind, prefix, whose)
		})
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
	return resolveModelGroup(asGroup, spec, reading, problems)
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
