package config

import (
	"context"
	"fmt"
	"math"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"time"

	"gopkg.in/yaml.v3"

	"github.com/sjawhar/legion/daemon/internal/ompsessions"
	"github.com/sjawhar/legion/daemon/internal/yamlerr"
)

const (
	answersKey           = "answers"
	routesFileKey        = answersKey + ".routes_file"
	conversationStoreKey = answersKey + ".conversation_store"
	webSearchKey         = answersKey + ".web_search"
)

// AnswerProvider is a model provider the answer loop calls, a key of `answers.providers`: the name
// `answers.routes_file`, the agents' Oh My Pi model-routes file, gives the provider, whatever API
// the provider uses.
type AnswerProvider string

// AnswerAnthropic is the provider named anthropic, through which every web search runs, on
// Anthropic's Messages API with its web search tool (Answers.WebSearchOff).
const AnswerAnthropic AnswerProvider = "anthropic"

var answerModelID = regexp.MustCompile(`^([^/\s]+)/\S+$`)

// Answers is the settled `answers` block: what the daemon's model loop needs to answer a question
// to an agent that is not running, from that agent's own conversation. Config.Answers is nil when
// the file sets none, or sets one that names no model provider (answersOffWithNoProvider) or no
// connection to the conversation store its runtime.kubernetes.session_store reads through
// (answersOff), or sets one beside `dispatch_token_broker: true` (answersOffUnderBroker), and the
// loop is then off.
type Answers struct {
	RoutesFile        string
	Providers         map[AnswerProvider]AnswerEndpoint
	Prices            map[string]AnswerPrice
	ConversationStore ConversationStore
	Bounds            AnswerBounds
	WebSearch         *AnswerWebSearch
}

// AnswerWebSearch is the settled `answers.web_search`, the loop's web_search tool: Model, the
// Anthropic model each search runs on, as answers.prices names it (`anthropic/<model>`), whose
// price there prices a search call's tokens; and PricePerSearch, USD per web search the provider
// runs, a plain number and not per million tokens.
type AnswerWebSearch struct {
	Model          string
	PricePerSearch float64
}

// WebSearchOff is why the loop offers no web_search tool, "" where it offers one: the file sets no
// answers.web_search block, or answers.providers names no anthropic, the provider every search runs
// on. No daemon code calls it yet; nothing else of the block changes for it.
func (a Answers) WebSearchOff() string {
	if a.WebSearch == nil {
		return "no " + webSearchKey + " block (set its model and price_per_search)"
	}
	if _, ok := a.Providers[AnswerAnthropic]; !ok {
		return answersKey + ".providers names no anthropic, the provider every search runs on"
	}
	return ""
}

// AnswerEndpoint is one `answers.providers.<provider>` entry: the base URL the provider's API is
// called at, and the key it is called with.
type AnswerEndpoint struct {
	BaseURL    string
	Credential AnswerCredential
}

// AnswerCredential is a provider's key as the file names it: exactly one of File, the file that
// holds the key (`api_key_file`), kept as an absolute path (resolveAnswers), and Command, a shell
// command that prints the key (`api_key_command`). Neither the load, `legion config check`
// included, nor boot reads the file or runs the command. For an answer, Oh My Pi reads the key at
// the answer's first model call and again after a 401, and it reads the file or runs the command
// under its own environment in an empty directory of the answer engine's own: so File is absolute,
// and a key command names its program and its files by absolute path and takes its inputs as
// arguments. For web_search, the daemon reads the key again on each search (Read), so a key the
// operator rotates, or a short-lived token a command mints, is the one each search carries.
type AnswerCredential struct {
	File    string
	Command string
	key     string
}

