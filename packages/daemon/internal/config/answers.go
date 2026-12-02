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

// answersKey is the `answers` block; routesFileKey the agents' model routes it reads,
// conversationStoreKey its connection to the conversation store, and webSearchKey its web_search
// tool.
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

// answerModelID is a model as a conversation names it, `<provider>/<model>`, the key of
// `answers.prices`: the provider is the name before the first "/", which readAnswerPrices holds to
// one `answers.providers` names, and the model the rest, neither empty and neither holding white
// space.
var answerModelID = regexp.MustCompile(`^([^/\s]+)/\S+$`)

// Answers is the settled `answers` block: what the daemon's model loop needs to answer a question
// to an agent that is not running, from that agent's own conversation. Config.Answers is nil when
// the file sets none, or sets one that names no model provider (answersOffWithNoProvider) or no
// connection to the conversation store its runtime.kubernetes.session_store reads through
// (answersOff), or sets one beside `dispatch_token_broker: true` (answersOffUnderBroker), and the
// loop is then off.
type Answers struct {
	// RoutesFile is `answers.routes_file`, the Oh My Pi model-routes file (models.yml) the
	// deployment's agents read, an absolute path: an absolute one kept as written, and a relative
	// one resolved against the file's directory, and against the working directory too where the
	// file was named by a relative path. The loader read it for the names of its providers, which
	// Providers is keyed by. The answer engine reads it to build its own model routes.
	RoutesFile string
	// RunnerSocket is the absolute path of the sidecar socket the daemon relays Oh My Pi to.
	// With no path, the daemon runs Oh My Pi on its host, or disables the loop in a Kubernetes pod.
	RunnerSocket string
	// Providers are the model providers the loop may call, each by the name RoutesFile gives it,
	// with its endpoint and its key. A provider of RoutesFile that is not here is not called.
	Providers map[AnswerProvider]AnswerEndpoint
	// Prices are USD per million tokens, by model as the conversation names it
	// (`anthropic/claude-opus-5-5`); a model with no price is never answered on.
	Prices map[string]AnswerPrice
	// ConversationStore is the daemon's own connection to the database the conversations live in.
	ConversationStore ConversationStore
	// Bounds are the loop's limits, each the file's or its default.
	Bounds AnswerBounds
	// WebSearch is `answers.web_search` as the file wrote it, nil where it sets none. The loop
	// offers its web_search tool only where WebSearchOff is "".
	WebSearch *AnswerWebSearch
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
// on.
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
	// key is the provider's place in the file (`answers.providers.anthropic`, or
	// `answers.providers[2]` for a name of no key's shape, readAnswerProviders), which every
	// refusal names.
	key string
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
// DSNFile holds that database's postgres:// URL. The loader does not read the file.
// It keeps an absolute path as written. It resolves a relative path against the config file's
// directory, and against the working directory too if the config file path was relative
// (absoluteUnderConfig). Daemon boot reads the URL for backfill.
// Under postgres, the answer loop reads the DSN file again at each session lookup
// (answerloop's sessionStore). Each answer's Oh My Pi reads it to resume the session.
// Under runtime.tmux.session_store postgres, DSNFile is runtime.tmux.session_dsn_file, resolved the
// same way (resolveTmux) and shared by the panes and the answer engine.
// Under cloudsql-iam, Database is the instance and database runtime.kubernetes.session_database
// names with the IAM login the daemon signs in as. The answer loop uses the Cloud SQL proxy's
// client URL (ompsessions.Endpoint.ClientURL) to look up sessions. Each answer's Oh My Pi reads
// the DSN file the daemon writes beside the proxy socket.
// Both fields are empty under runtime tmux's files store, whose conversations are files on the
// daemon's own host.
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

// defaultAnswerBounds are the bounds a file that sets none runs on.
func defaultAnswerBounds() AnswerBounds {
	return AnswerBounds{
		Answer: 180 * time.Second, ModelCalls: 8, OutputTokens: 4000, GHCall: 30 * time.Second,
		GHOutputChars: 60000, GHCalls: 20, Concurrent: 4, DailyUSD: 50,
	}
}

// answersFile is `answers` as the file wrote it: everything but what needs the runtime (which
// conversation_store key applies) and the file's directory (where api_key_file and routes_file
// are, and so which providers the routes file names). providers is empty for a block that names
// no provider, which leaves the loop off (resolveAnswers); providerKeys are every key of
// `answers.providers` in the file's order, one written with no value among them, each of which
// the routes file must name.
type answersFile struct {
	routesFile string
	// runnerSocket is the optional absolute path read by readAnswers without opening the socket.
	runnerSocket string
	providers    map[AnswerProvider]AnswerEndpoint
	providerKeys []providerKey
	prices       map[string]AnswerPrice
	bounds       AnswerBounds
	webSearch    *AnswerWebSearch
	// storeSet is whether the file sets conversation_store at all; dsnFile and user are its keys,
	// "" when unset.
	storeSet      bool
	dsnFile, user string
}

// providerKey is one key of `answers.providers` as the file wrote it: the provider's name, the
// node the name is written at, and field, the path every refusal of the provider names it by
// (memberField): `answers.providers.<name>`, or `answers.providers[n]` where the name has no key's
// shape (keyShape), since a refusal names such a word by its place and never as written.
type providerKey struct {
	name  AnswerProvider
	node  *yaml.Node
	field string
}

// readAnswers reads `answers`; nil for an unset or null block, which leaves the loop off.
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
	if read.runnerSocket, err = optionalString(fields["runner_socket"], key+".runner_socket"); err != nil {
		return nil, err
	}
	if read.runnerSocket != "" && !filepath.IsAbs(read.runnerSocket) {
		return nil, fmt.Errorf("%s.runner_socket must be an absolute path", key)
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

// readAnswerProviders reads `answers.providers`: each key the name `answers.routes_file` gives a
// provider, whatever API the provider uses, and each value its endpoint (readAnswerEndpoint).
// Whether the routes file names each key is resolveAnswers' to check, since the file is found
// against the directory of legion.yaml, so every key is kept for it (providerKey), one written
// with no value among them, which names no provider here, as an unset key. A name of no key's
// shape (keyShape) is named in every refusal by its place, `answers.providers[n]` (memberField),
// never as written: it can be a token pasted where the name goes. An absent or null key and an
// empty mapping name none, which answers no provider and leaves the loop off (resolveAnswers); a
// mapping that names a provider and gives none of them an endpoint is refused.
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

// readAnswerEndpoint reads one provider: its base_url, and exactly one of api_key_file and
// api_key_command, the GitHub App's private_key_command pattern.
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

// readAnswerPrices reads `answers.prices`: at least one model, each a model of a provider
// `answers.providers` names, priced in full. A block that names no provider has nothing to price,
// so the key may then be absent, null or empty; a model it does price is refused, its provider
// being one the block does not name. A model whose provider has no key's shape (keyShape) is named
// by its place, `answers.prices[n]` (memberField), in every refusal after its id parses, as such a
// provider is under `answers.providers`, since its id holds the provider as written.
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

// readAnswerPrice reads one model's prices, every one of the four required: a price left out
// would be a cost the daily limit never counts.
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

// readAnswerWebSearch reads `answers.web_search`, nil for an unset or null block: model, an
// Anthropic model id (`anthropic/<model>`), since every search is Anthropic's web search tool on
// its Messages API, and price_per_search, a non-negative number of USD per search, both required.
// Where providers names anthropic, model must be one prices prices, since a search call's tokens
// are priced there. Where it names none, the block is held to its shape all the same and the loop
// offers no tool (Answers.WebSearchOff): prices can then price no Anthropic model, so that one
// rule waits for the provider.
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

// readConversationStore reads `answers.conversation_store`'s two keys; which one the runtime's
// store needs is resolveAnswers' to say.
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

// readAnswerBounds reads `answers.bounds` over the defaults: each count a positive integer, each
// duration a positive number of seconds within the timer bound, daily_usd a positive number.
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

// readNumber reads a finite number, an integer or a decimal; nil for an unset key.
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

// resolveAnswers settles `answers` once the runtime is: routes_file, each api_key_file and
// conversation_store.dsn_file kept as absolute paths (absoluteUnderConfig), an absolute one as
// written and a relative one resolved against the file's directory, and against the working
// directory too where the file was named by a relative path (a refusal naming the key where the
// working directory cannot be read), the routes file read and every key of `answers.providers`
// held to a provider it names (checkRoutesFile), and the conversation store the runtime's own
// store needs (conversationStoreOf). A block that names no model provider, or no such store, or
// that the file sets beside `dispatch_token_broker: true`, leaves cfg.Answers nil, the loop off as
// with no block, and adds one line to cfg.Warnings saying why: the broker line whatever else is
// missing, since under the broker nothing the block names turns the loop on; else the provider
// line when both are missing, since without a provider no store would turn the loop on. Every
// other key of the block was already read and held to its rules, and a routes file that is set is
// read and a conversation_store key the runtime does not use is refused before any line, so a
// malformed block is refused, never turned off.
//
// It reads cfg.DispatchTokenBroker, so the order of resolve matters: resolve settles that field
// (resolveDispatchTokenBroker) before it settles `answers`.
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
		// With no connection to the conversation store either, the line names both things to
		// set, so an operator who follows it meets no second line at the next boot.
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
		RunnerSocket:      read.runnerSocket,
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

// absoluteUnderConfig is the path an `answers` path key, runtime.tmux.session_dsn_file or an entry
// of runtime.tmux.pi_config_files names, as the load keeps it: an absolute path exactly as written,
// never cleaned, since `<dir>/link/../models.yml`, where link is a symbolic link, names the file
// the kernel finds through the link's target, and its cleaned form `<dir>/models.yml` another
// file; a relative one resolved against configDir (underConfig), and against the working directory
// too where configDir is relative, the file having been named by a relative path. key is the key a
// refusal names, where the working directory cannot be read.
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

// checkRoutesFile reads the routes file at path, `answers.routes_file` resolved, and holds each of
// keys, every key of `answers.providers`, to the name of a provider the file names: a key of its
// top-level `providers` mapping, as Oh My Pi's models.yml writes it
// (deploy/kubernetes/operator-route/models.yml), whatever API the provider uses. A file that could
// not be read is refused naming the key and why alone (unreadable), and one that does not parse,
// or holds no such mapping, naming the key and what is wrong: never the path, where a token can
// stand pasted in place of one, nor the file's text, since an Oh My Pi provider can carry its key
// in it (`apiKey`). A key the file does not name is refused by its field, and by its field and line
// where its name has no key's shape (providerKey), never as written.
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

// conversationStoreOf is the connection the daemon reads conversations through, given where the
// runtime keeps them: a postgres:// URL's file under session_store postgres, kept as an absolute
// path (absoluteUnderConfig), and under runtime tmux's,
// runtime.tmux.session_dsn_file, kept so by resolveTmux; its own IAM login on session_database's
// instance under cloudsql-iam; none under runtime tmux's files store, whose conversations are files
// on the daemon's own host. Each store refuses the key it does not use, as runtime.kubernetes'
// session keys do; under runtime tmux the block names nothing. A database store whose own key is
// unset answers off, the warning that the loop is off (answersOff), in place of a store: a
// deployment that names no connection runs as one without `answers`.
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
		// No file reaches this: readSessionStore admits only the two database stores.
		return ConversationStore{}, "", fmt.Errorf("%s cannot read conversations under %s %q", answersKey, sessionStoreKey, kind)
	}
}

