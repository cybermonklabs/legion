package dispatchsettings

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"regexp"
	"sort"
	"strings"
	"sync"

	"github.com/sjawhar/envoy/agenthost/hookkit"
)

var brokerVariables = []string{
	brokerURLVar, identityVar, "CIPHER_TOKEN_FILE", machineTokenFileVar, keyDirVar, paneRegistrarVar,
	"AGENT_SECRETS_ENROLL_WAIT", machineAudienceVar, "GCE_METADATA_HOST", "AGENT_SECRETS_SESSION", projectsVar,
	poolAudienceVar, poolAccountVar, actionsRequestURLVar, actionsRequestToken, deviceLoginFileVar,
	"AGENT_SECRETS_SIGNIN_DIR", "XDG_STATE_HOME", "HOME", "AGENT_SECRETS_PERSON", "PERSON_SIGNIN_TRADE",
	"AGENT_SECRETS_SIGNIN_ISSUER", "AGENT_SECRETS_SIGNIN_CLIENT_ID", "AGENT_SECRETS_SIGNIN_CLIENT_SECRET_FILE",
}

var projectKeyPattern = regexp.MustCompile(`^[A-Z][A-Z0-9]{1,9}$`)

const projectKeyRule = "an uppercase letter, then 1 to 9 uppercase letters or digits, such as CORE"

func tradeSession(env Env, own string) string {
	if acting := hookkit.TrimJS(own); acting != "" {
		return acting
	}
	return env.trimmed("AGENT_SECRETS_SESSION")
}

func tradeProjects(env Env) ([]string, error) {
	keys := strings.FieldsFunc(env.trimmed(projectsVar), hookkit.IsJSSpace)
	if len(keys) > maxProjects {
		return nil, newSettingError(fmt.Sprintf("%s: %d projects are named, and a token names at most %d", projectsVar, len(keys), maxProjects))
	}
	for _, key := range keys {
		if !projectKeyPattern.MatchString(key) {
			return nil, fmt.Errorf("%s: \"%s\" is not a project key: %s", projectsVar, key, projectKeyRule)
		}
	}
	sort.Strings(keys)
	for at := 1; at < len(keys); at++ {
		if keys[at] == keys[at-1] {
			return nil, newSettingError(projectsVar + " names a project twice, and a list names each project once")
		}
	}
	return keys, nil
}

type madeClient struct {
	client *brokerTokenClient
	signIn string
}

type clientEntry struct {
	making  chan struct{}
	result  *madeClient
	failure error
	made    *madeClient
	refused map[string]error
}

type clientKey struct {
	session   string
	variables string
}

var brokerClients = struct {
	mu       sync.Mutex
	sessions map[string]map[string]*clientEntry
}{sessions: map[string]map[string]*clientEntry{}}

func keyOf(env Env, own string, read *readTrade) clientKey {
	values := make([]any, 0, len(brokerVariables)+1)
	for _, name := range brokerVariables {
		if value, ok := env.lookup(name); ok {
			values = append(values, value)
		} else {
			values = append(values, nil)
		}
	}
	if read != nil {
		values = append(values, hookkit.Object{{Key: "read", Value: true}, {Key: "asOf", Value: read.asOf}})
	}
	return clientKey{session: hookkit.TrimJS(own), variables: hookkit.StringifyValue(values)}
}

func entryFor(key clientKey) *clientEntry {
	sessions := brokerClients.sessions[key.session]
	if sessions == nil {
		sessions = map[string]*clientEntry{}
		brokerClients.sessions[key.session] = sessions
	}
	entry := sessions[key.variables]
	if entry == nil {
		entry = &clientEntry{refused: map[string]error{}}
		sessions[key.variables] = entry
	}
	return entry
}

func signInName(person, thumbprint string) string { return person + "\x00" + thumbprint }

type brokerTokenCredential struct {
	env     Env
	session string
	read    *readTrade
	held    *hookkit.Held
	stderr  io.Writer

	mu           sync.Mutex
	presented    string
	presentedKey *clientKey
}

func brokerCredential(env Env, session string, read *readTrade, held *hookkit.Held, stderr io.Writer) (*brokerTokenCredential, error) {
	if stderr == nil {
		stderr = io.Discard
	}
	return &brokerTokenCredential{env: env, session: session, read: read, held: held, stderr: stderr}, nil
}

