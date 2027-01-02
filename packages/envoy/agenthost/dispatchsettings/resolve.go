package dispatchsettings

import (
	"context"
	"errors"
	"net/http"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/sjawhar/envoy/agenthost/dispatchhttp"
	"github.com/sjawhar/envoy/agenthost/hookkit"
)

const (
	defaultServerURL  = "http://localhost:8766"
	defaultURLSetting = "Dispatch's default URL"
	tokenFileVar      = "DISPATCH_BROKER_TOKEN_FILE"
	dpopKeyFileVar    = "DISPATCH_BROKER_DPOP_KEY_FILE"
	brokerURLVar      = "AGENT_SECRETS_URL"
	identityVar       = "AGENT_SECRETS_MACHINE_IDENTITY"
	serviceNameSuffix = ".svc.cluster.local"
)

var besideTokenFiles = []string{
	"DISPATCH_TOKEN_BROKER",
	"DISPATCH_TOKEN_BROKER_READ",
	"DISPATCH_TOKEN_BROKER_AS_OF",
	"DISPATCH_TOKEN",
	"DISPATCH_TOKEN_FILE",
	brokerURLVar,
	identityVar,
}

func offWithError(text string) Settings { return Settings{Error: &text} }

func offWithNotice(text string) Settings { return Settings{Notice: &text} }

// Resolve is sessionDispatchSettings(file, env, options).
func Resolve(ctx context.Context, file ConfigFile, env Env, options Options) Result {
	if file.Path == "" {
		return Result{Dispatch: offWithError(file.Error)}
	}
	broker, failure := codexRoleBroker(env, options.Session)
	if failure != "" {
		return Result{Dispatch: offWithError(failure)}
	}
	env = env.with(broker.Overrides)
	config := readEnvoyConfig(file.Path, env, options.Cwd)
	session := options.Session
	if broker.Thread != "" {
		session = broker.Thread
	}
	dispatch := dispatchSettings(ctx, env, config, options, session)
	if dispatch.Enabled && broker.Thread != "" {
		dispatch.Credential = codexBound{credential: dispatch.Credential, thread: broker.Thread}
	}
	if config.Failed {
		return Result{Dispatch: dispatch}
	}
	return Result{Dispatch: dispatch, Warnings: config.Warnings, Missing: config.Missing}
}

// ResolveURL is sessionDispatchUrl(file, env, options): the Dispatch URL, with no credential built and
// no command run.
func ResolveURL(ctx context.Context, file ConfigFile, env Env, options Options) (string, bool) {
	if file.Path == "" {
		return "", false
	}
	broker, failure := codexRoleBroker(env, options.Session)
	if failure != "" {
		return "", false
	}
	env = env.with(broker.Overrides)
	config := readEnvoyConfig(file.Path, env, options.Cwd)
	target, off := dispatchTarget(env, config, false, options.Held)
	if off != nil {
		return "", false
	}
	return target.url, true
}

type tokenSource struct {
	kind        string
	token       string
	file        fileBearerSource
	read        *readTrade
	tokenFile   string
	keyFile     string
	proofOrigin string
}

type fileBearerSource struct {
	token    string
	field    string
	path     string
	server   string
	checkout bool
}

type dispatchTargetResult struct {
	url        string
	urlSetting string
	source     tokenSource
}

type readTrade struct {
	asOf string
}

func (o Options) messageFor(err error) string {
	if o.Held != nil {
		return o.Held.MessageFor(err)
	}
	return hookkit.MessageFor(err)
}

func dispatchSettings(ctx context.Context, env Env, config envoyConfig, options Options, session string) Settings {
	target, off := dispatchTarget(env, config, options.TokenFiles, options.Held)
	if off != nil {
		return *off
	}
	var credential dispatchhttp.Credential
	switch target.source.kind {
	case "broker":
		made, err := brokerCredential(env, session, target.source.read, options.Held, options.Stderr)
		if err != nil {
			return offWithError(options.messageFor(err))
		}
		credential = made
	case "files":
		credential = &fileTokenCredential{tokenFile: target.source.tokenFile, keyFile: target.source.keyFile, url: target.url, proofOrigin: target.source.proofOrigin, held: options.Held}
	default:
		token := target.source.token
		if target.source.kind == "file" {
			value, err := fileBearer(target.source.file, target.url, "DISPATCH", env, options.Commands, options.KeepCommands)
			if err != nil {
				return offWithError(options.messageFor(err))
			}
			token = value
		}
		if options.Held != nil {
			options.Held.Hold(token)
		}
		credential = dispatchhttp.Bearer{Token: token}
	}
	publicURL, publicOff := publicURLSetting(env)
	if publicOff != nil {
		return *publicOff
	}
	settings := Settings{Enabled: true, URL: target.url, Credential: credential}
	base, setting := target.url, target.urlSetting
	if publicURL != nil {
		trimmed := hookkit.WithoutTrailingSlashes(*publicURL)
		settings.PublicURL = &trimmed
		base, setting = trimmed, "DISPATCH_PUBLIC_URL"
	}
	if !hookkit.IsCleanURL(base) {
		notice := setting + " is not a plain http(s) URL (it carries user info, a query, a fragment, '%' or '\\'), so the links Dispatch commands print are dispatch:// references; set DISPATCH_PUBLIC_URL to a plain https URL for dashboard links"
		settings.LinkNotice = &notice
	}
	if target.source.kind == "broker" {
		settings.Broker = &Broker{DeviceLogin: brokerTradesDeviceLogin(env)}
	}
	return settings
}