// answersOff is the warning for a file that sets `answers` and leaves key unset, the one
// connection to the conversation store its session store kind reads through. It says the loop is
// off, that a message to a stopped agent is refused and dropped as with no block, and that setting
// key to what, the value it names, turns the loop on. It is a warning and not a refusal so that a
// deployment that sets `answers` before it has that connection still boots as it does without the
// block.
func answersOff(key string, kind ompsessions.StoreKind, what string) string {
	return fmt.Sprintf("%s is set, but the answer loop is off: under %s %s, %s names the daemon's connection to the conversation store, and the file sets none, so a message to a stopped agent is refused and dropped as it is without %s; to turn the loop on, set %s to %s",
		answersKey, sessionStoreKey, kind, key, answersKey, key, what)
}

// answersOffWithNoProvider is the warning for a file that sets `answers` and names no model
// provider, its `providers` absent, null or empty: the loop is off, a message to a stopped agent is
// refused and dropped as with no block, and what turns the loop on. A warning, not a refusal, for
// the reason answersOff gives: such a deployment boots as it does without the block.
const answersOffWithNoProvider = answersKey + " is set, but the answer loop is off: " + answersKey +
	".providers names no model provider the loop may call, so a message to a stopped agent is refused and dropped as it is without " +
	answersKey + "; to turn the loop on, set " + routesFileKey + " to the Oh My Pi model-routes file the agents read, " +
	answersKey + ".providers to at least one of its providers with its base_url and its key, and " +
	answersKey + ".prices to the price of each model the loop may answer on"

// answersOffAndNoStore ends answersOffWithNoProvider for a Kubernetes file that names no
// connection to the conversation store either.
const answersOffAndNoStore = ", and " + conversationStoreKey + " to the daemon's connection to the conversation store as well"

// answersOffUnderBroker is the warning for a file that sets `answers` beside
// `dispatch_token_broker: true`. The broker's token proves only the daemon's own session,
// legion-daemon:<project> (internal/dispatch's DaemonSession), so Dispatch refuses with it every
// reply the loop writes there in a stopped agent's name; and the loop's dispatch tool has no
// Dispatch token for an agent's session, since the broker leaves dispatch_token_file unset. No key
// of the block turns the loop on then, so the line names none. A warning, not a refusal, for the
// reason answersOff gives: such a deployment boots as it does without the block.
func answersOffUnderBroker(project string) string {
	return fmt.Sprintf("%s is set, but the answer loop is off: dispatch_token_broker is set, so the daemon's Dispatch credential acts only as legion-daemon:%s; Dispatch refuses a reply written in a stopped agent's name with it, and the loop's dispatch tool has no Dispatch token for an agent's session; a message to a stopped agent is handled as it is without %s",
		answersKey, project, answersKey)
}