// Read is the provider's key now, as the daemon reads it for each web_search call: the file read
// again, or the command run again (under sh, with the daemon's environment less its NATS seeds,
// ended with ctx), its surrounding whitespace trimmed. An answer's model calls do not call it:
// Oh My Pi reads the key for them (AnswerCredential). An unreadable or empty file, and a command
// that fails or prints nothing, are refusals naming the key; no refusal and no log line carries
// the key itself.
func (c AnswerCredential) Read(ctx context.Context) (string, error) {
	switch {
	case c.File != "":
		return ReadSecretPointer(c.key+".api_key_file", c.File)
	case c.Command != "":
		return runKeyCommand(ctx, c.Command, c.key+".api_key_command")
	default:
		return "", fmt.Errorf("%s names neither api_key_file nor api_key_command", c.key)
	}
}

// AnswerPrice is one model's `answers.prices` entry, each USD per million tokens: input read
// fresh, output, input written to the provider's cache, and input read from it.
type AnswerPrice struct {
	Input      float64
	Output     float64
	CacheWrite float64
	CacheRead  float64
}

// ConversationStore is the settled `answers.conversation_store`: the daemon's own way into the
// database the deployment's conversations live in. Under runtime.kubernetes.session_store postgres,
// DSNFile is the file holding that database's postgres:// URL, kept as an absolute path that no
// daemon code reads yet: an absolute one as written, and a relative one resolved against the
// file's directory, and against the working directory too where the file was named by a relative
// path (absoluteUnderConfig); under runtime.tmux.session_store postgres it is
// runtime.tmux.session_dsn_file, kept the same way (resolveTmux), the file the daemon is to share
// with its panes. Under cloudsql-iam, Database is the instance and database
// runtime.kubernetes.session_database names with the IAM login the daemon signs in as. Both are
// empty under runtime tmux's files store, whose conversations are files on the daemon's own host.
type ConversationStore struct {
	DSNFile  string
	Database ompsessions.Database
}

// AnswerBounds are `answers.bounds`: how long one answer may take, how many model calls it may make
// and how many tokens each may write; how long one `gh` or `dispatch` call may run and how much of
// its output, or of a web search's result, the model reads; how many gh and dispatch calls one
// answer may make, counted per tool (at most GHCalls gh calls, and apart from them at most GHCalls
// dispatch calls; a web search has a bound of its own, which the loop's web search tool holds);
// how many questions the project answers at once; and how many USD the project spends a UTC day.
type AnswerBounds struct {
	Answer        time.Duration
	ModelCalls    int
	OutputTokens  int
	GHCall        time.Duration
	GHOutputChars int
	GHCalls       int
	Concurrent    int
	DailyUSD      float64
}

func defaultAnswerBounds() AnswerBounds {
	return AnswerBounds{
		Answer: 180 * time.Second, ModelCalls: 8, OutputTokens: 4000, GHCall: 30 * time.Second,
		GHOutputChars: 60000, GHCalls: 20, Concurrent: 4, DailyUSD: 50,
	}
}

type answersFile struct {
	routesFile    string
	providers     map[AnswerProvider]AnswerEndpoint
	providerKeys  []providerKey
	prices        map[string]AnswerPrice
	bounds        AnswerBounds
	webSearch     *AnswerWebSearch
	storeSet      bool
	dsnFile, user string
}

type providerKey struct {
	name  AnswerProvider
	node  *yaml.Node
	field string
}