func (b *brokerTokenCredential) log(line string) {
	_, _ = fmt.Fprintln(b.stderr, scrubbed(b.held, line))
}

func (b *brokerTokenCredential) own(acting string) string {
	if named := hookkit.TrimJS(acting); named != "" {
		return named
	}
	return hookkit.TrimJS(b.session)
}

type tradedToken struct {
	token   string
	key     *dpopKey
	session string
}

func (b *brokerTokenCredential) clientFor(ctx context.Context, own string) (*clientEntry, *madeClient, error) {
	key := keyOf(b.env, own, b.read)
	brokerClients.mu.Lock()
	entry := entryFor(key)
	refused := len(entry.refused) > 0
	brokerClients.mu.Unlock()
	if refused {
		record, err := chooseSignIn(b.env)
		if err != nil {
			return nil, nil, err
		}
		chosen := ""
		if record != nil {
			chosen = signInName(record.person, record.thumbprint)
		}
		brokerClients.mu.Lock()
		if failure, ok := entry.refused[chosen]; ok {
			brokerClients.mu.Unlock()
			return nil, nil, failure
		}
		if entry.made != nil && entry.made.signIn != chosen {
			if entry.made.client != nil {
				entry.made.client.close()
			}
			entry.making, entry.made = nil, nil
		}
		brokerClients.mu.Unlock()
	}
	brokerClients.mu.Lock()
	making := entry.making
	if making == nil {
		started := make(chan struct{})
		entry.making = started
		making = started
		go func() {
			made, err := makeBrokerClient(b.env, key.session, b.read, b.held, b.log)
			brokerClients.mu.Lock()
			entry.result, entry.failure = made, err
			if entry.making == started {
				if err != nil {
					entry.making = nil
				} else {
					entry.made = made
				}
			}
			brokerClients.mu.Unlock()
			close(started)
		}()
	}
	brokerClients.mu.Unlock()
	select {
	case <-making:
	case <-ctx.Done():
		return nil, nil, ctxAbort(ctx)
	}
	brokerClients.mu.Lock()
	defer brokerClients.mu.Unlock()
	if entry.made != nil && entry.making == making {
		return entry, entry.made, nil
	}
	return entry, entry.result, entry.failure
}

func (b *brokerTokenCredential) tokenForSession(ctx context.Context, own string) (tradedToken, error) {
	if usesTokenFile(b.env) {
		if ctx.Err() != nil {
			return tradedToken{}, ctxAbort(ctx)
		}
		client, err := tokenFileClient(b.env, own, b.read, b.held)
		if err != nil {
			return tradedToken{}, err
		}
		token, err := client.token(ctx)
		if err != nil {
			return tradedToken{}, err
		}
		return tradedToken{token: token, key: client.key, session: client.session}, nil
	}
	entry, made, err := b.clientFor(ctx, own)
	if err != nil {
		return tradedToken{}, presentableCredentialFailure(err, b.held)
	}
	if made == nil || made.client == nil {
		return tradedToken{}, &loggableError{message: "AGENT_SECRETS_URL and AGENT_SECRETS_MACHINE_IDENTITY no longer name a broker and an identity to trade"}
	}
	token, err := made.client.token(ctx, false)
	if err != nil {
		if made.signIn != "" && isFinalRefusal(err) {
			brokerClients.mu.Lock()
			entry.refused[made.signIn] = err
			brokerClients.mu.Unlock()
		}
		return tradedToken{}, presentableCredentialFailure(err, b.held)
	}
	return tradedToken{token: token.accessToken, key: made.client.key(), session: own}, nil
}

func (b *brokerTokenCredential) Headers(ctx context.Context, method, url, acting string) (http.Header, error) {
	traded, err := b.tokenForSession(ctx, b.own(acting))
	if err != nil {
		return nil, err
	}
	presentedKey := keyOf(b.env, traded.session, b.read)
	b.mu.Lock()
	b.presented = traded.token
	b.presentedKey = &presentedKey
	b.mu.Unlock()
	proof, err := traded.key.proof(method, url, "", traded.token)
	if err != nil {
		return nil, err
	}
	return http.Header{"Authorization": {"DPoP " + traded.token}, "Dpop": {proof}}, nil
}