func publicURLSetting(env Env) (*string, *Settings) {
	written, set := env.nonEmpty("DISPATCH_PUBLIC_URL")
	if !set {
		return nil, nil
	}
	parsed, ok := hookkit.HTTPURL(written)
	if !ok || parsed.Port() == "0" {
		off := offWithError("DISPATCH_PUBLIC_URL must be an http or https URL")
		return nil, &off
	}
	return &written, nil
}

func tokenFilesSet(env Env) (string, bool) {
	var set []string
	if _, ok := env.nonEmpty(tokenFileVar); ok {
		set = append(set, tokenFileVar)
	}
	if _, ok := env.nonEmpty(dpopKeyFileVar); ok {
		set = append(set, dpopKeyFileVar)
	}
	switch len(set) {
	case 0:
		return "", false
	case 1:
		return set[0] + " is set", true
	default:
		return strings.Join(set, " and ") + " are set", true
	}
}

func tokenFilesTarget(env Env, config envoyConfig, taken bool) (*dispatchTargetResult, *Settings, bool) {
	set, ok := tokenFilesSet(env)
	if !ok {
		return nil, nil, false
	}
	fail := func(off Settings) (*dispatchTargetResult, *Settings, bool) { return nil, &off, true }
	if !taken {
		return fail(offWithError(set + ", and only the dispatch command reads the token files: Dispatch is off here rather than written with another credential beside them"))
	}
	tokenFile, hasTokenFile := env.nonEmpty(tokenFileVar)
	keyFile, hasKeyFile := env.nonEmpty(dpopKeyFileVar)
	explicitURL, hasURL := env.nonEmpty("DISPATCH_URL")
	var problems []string
	if !hasTokenFile {
		problems = append(problems, tokenFileVar+" is not set")
	}
	if !hasKeyFile {
		problems = append(problems, dpopKeyFileVar+" is not set")
	}
	if !hasURL {
		problems = append(problems, "DISPATCH_URL is not set")
	}
	for _, name := range besideTokenFiles {
		if _, ok := env.nonEmpty(name); ok {
			problems = append(problems, name+" is set")
		}
	}
	if config.Dispatch.Token != nil {
		problems = append(problems, "dispatch.token is set in "+config.Path)
	}
	if checkout := config.Checkout; checkout != nil {
		if !checkout.Invalid && checkout.Dispatch.Token != nil {
			problems = append(problems, "dispatch.token is set in "+checkout.Path)
		}
		if checkout.Invalid {
			problems = append(problems, checkout.Error+", so whether it sets dispatch.token cannot be told")
		}
	}
	if len(problems) > 0 {
		return fail(offWithError(tokenFileVar + " and " + dpopKeyFileVar + " go together, with DISPATCH_URL, as the dispatch command's only Dispatch credential: " + strings.Join(problems, "; ")))
	}
	if config.Dispatch.Enabled != nil && !*config.Dispatch.Enabled {
		return fail(offWithNotice(config.Path + " sets dispatch.enabled to false: Dispatch is off"))
	}
	parsed, ok := hookkit.HTTPURL(explicitURL)
	if !ok {
		return fail(offWithError("DISPATCH_URL must be an http or https URL"))
	}
	publicURL, publicOff := publicURLSetting(env)
	if publicOff != nil {
		return nil, publicOff, true
	}
	proofOrigin := ""
	if publicURL != nil {
		public, _ := hookkit.HTTPURL(*publicURL)
		if parsed.Origin() != public.Origin() {
			if !strings.HasSuffix(parsed.Hostname(), serviceNameSuffix) {
				return fail(offWithError("DISPATCH_URL is neither on DISPATCH_PUBLIC_URL's origin nor at a Kubernetes Service name (a host that ends in " + serviceNameSuffix + "), and beside the token files it must be one of the two: each proof the token files sign names DISPATCH_PUBLIC_URL's origin, and the dispatch command sends such a proof to that origin or to a Service name alone, never to another server"))
			}
			proofOrigin = public.Origin()
		}
	}
	return &dispatchTargetResult{
		url:        hookkit.WithoutTrailingSlashes(explicitURL),
		urlSetting: "DISPATCH_URL",
		source:     tokenSource{kind: "files", tokenFile: tokenFile, keyFile: keyFile, proofOrigin: proofOrigin},
	}, nil, true
}

