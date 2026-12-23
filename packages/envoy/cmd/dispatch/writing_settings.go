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
// deployments' quotas, and, in dispatchd-test, a test process's stand-in model and test models
// (writing_settings_testhooks.go). It reads them into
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
// (leastPrompt).
type modelGroupSpec struct {
	prefix, whose, calls string
	replyBound           int
	leastPrompt          func(rules []reviewer.RuleSet) (int, error)
}

// rewriteDefineModelSpec is Rewrite and Define's model group, which sends rewrites and
// definitions.
var rewriteDefineModelSpec = modelGroupSpec{"DISPATCH_REWRITE_DEFINE_MODEL_", "Rewrite and Define's", "rewrites and definitions", reviewer.DefaultOutputTokens,
	reviewerPrompts(reviewer.PurposeRewrite, reviewer.PurposeDefine)}

// commandBarModelSpec is the command bar's model group, which the card's short answers call. Its
// calls have no reply bound: each reserves what every call of a card's run sends, the rules and
// the seed's frame (going.LeastCallChars), and settles to its reported usage after the call.
var commandBarModelSpec = modelGroupSpec{"DISPATCH_COMMAND_BAR_MODEL_", "the command bar's", "short answers", 0,
	func([]reviewer.RuleSet) (int, error) { return going.LeastCallChars(), nil }}