func readAnswers(value *yaml.Node, key string) (*answersFile, error) {
	if value.Tag == "!!null" {
		return nil, nil
	}
	if value.Kind != yaml.MappingNode {
		return nil, fmt.Errorf("%s must be a mapping", key)
	}
	fields, err := describedMembers(value, key, answersKey)
	if err != nil {
		return nil, err
	}
	read := &answersFile{}
	if read.routesFile, err = optionalString(fields["routes_file"], key+".routes_file"); err != nil {
		return nil, err
	}
	if read.providers, read.providerKeys, err = readAnswerProviders(fields["providers"], key+".providers"); err != nil {
		return nil, err
	}
	if len(read.providers) > 0 && read.routesFile == "" {
		return nil, fmt.Errorf("%s.routes_file is required where %s.providers names a provider: the Oh My Pi model-routes file (models.yml) the deployment's agents read, whose names for its providers are the keys of %s.providers", key, key, key)
	}
	if read.prices, err = readAnswerPrices(fields["prices"], key+".prices", read.providers); err != nil {
		return nil, err
	}
	if read.webSearch, err = readAnswerWebSearch(fields["web_search"], key+".web_search", read.providers, read.prices); err != nil {
		return nil, err
	}
	if store := fields["conversation_store"]; store != nil {
		read.storeSet = true
		if read.dsnFile, read.user, err = readConversationStore(store, key+".conversation_store"); err != nil {
			return nil, err
		}
	}
	if read.bounds, err = readAnswerBounds(fields["bounds"], key+".bounds"); err != nil {
		return nil, err
	}
	return read, nil
}

func readAnswerProviders(value *yaml.Node, key string) (map[AnswerProvider]AnswerEndpoint, []providerKey, error) {
	if value == nil {
		return nil, nil, nil
	}
	if value.Kind != yaml.MappingNode {
		return nil, nil, fmt.Errorf("%s must be a mapping of provider, by the name %s gives it, to its base_url and key", key, routesFileKey)
	}
	providers := make(map[AnswerProvider]AnswerEndpoint, len(value.Content)/2)
	keys := make([]providerKey, 0, len(value.Content)/2)
	for i := 0; i+1 < len(value.Content); i += 2 {
		nameNode, entryNode := value.Content[i], value.Content[i+1]
		place := ""
		if !keyShape(nameNode.Value) {
			place = fmt.Sprintf("[%d]", i/2)
		}
		provider := providerKey{name: AnswerProvider(nameNode.Value), node: nameNode, field: memberField(key, nameNode.Value, place)}
		if earlier := slices.IndexFunc(keys, func(k providerKey) bool { return k.name == provider.name }); earlier >= 0 {
			if place != "" {
				return nil, nil, fmt.Errorf("%s names the provider %s names: a provider is written once", provider.field, keys[earlier].field)
			}
			return nil, nil, fmt.Errorf("%s names %s twice", key, provider.name)
		}
		keys = append(keys, provider)
		if entryNode.Tag == "!!null" {
			continue
		}
		endpoint, err := readAnswerEndpoint(entryNode, provider.field)
		if err != nil {
			return nil, nil, err
		}
		providers[provider.name] = endpoint
	}
	if len(keys) > 0 && len(providers) == 0 {
		return nil, nil, fmt.Errorf("%s names no provider with an endpoint: give a provider of %s its base_url and its key, or remove the key to leave the loop off", key, routesFileKey)
	}
	return providers, keys, nil
}

func readAnswerEndpoint(value *yaml.Node, key string) (AnswerEndpoint, error) {
	if value.Kind != yaml.MappingNode {
		return AnswerEndpoint{}, fmt.Errorf("%s must be a mapping", key)
	}
	fields, err := describedMembers(value, key, answersKey+".providers.<PROVIDER>")
	if err != nil {
		return AnswerEndpoint{}, err
	}
	raw, err := requiredString(fields["base_url"], key+".base_url", ": the provider's API endpoint, an http or https URL")
	if err != nil {
		return AnswerEndpoint{}, err
	}
	base, err := httpBase(raw, key+".base_url")
	if err != nil {
		return AnswerEndpoint{}, err
	}
	credential := AnswerCredential{key: key}
	if credential.File, err = optionalString(fields["api_key_file"], key+".api_key_file"); err != nil {
		return AnswerEndpoint{}, err
	}
	if credential.Command, err = optionalString(fields["api_key_command"], key+".api_key_command"); err != nil {
		return AnswerEndpoint{}, err
	}
	if (credential.File == "") == (credential.Command == "") {
		return AnswerEndpoint{}, fmt.Errorf("%s requires exactly one of api_key_file or api_key_command", key)
	}
	return AnswerEndpoint{BaseURL: base, Credential: credential}, nil
}