func (b *brokerTokenCredential) Stale() {
	if usesTokenFile(b.env) {
		return
	}
	b.mu.Lock()
	presented, told := b.presented, b.presentedKey
	b.mu.Unlock()
	key := keyOf(b.env, b.own(""), b.read)
	if told != nil {
		key = *told
	}
	brokerClients.mu.Lock()
	var client *brokerTokenClient
	if entry := brokerClients.sessions[key.session][key.variables]; entry != nil && entry.made != nil {
		client = entry.made.client
	}
	brokerClients.mu.Unlock()
	if client != nil {
		client.drop(presented, told != nil)
	}
}

func (b *brokerTokenCredential) Secret() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.presented
}

func makeBrokerClient(env Env, own string, read *readTrade, held *hookkit.Held, log func(string)) (*madeClient, error) {
	brokerURL := env.trimmed(brokerURLVar)
	machine, err := machineIdentityOf(env, held)
	if err != nil {
		return nil, err
	}
	if brokerURL == "" || machine == nil {
		return &madeClient{}, nil
	}
	if _, ok := hookkit.HTTPURL(brokerURL); !ok {
		return nil, newSettingError(brokerURLVar + " is not an http or https URL")
	}
	options := tokenClientOptions{brokerURL: brokerURL, subject: machine, held: held, log: log}
	narrowed := func(options *tokenClientOptions) {
		if read != nil {
			options.scope, options.asOf = scopeRead, read.asOf
		}
	}
	heldApart := func(options *tokenClientOptions) {
		narrowed(options)
		if read != nil {
			options.holderKey = newDPoPKey()
		}
	}
	made := func(options tokenClientOptions, signIn string) (*madeClient, error) {
		client, err := newBrokerTokenClient(options)
		if err != nil {
			return nil, err
		}
		return &madeClient{client: client, signIn: signIn}, nil
	}
	if _, isDevice := machine.(*deviceLoginIdentity); isDevice {
		device := machine.(keyedSource)
		off, err := personTradeOff(env)
		if err != nil {
			return nil, err
		}
		if off {
			return nil, newSettingError("PERSON_SIGNIN_TRADE=off turns off every trade made as a person, and " + identityVar + "=" + identityDeviceLogin + " trades this machine's device login as the person who approved it; unset one of them")
		}
		if options.key, err = device.key(); err != nil {
			return nil, err
		}
		options.session = tradeSession(env, own)
		if options.session == "" {
			thumbprint, err := device.thumbprint()
			if err != nil {
				return nil, err
			}
			options.session = deviceLoginSessionName(thumbprint)
		}
		if options.projects, err = tradeProjects(env); err != nil {
			return nil, err
		}
		heldApart(&options)
		return made(options, "")
	}
	boxKey, err := enrolledBoxKey(context.Background(), env)
	if err != nil {
		return nil, err
	}
	record, err := chooseSignIn(env)
	if err != nil {
		return nil, err
	}
	ownOnly := func() (*madeClient, error) {
		mine := options
		key, err := machineKey(env, boxKey)
		if err != nil {
			return nil, err
		}
		mine.key = key
		mine.session = tradeSession(env, own)
		mine.launcherDeclined = true
		narrowed(&mine)
		return made(mine, "")
	}
	if record == nil {
		return ownOnly()
	}
	flow, err := signInFlowOf(env)
	if err != nil {
		return nil, err
	}
	if unrenewable(record, flow) {
		ended, err := enrollmentEnded(context.Background(), brokerURL, record, held)
		if err != nil {
			return nil, err
		}
		if ended {
			return ownOnly()
		}
	}
	if flow == nil {
		return nil, newNoSignInClientError(settingsFilePath(env) != "")
	}
	person := options
	if person.key, err = importDPoPKey(record.boxKey, personNamed(record.person)+"'s box key", true); err != nil {
		return nil, err
	}
	subject, err := personIdentity(record, flow, held)
	if err != nil {
		return nil, err
	}
	person.subject = subject
	person.actor = machine
	person.session = hookkit.TrimJS(own)
	if person.session == "" {
		person.session = signInSessionName(record.person, record.thumbprint)
	}
	if person.projects, err = tradeProjects(env); err != nil {
		return nil, err
	}
	heldApart(&person)
	return made(person, signInName(record.person, record.thumbprint))
}