// reviewerPrompts is the shortest system prompt of the reviewer package's calls of purposes under
// rules (reviewer.LeastSystemPromptRunes).
func reviewerPrompts(purposes ...string) func([]reviewer.RuleSet) (int, error) {
	return func(rules []reviewer.RuleSet) (int, error) {
		return reviewer.LeastSystemPromptRunes(rules, purposes...)
	}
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

// The reply bound of Rewrite and Define's calls, and the least the calls of their group and of the
// command bar's group are charged under the default rule sets, as the settings table's
// descriptions state them.
var (
	rewriteDefineReplyBound  = strconv.Itoa(rewriteDefineModelSpec.replyBound)
	rewriteDefineLeastCharge = leastChargeText(rewriteDefineModelSpec)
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
	// TestModelURL is DISPATCH_TEST_MODEL_URL, read only in dispatchd-test: the stand-in model
	// every set group's Endpoint is.
	TestModelURL string
	// TestModels are the models a test request may name in its Dispatch-Test-Model header
	// (DISPATCH_TEST_MODELS), read only in dispatchd-test, by name: each is the group of its
	// kind's DISPATCH_TEST_MODELS_<KIND>_* settings with the name's id as its Deployment and the
	// name's effort, if it names one, as its Effort. Beside a refused list, which only config
	// check and migrate read on beside, it holds each kind's ceiling alone, keyed by the kind
	// (resolveTestModels). The production build's type is empty.
	TestModels testModelGroups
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
// set group calls in place of its own endpoint and credential, "" for none. Unknown says
// dispatchd-test refused the URL, which only config check and migrate read on beside: a fix may
// leave it unset or set a stand-in, so whether a stand-in takes a group's place is unknown. The
// production build reads no stand-in, since refuseTestSettings has refused the setting.
type standInModel struct {
	URL     string
	Unknown bool
}

// resolveWritingSettings reads the settings of Rewrite and Define and of the command bar's model
// group, and refuses, naming the setting, every value they could not run on: a rule set they do
// not apply, a malformed quota, a model group set in part (resolveModelGroup), a command bar group
// of any kind but anthropic, a minute's quota no call of the calls it paces fits in
// (refuseQuotaNoCallFits). In dispatchd-test it reads the stand-in model and the test models first
// (resolveWritingTestSettings); the production build has refused their settings by then
// (refuseTestSettings), and reads none. DISPATCH_REVIEWER_RULES left unset is the default the
// reviewer package exports, the one place that default is written. Beside a DISPATCH_TEST_MODEL_URL
// refused in dispatchd-test, which only config check and migrate read on beside, each group reads
// the stand-in as unknown (standInModel).
func resolveWritingSettings(env settingValues, problems *settingProblems) writingSettings {
	var cfg writingSettings
	standIn := resolveWritingTestSettings(env, &cfg, problems)
	if problems.stop() {
		return cfg
	}
	spec := rewriteDefineModelSpec
	cfg.RewriteDefineModel = resolveModelGroup(env, spec.prefix, spec.whose, "", standIn, problems)
	if problems.stop() {
		return cfg
	}
	// The card's calls carry cache marks only on the Anthropic protocol (agentloop/doc.go), so the
	// command bar's group is anthropic alone, and it has no row for the fields only an azure group
	// reads (its api-version and scope), so each reads as unset, as a test model kind's does
	// (resolveTestModelKind).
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
		// Every fix of the kind is anthropic, so config check and migrate read the group as
		// anthropic, to name what that fix refuses.
		kindRefused = true
		asGroup[spec.prefix+"KIND"] = settingValue{value: modelKindAnthropic, set: true}
	}
	cfg.CommandBarModel = resolveModelGroup(asGroup, spec.prefix, spec.whose, modelKindAnthropic, standIn, problems)
	if kindRefused {
		// A group whose kind is refused keeps what resolveModelGroup's refusedGroup keeps: its
		// ceiling, its endpoint and its deployment, and no kind and no credential.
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
	refuseTestModelQuotas(cfg, refuse)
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
// embedder (embedderPlace) nor any model group is azure (modelGroupsReadSignIn, which reads the
// test models of DISPATCH_TEST_MODELS in dispatchd-test as the boot reads them or, in config check
// and migrate, as whatever the list is fixed to would read them). It is checked once the embedder is resolved, since either reads it. Where a
// refused embedder setting leaves open whether a fix makes the embedder azure, embedderPlace "",
// a set row of the sign-in is refused where every fix leaves an Azure embedding key
// (azureEmbedKey) and no model group reads the sign-in, since every fix refuses it then: the
// azure place takes one credential, and every other place reads no sign-in. It reads a file only
// there, the key file.
func signInHasNoReader(env settingValues, embedderPlace string, problems *settingProblems) {
	var unread string
	switch {
	case embedderPlace != "" && embedderPlace != embed.PlaceAzure:
		unread = "DISPATCH_EMBEDDER is not azure and no model group's kind is azure: the shared Azure sign-in is read by an azure embedder and by each azure model group"
	case embedderPlace == "":
		if _, keySet := azureEmbedKey(env); keySet {
			unread = "a refused embedder setting leaves the embedder's place open and no model group's kind is azure: DISPATCH_EMBEDDER=azure takes the sign-in or " + azureKeyNames + " alone, and no other place reads it"
		}
	}
	if unread == "" || modelGroupsReadSignIn(env, problems.firstOnly) {
		return
	}
	if set := readAzureSignIn(env).set; len(set) > 0 {
		problems.group("conflict", fmt.Errorf("%s set, but %s", strings.Join(set, ", "), unread), set...)
	}
}

// modelGroupsReadSignIn reports whether a model group reads the shared Azure sign-in beside an
// azure embedder: Rewrite and Define's group set with a kind that is not anthropic, or, in
// dispatchd-test, a test model of DISPATCH_TEST_MODELS whose kind is not (testModelsReadSignIn).
// An azure group reads it, and a group whose kind is missing or unknown is counted too, so
// resolveModelGroup's refusal of that kind is the one an operator reads, not a refusal of the
// sign-in beside it. The command bar's group is anthropic alone and never reads it. firstOnly says
// the boot reads it, which stops at its first refusal.
func modelGroupsReadSignIn(env settingValues, firstOnly bool) bool {
	prefix := rewriteDefineModelSpec.prefix
	if len(settingsSet(env, prefix)) > 0 && strings.TrimSpace(env.get(prefix+"KIND")) != modelKindAnthropic {
		return true
	}
	return testModelsReadSignIn(env, firstOnly)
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

// resolveModelGroup reads the model group whose settings begin with prefix. A group none of whose
// settings is set is unset, which is no model. A set group is refused, naming the settings, when
// its kind is neither azure nor anthropic; when it is missing a setting it needs (its kind, its
// endpoint, its deployment, its tokens-per-minute ceiling, and an anthropic group's key file);
// when it sets one its kind does not read (an azure group's key file, an anthropic group's
// api-version or scope); when its endpoint or its ceiling is malformed, or its endpoint is http
// on a host outside the cluster (embed.ClusterLocalHost); and when an azure group finds the shared
// Azure sign-in unset or set in part. Beside a stand-in model (standIn.URL), the stand-in takes
// the place of the group's endpoint and credential: the group needs neither, refuses its endpoint,
// key file and scope, and reads no sign-in. Beside a stand-in that is unknown (standIn.Unknown),
// which a fix may set or leave unset, the group needs no endpoint and no key file, refuses none of
// them as set beside the stand-in, and reads no sign-in; it judges its endpoint by the rules that
// judge it unset, since a stand-in refuses any endpoint, so that what it refuses holds under both
// fixes. Beside a kind it does not know, or none, it reads on unless it stops at the first
// refusal, and refuses what both kinds would: a setting both need missing, a malformed ceiling, a
// setting the stand-in takes the place of, and an endpoint anthropic's rules refuse, since they
// take every endpoint azure's take. Only a kind it knows reads a key file, a scope or the sign-in.
// A group that takes one kind alone (soleKind, empty for a group that takes either) and sets no
// kind needs what that kind needs beside its kind, since every fix of the missing kind is that kind.
func resolveModelGroup(env settingValues, prefix, whose, soleKind string, standIn standInModel, problems *settingProblems) modelGroup {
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