func readAnswerPrices(value *yaml.Node, key string, providers map[AnswerProvider]AnswerEndpoint) (map[string]AnswerPrice, error) {
	if value == nil {
		if len(providers) == 0 {
			return nil, nil
		}
		return nil, fmt.Errorf("%s is required: the USD price per million tokens of each model the loop may answer on, by the id its conversation names (<provider>/<model>)", key)
	}
	if value.Kind != yaml.MappingNode {
		return nil, fmt.Errorf("%s must be a mapping of model id (<provider>/<model>) to its prices", key)
	}
	if len(value.Content) == 0 {
		if len(providers) == 0 {
			return nil, nil
		}
		return nil, fmt.Errorf("%s must price at least one model", key)
	}
	prices := make(map[string]AnswerPrice, len(value.Content)/2)
	entries := make(map[string]string, len(value.Content)/2)
	for i := 0; i+1 < len(value.Content); i += 2 {
		idNode, priceNode := value.Content[i], value.Content[i+1]
		id := idNode.Value
		match := answerModelID.FindStringSubmatch(id)
		if idNode.Kind != yaml.ScalarNode || match == nil {
			return nil, fmt.Errorf("%s names %q, which is no model id: <provider>/<model>, its provider one %s.providers names", key, id, answersKey)
		}
		provider := match[1]
		place := ""
		if !keyShape(provider) {
			place = fmt.Sprintf("[%d]", i/2)
		}
		entry := memberField(key, id, place)
		if earlier, seen := entries[id]; seen {
			if place != "" {
				return nil, fmt.Errorf("%s names the model %s names: a model is priced once", entry, earlier)
			}
			return nil, fmt.Errorf("%s names %s twice", key, id)
		}
		entries[id] = entry
		if _, ok := providers[AnswerProvider(provider)]; !ok {
			if place != "" {
				return nil, fmt.Errorf("%s prices a model of a provider %s.providers does not name, so the loop never calls it; remove it or configure the provider", lineOf(entry, idNode), answersKey)
			}
			return nil, fmt.Errorf("%s prices a model of %s, which %s.providers does not name, so the loop never calls it; remove it or configure the provider", entry, provider, answersKey)
		}
		price, err := readAnswerPrice(priceNode, entry)
		if err != nil {
			return nil, err
		}
		prices[id] = price
	}
	return prices, nil
}

func readAnswerPrice(value *yaml.Node, key string) (AnswerPrice, error) {
	if value.Kind != yaml.MappingNode {
		return AnswerPrice{}, fmt.Errorf("%s must be a mapping of input, output, cache_write and cache_read", key)
	}
	fields, err := describedMembers(value, key, answersKey+".prices.<MODEL>")
	if err != nil {
		return AnswerPrice{}, err
	}
	var price AnswerPrice
	for _, field := range []struct {
		name   string
		target *float64
	}{
		{"input", &price.Input}, {"output", &price.Output},
		{"cache_write", &price.CacheWrite}, {"cache_read", &price.CacheRead},
	} {
		read, err := readNumber(fields[field.name], key+"."+field.name)
		if err != nil {
			return AnswerPrice{}, err
		}
		if read == nil {
			return AnswerPrice{}, fmt.Errorf("%s.%s is required: USD per million tokens, 0 when the provider charges nothing for it", key, field.name)
		}
		if *read < 0 {
			return AnswerPrice{}, fmt.Errorf("%s.%s must be a non-negative number", key, field.name)
		}
		*field.target = *read
	}
	return price, nil
}