func brokerRouteForced(env Env) (bool, *Settings) {
	switch env.trimmed("DISPATCH_TOKEN_BROKER") {
	case "":
		return false, nil
	case "1":
		return true, nil
	}
	off := offWithError("DISPATCH_TOKEN_BROKER takes 1: set it to 1 where this session's Dispatch credential is traded at the secrets broker (the person signed in on this machine, else the machine's own identity), and leave it unset where a bearer is read as usual")
	return false, &off
}

var cutForm = regexp.MustCompile(`^(\d{4})-(\d{2})-(\d{2})T(\d{2}):(\d{2}):(\d{2})(?:\.(\d{1,6}))?(?:Z|([+-])(\d{2}):(\d{2}))$`)

func isCut(text string) bool {
	parts := cutForm.FindStringSubmatch(text)
	if parts == nil {
		return false
	}
	number := func(part string) int {
		n, _ := strconv.Atoi(part)
		return n
	}
	year, month, day := number(parts[1]), number(parts[2]), number(parts[3])
	hour, minute, second := number(parts[4]), number(parts[5]), number(parts[6])
	zoneHour, zoneMinute := number(parts[9]), number(parts[10])
	daysInMonth := time.Date(year, time.Month(month)+1, 0, 0, 0, 0, 0, time.UTC).Day()
	if month < 1 || month > 12 || day < 1 || day > daysInMonth || hour > 23 || minute > 59 || second > 59 || zoneHour > 23 || zoneMinute > 59 {
		return false
	}
	offset := zoneHour*60 + zoneMinute
	if parts[8] == "-" {
		offset = -offset
	}
	instant := time.Date(year, time.Month(month), day, hour, minute-offset, second, 0, time.UTC)
	zero := time.Date(1, 1, 1, 0, 0, 0, 0, time.UTC)
	return number(parts[7]) != 0 || !instant.Equal(zero)
}

func readTradeSetting(env Env) (*readTrade, *Settings) {
	read := env.trimmed("DISPATCH_TOKEN_BROKER_READ")
	cut := env.trimmed("DISPATCH_TOKEN_BROKER_AS_OF")
	fail := func(text string) (*readTrade, *Settings) {
		off := offWithError(text)
		return nil, &off
	}
	if read != "" && read != "1" {
		return fail("DISPATCH_TOKEN_BROKER_READ takes 1: set it to 1 where this session's Dispatch credential is a broker token that only reads, and leave it unset where it writes")
	}
	if read == "" {
		if cut == "" {
			return nil, nil
		}
		return fail("DISPATCH_TOKEN_BROKER_AS_OF names the cut a read-only token reads at, and goes only beside DISPATCH_TOKEN_BROKER_READ=1: set DISPATCH_TOKEN_BROKER_READ to 1 beside it, or unset DISPATCH_TOKEN_BROKER_AS_OF")
	}
	if cut == "" {
		return &readTrade{}, nil
	}
	if !isCut(cut) {
		return fail("DISPATCH_TOKEN_BROKER_AS_OF is not an RFC 3339 time with at most six fractional digits and Z or a numeric offset, such as 1999-12-31T23:59:59Z")
	}
	return &readTrade{asOf: cut}, nil
}

func lostDispatchURLNotice(env Env, config envoyConfig) (string, bool) {
	if _, ok := env.nonEmpty("DISPATCH_TOKEN_FILE"); !ok {
		return "", false
	}
	parts := []string{"DISPATCH_TOKEN_FILE is set and DISPATCH_URL is not, so Dispatch is off: this shell lost the DISPATCH_URL it started with. Export DISPATCH_URL again, set to the Dispatch server that token is for"}
	if config.Missing != nil && config.Missing.Link != nil {
		parts = append(parts, config.Path+" is a link to "+*config.Missing.Link+", which does not exist")
	}
	if config.Missing != nil && config.Missing.OldUserFileNotice != nil {
		parts = append(parts, *config.Missing.OldUserFileNotice)
	}
	return strings.Join(parts, "; "), true
}