func readAnswerWebSearch(value *yaml.Node, key string, providers map[AnswerProvider]AnswerEndpoint, prices map[string]AnswerPrice) (*AnswerWebSearch, error) {
	if value == nil {
		return nil, nil
	}
	if value.Kind != yaml.MappingNode {
		return nil, fmt.Errorf("%s must be a mapping of model and price_per_search", key)
	}
	fields, err := describedMembers(value, key, webSearchKey)
	if err != nil {
		return nil, err
	}
	model, err := requiredString(fields["model"], key+".model", ": the Anthropic model each search runs on, anthropic/<model> as "+answersKey+".prices names it")
	if err != nil {
		return nil, err
	}
	if match := answerModelID.FindStringSubmatch(model); match == nil || AnswerProvider(match[1]) != AnswerAnthropic {
		return nil, fmt.Errorf("%s.model is %q, which is no Anthropic model: every search runs on Anthropic's Messages API with its web search tool, so name an anthropic/<model>", key, model)
	}
	price, err := readNumber(fields["price_per_search"], key+".price_per_search")
	if err != nil {
		return nil, err
	}
	if price == nil {
		return nil, fmt.Errorf("%s.price_per_search is required: USD per search, a plain number and not per million tokens", key)
	}
	if *price < 0 {
		return nil, fmt.Errorf("%s.price_per_search must be a non-negative number", key)
	}
	if _, ok := providers[AnswerAnthropic]; ok {
		if _, priced := prices[model]; !priced {
			return nil, fmt.Errorf("%s.model %s has no price in %s.prices, which prices each search's tokens; price it there", key, model, answersKey)
		}
	}
	return &AnswerWebSearch{Model: model, PricePerSearch: *price}, nil
}

func readConversationStore(value *yaml.Node, key string) (dsnFile, user string, err error) {
	if value.Kind != yaml.MappingNode {
		return "", "", fmt.Errorf("%s must be a mapping", key)
	}
	fields, err := describedMembers(value, key, conversationStoreKey)
	if err != nil {
		return "", "", err
	}
	if dsnFile, err = optionalString(fields["dsn_file"], key+".dsn_file"); err != nil {
		return "", "", err
	}
	if user, err = optionalString(fields["user"], key+".user"); err != nil {
		return "", "", err
	}
	return dsnFile, user, nil
}

func readAnswerBounds(value *yaml.Node, key string) (AnswerBounds, error) {
	bounds := defaultAnswerBounds()
	if value == nil {
		return bounds, nil
	}
	if value.Kind != yaml.MappingNode {
		return AnswerBounds{}, fmt.Errorf("%s must be a mapping", key)
	}
	fields, err := describedMembers(value, key, answersKey+".bounds")
	if err != nil {
		return AnswerBounds{}, err
	}
	for _, bound := range []struct {
		name string
		max  int
		set  func(int)
	}{
		{"answer_seconds", maxTimerSeconds, func(n int) { bounds.Answer = time.Duration(n) * time.Second }},
		{"model_calls", 0, func(n int) { bounds.ModelCalls = n }},
		{"output_tokens", 0, func(n int) { bounds.OutputTokens = n }},
		{"gh_seconds", maxTimerSeconds, func(n int) { bounds.GHCall = time.Duration(n) * time.Second }},
		{"gh_output_chars", 0, func(n int) { bounds.GHOutputChars = n }},
		{"gh_calls", 0, func(n int) { bounds.GHCalls = n }},
		{"concurrent", 0, func(n int) { bounds.Concurrent = n }},
	} {
		read, err := readPositiveInteger(fields[bound.name], key+"."+bound.name, bound.max)
		if err != nil {
			return AnswerBounds{}, err
		}
		if read != nil {
			bound.set(*read)
		}
	}
	daily, err := readNumber(fields["daily_usd"], key+".daily_usd")
	if err != nil {
		return AnswerBounds{}, err
	}
	if daily != nil {
		if *daily <= 0 {
			return AnswerBounds{}, fmt.Errorf("%s.daily_usd must be a positive number", key)
		}
		bounds.DailyUSD = *daily
	}
	return bounds, nil
}

func readNumber(value *yaml.Node, key string) (*float64, error) {
	if value == nil || value.Tag == "!!null" {
		return nil, nil
	}
	var number float64
	if (value.Tag != "!!int" && value.Tag != "!!float") || value.Decode(&number) != nil || math.IsNaN(number) || math.IsInf(number, 0) {
		return nil, fmt.Errorf("%s must be a number", key)
	}
	return &number, nil
}

func resolveAnswers(file fileConfig, configDir string, cfg *Config) error {
	read := file.Answers
	if read == nil {
		return nil
	}
	routesFile := ""
	if read.routesFile != "" {
		absolute, err := absoluteUnderConfig(read.routesFile, configDir, routesFileKey)
		if err != nil {
			return err
		}
		routesFile = absolute
		if err := checkRoutesFile(routesFile, read.providerKeys); err != nil {
			return err
		}
	}
	store, off, err := conversationStoreOf(read, configDir, cfg.Runtime)
	if err != nil {
		return err
	}
	switch {
	case cfg.DispatchTokenBroker:
		off = answersOffUnderBroker(cfg.Project)
	case len(read.providers) == 0:
		if off != "" {
			off = answersOffWithNoProvider + answersOffAndNoStore
		} else {
			off = answersOffWithNoProvider
		}
	}
	if off != "" {
		cfg.Warnings = append(cfg.Warnings, off)
		return nil
	}
	answers := &Answers{
		RoutesFile:        routesFile,
		Providers:         make(map[AnswerProvider]AnswerEndpoint, len(read.providers)),
		Prices:            read.prices,
		ConversationStore: store,
		Bounds:            read.bounds,
		WebSearch:         read.webSearch,
	}
	for provider, endpoint := range read.providers {
		if endpoint.Credential.File != "" {
			absolute, err := absoluteUnderConfig(endpoint.Credential.File, configDir, endpoint.Credential.key+".api_key_file")
			if err != nil {
				return err
			}
			endpoint.Credential.File = absolute
		}
		answers.Providers[provider] = endpoint
	}
	cfg.Answers = answers
	return nil
}

func absoluteUnderConfig(path, configDir, key string) (string, error) {
	resolved := underConfig(path, configDir)
	if filepath.IsAbs(resolved) {
		return resolved, nil
	}
	absolute, err := filepath.Abs(resolved)
	if err != nil {
		return "", fmt.Errorf("%s could not be made an absolute path: %w", key, err)
	}
	return absolute, nil
}

func checkRoutesFile(path string, keys []providerKey) error {
	data, err := os.ReadFile(path)
	if err != nil {
		return unreadable(routesFileKey, err)
	}
	var document yaml.Node
	if err := yaml.Unmarshal(data, &document); err != nil {
		return fmt.Errorf("%s names a file that is no Oh My Pi model-routes file: %s", routesFileKey, yamlerr.Reason(err))
	}
	var providers *yaml.Node
	if len(document.Content) > 0 && document.Content[0].Kind == yaml.MappingNode {
		root := document.Content[0]
		for i := 0; i+1 < len(root.Content); i += 2 {
			if root.Content[i].Value == "providers" {
				providers = root.Content[i+1]
			}
		}
	}
	if providers == nil || providers.Kind != yaml.MappingNode {
		return fmt.Errorf("%s names a file with no top-level providers mapping, which is where an Oh My Pi model-routes file (models.yml) names each provider", routesFileKey)
	}
	named := make(map[AnswerProvider]bool, len(providers.Content)/2)
	for i := 0; i+1 < len(providers.Content); i += 2 {
		named[AnswerProvider(providers.Content[i].Value)] = true
	}
	for _, key := range keys {
		if named[key.name] {
			continue
		}
		at := key.field
		if !keyShape(string(key.name)) {
			at = lineOf(key.field, key.node)
		}
		return fmt.Errorf("%s is no provider %s names: a key of %s.providers is the name the routes file gives a provider (a key of its providers mapping), since the loop calls only a provider of the agents' routes; remove it, or name the provider as the routes file does", at, routesFileKey, answersKey)
	}
	return nil
}