func missingConfigNotice(filePath string, missing *Missing, off string) string {
	link := ""
	if missing.Link != nil {
		link = " (a link to " + *missing.Link + ", which does not exist)"
	}
	old := ""
	if missing.OldUserFileNotice != nil {
		old = "; " + *missing.OldUserFileNotice
	}
	return "no envoy.json at " + filePath + link + ": " + off + old
}

func dispatchTarget(env Env, config envoyConfig, tokenFiles bool, held *hookkit.Held) (*dispatchTargetResult, *Settings) {
	options := Options{Held: held}
	if config.Failed {
		off := offWithError(config.Error)
		return nil, &off
	}
	if target, off, decided := tokenFilesTarget(env, config, tokenFiles); decided {
		return target, off
	}
	brokerOnly, off := brokerRouteForced(env)
	if off != nil {
		return nil, off
	}
	read, off := readTradeSetting(env)
	if off != nil {
		return nil, off
	}
	forced := brokerOnly || read != nil || usesTokenFile(env)
	explicitURL, hasURL := env.nonEmpty("DISPATCH_URL")
	var checkout *checkoutConfig
	if !hasURL && config.Checkout != nil {
		if config.Checkout.Invalid {
			off := offWithError(config.Checkout.Error)
			return nil, &off
		}
		checkout = config.Checkout
	}
	own := config.Dispatch
	if own.Enabled != nil && !*own.Enabled {
		off := offWithNotice(config.Path + " sets dispatch.enabled to false: Dispatch is off")
		return nil, &off
	}
	if checkout != nil && checkout.Dispatch.Enabled != nil && !*checkout.Dispatch.Enabled {
		off := offWithNotice(checkout.Path + " sets dispatch.enabled to false: Dispatch is off")
		return nil, &off
	}
	var checkoutServer *string
	if checkout != nil {
		checkoutServer = checkout.Dispatch.ServerURL
	}
	addressed := hasURL || checkoutServer != nil || own.ServerURL != nil || (own.Enabled != nil && *own.Enabled)
	if !addressed {
		if lost, ok := lostDispatchURLNotice(env, config); ok {
			off := offWithNotice(lost)
			return nil, &off
		}
		var off Settings
		if config.Missing == nil {
			off = offWithNotice(config.Path + " names no Dispatch server, and DISPATCH_URL is not set: Dispatch is off")
		} else {
			off = offWithNotice(missingConfigNotice(config.Path, config.Missing, "Dispatch is off"))
		}
		return nil, &off
	}
	if hasURL {
		if _, ok := hookkit.HTTPURL(explicitURL); !ok {
			off := offWithError("DISPATCH_URL must be an http or https URL")
			return nil, &off
		}
	}
	source := tokenSource{kind: "none"}
	if !forced {
		var err error
		if checkout != nil && checkoutServer != nil {
			source, err = checkoutPair(checkout, *checkoutServer)
		} else {
			source, err = bearerSource(env, "DISPATCH", held, func() (*fileBearerSource, error) { return writtenToken(config, checkout) })
		}
		if err != nil {
			off := offWithError(options.messageFor(err))
			return nil, &off
		}
	}
	if source.kind == "none" {
		traded, gap, err := brokerRouteConfigured(env, held)
		if err != nil {
			off := offWithError(options.messageFor(err))
			return nil, &off
		}
		if traded {
			url, urlSetting := defaultServerURL, defaultURLSetting
			switch {
			case hasURL:
				url, urlSetting = explicitURL, "DISPATCH_URL"
			case own.ServerURL != nil:
				url, urlSetting = *own.ServerURL, "dispatch.serverUrl in "+config.Path
			}
			return &dispatchTargetResult{url: hookkit.WithoutTrailingSlashes(url), urlSetting: urlSetting, source: tokenSource{kind: "broker", read: read}}, nil
		}
		if forced {
			name := "DISPATCH_TOKEN_BROKER"
			if read != nil {
				name = "DISPATCH_TOKEN_BROKER_READ"
			}
			off := offWithError(name + " is set, so this session's Dispatch credential is traded at the secrets broker (the person signed in on this machine, else the machine's own identity), and " + gap + ": Dispatch is off rather than written with whatever bearer this box holds")
			return nil, &off
		}
		if !hasURL {
			off := offWithError(config.Path + ": dispatch is enabled and no token is: set dispatch.token, or DISPATCH_TOKEN or DISPATCH_TOKEN_FILE")
			return nil, &off
		}
		off := offWithError("DISPATCH_URL is set and no token is: set DISPATCH_TOKEN or DISPATCH_TOKEN_FILE, or dispatch.token in " + config.Path)
		return nil, &off
	}
	url, urlSetting := defaultServerURL, defaultURLSetting
	switch {
	case hasURL:
		url, urlSetting = explicitURL, "DISPATCH_URL"
	case source.kind == "file":
		url, urlSetting = source.file.server, "dispatch.serverUrl in "+source.file.path
	case own.ServerURL != nil:
		url, urlSetting = *own.ServerURL, "dispatch.serverUrl in "+config.Path
	}
	return &dispatchTargetResult{url: hookkit.WithoutTrailingSlashes(url), urlSetting: urlSetting, source: source}, nil
}

func checkoutPair(checkout *checkoutConfig, serverURL string) (tokenSource, error) {
	if checkout.Dispatch.Token == nil {
		return tokenSource{}, errors.New(checkout.Path + ": dispatch.serverUrl requires dispatch.token in the same file")
	}
	return tokenSource{kind: "file", file: fileBearerSource{token: *checkout.Dispatch.Token, field: "dispatch.token", path: checkout.Path, server: serverURL, checkout: true}}, nil
}

func writtenToken(config envoyConfig, checkout *checkoutConfig) (*fileBearerSource, error) {
	if checkout != nil && checkout.Dispatch.Token != nil {
		return nil, errors.New(checkout.Path + ": dispatch.token requires dispatch.serverUrl in the same file")
	}
	if config.Dispatch.Token == nil {
		return nil, nil
	}
	server := defaultServerURL
	if config.Dispatch.ServerURL != nil {
		server = *config.Dispatch.ServerURL
	}
	return &fileBearerSource{token: *config.Dispatch.Token, field: "dispatch.token", path: config.Path, server: server}, nil
}

func bearerSource(env Env, section string, held *hookkit.Held, written func() (*fileBearerSource, error)) (tokenSource, error) {
	if pointer, ok := env.nonEmpty(section + "_TOKEN_FILE"); ok {
		token, err := readSecretFile(section+"_TOKEN_FILE", pointer)
		if err != nil {
			return tokenSource{}, err
		}
		if held != nil {
			held.Hold(token)
		}
		return tokenSource{kind: "variable", token: token}, nil
	}
	if plain, ok := env.nonEmpty(section + "_TOKEN"); ok {
		if !hookkit.Sendable(plain) {
			return tokenSource{}, errors.New(section + "_TOKEN holds whitespace or a control character")
		}
		return tokenSource{kind: "variable", token: plain}, nil
	}
	bearer, err := written()
	if err != nil {
		return tokenSource{}, err
	}
	if bearer == nil {
		return tokenSource{kind: "none"}, nil
	}
	return tokenSource{kind: "file", file: *bearer}, nil
}

func originText(value string) string {
	if parsed, ok := hookkit.HTTPURL(value); ok {
		return parsed.Origin()
	}
	return "undefined"
}

func fileBearer(bearer fileBearerSource, url, section string, env Env, commands func() CommandMode, kept bool) (string, error) {
	named, paired := originText(url), originText(bearer.server)
	if named != paired {
		return "", errors.New(section + "_URL names " + named + ", but " + bearer.path + "'s " + bearer.field + " is for " + paired + "; set " + section + "_TOKEN or " + section + "_TOKEN_FILE for it")
	}
	if bearer.checkout && strings.HasPrefix(bearer.token, "!") {
		return "", errors.New(bearer.path + ": " + bearer.field + " is a command, which a checkout's envoy.json cannot run")
	}
	if bearer.token == "" {
		return "", errors.New(bearer.field + " in " + bearer.path + " must be a non-empty bearer token")
	}
	return fileValue(bearer.token, bearer.field, bearer.path, env, commands, kept)
}

type codexBound struct {
	credential dispatchhttp.Credential
	thread     string
}

func (c codexBound) Headers(ctx context.Context, method, url, session string) (http.Header, error) {
	if named := hookkit.TrimJS(session); named != "" && named != c.thread {
		return nil, errors.New("the broker credential cannot act for a different Codex thread")
	}
	return c.credential.Headers(ctx, method, url, c.thread)
}

func (c codexBound) Secret() string {
	if secret, ok := c.credential.(dispatchhttp.SecretCredential); ok {
		return secret.Secret()
	}
	return ""
}

func (c codexBound) Stale() {
	if stale, ok := c.credential.(dispatchhttp.StaleCredential); ok {
		stale.Stale()
	}
}