func conversationStoreOf(read *answersFile, configDir string, rt Runtime) (store ConversationStore, off string, err error) {
	k := rt.Kubernetes
	if k == nil {
		if read.storeSet {
			if rt.Tmux.InDatabase() {
				return ConversationStore{}, "", fmt.Errorf("%s is not used under runtime tmux: the daemon reads every conversation from the database %s names; remove it", conversationStoreKey, tmuxSessionDSNFileKey)
			}
			return ConversationStore{}, "", fmt.Errorf("%s is not used under runtime tmux: every conversation is a file on the daemon's own host, which it reads where the pane wrote it; remove it", conversationStoreKey)
		}
		return ConversationStore{DSNFile: rt.Tmux.SessionDSN()}, "", nil
	}
	switch kind := k.SessionStore.Kind; kind {
	case ompsessions.StorePostgres:
		if read.user != "" {
			return ConversationStore{}, "", inertSessionKey(conversationStoreKey+".user", kind)
		}
		if read.dsnFile == "" {
			return ConversationStore{}, answersOff(conversationStoreKey+".dsn_file", kind,
				"the file holding the postgres:// URL of the database the conversations live in"), nil
		}
		dsnFile, err := absoluteUnderConfig(read.dsnFile, configDir, conversationStoreKey+".dsn_file")
		if err != nil {
			return ConversationStore{}, "", err
		}
		return ConversationStore{DSNFile: dsnFile}, "", nil
	case ompsessions.StoreCloudSQLIAM:
		if read.dsnFile != "" {
			return ConversationStore{}, "", inertSessionKey(conversationStoreKey+".dsn_file", kind)
		}
		if read.user == "" {
			return ConversationStore{}, answersOff(conversationStoreKey+".user", kind,
				"the IAM login the daemon signs in to "+sessionDatabaseKey+"'s instance as"), nil
		}
		database := k.SessionStore.Database
		database.User = read.user
		return ConversationStore{Database: database}, "", nil
	default:
		return ConversationStore{}, "", fmt.Errorf("%s cannot read conversations under %s %q", answersKey, sessionStoreKey, kind)
	}
}

func answersOff(key string, kind ompsessions.StoreKind, what string) string {
	return fmt.Sprintf("%s is set, but the answer loop is off: under %s %s, %s names the daemon's connection to the conversation store, and the file sets none, so a message to a stopped agent is refused and dropped as it is without %s; to turn the loop on, set %s to %s",
		answersKey, sessionStoreKey, kind, key, answersKey, key, what)
}

const answersOffWithNoProvider = answersKey + " is set, but the answer loop is off: " + answersKey +
	".providers names no model provider the loop may call, so a message to a stopped agent is refused and dropped as it is without " +
	answersKey + "; to turn the loop on, set " + routesFileKey + " to the Oh My Pi model-routes file the agents read, " +
	answersKey + ".providers to at least one of its providers with its base_url and its key, and " +
	answersKey + ".prices to the price of each model the loop may answer on"

const answersOffAndNoStore = ", and " + conversationStoreKey + " to the daemon's connection to the conversation store as well"

func answersOffUnderBroker(project string) string {
	return fmt.Sprintf("%s is set, but the answer loop is off: dispatch_token_broker is set, so the daemon's Dispatch credential acts only as legion-daemon:%s; Dispatch refuses a reply written in a stopped agent's name with it, and the loop's dispatch tool has no Dispatch token for an agent's session; a message to a stopped agent is handled as it is without %s",
		answersKey, project, answersKey)
}
