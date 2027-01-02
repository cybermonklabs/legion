package natsauth

import (
	"context"
	"fmt"
	"net/url"
	"strings"
	"sync"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/natsconn"
	"github.com/sjawhar/envoy/natscred"
	"github.com/sjawhar/legion/daemon/internal/fault"
)

const (
	ServiceTokenFileKey      = "nats_daemon_service_token_file"
	ServiceTokenFileVariable = "NATS_DAEMON_SERVICE_TOKEN_FILE"
)

type Source string

const (
	SourceServiceToken Source = "service-token"
	SourceDaemonSeed   Source = "daemon"
	SourcePaneSeed     Source = "pane"
	SourceNone         Source = "none"
)

type Credential struct {
	source                 Source
	seed                   string
	file, setting, account string
}

func (c Credential) Source() Source { return c.source }

func (c Credential) Seed() string { return c.seed }

func (c Credential) ServiceToken() (file, setting, account string) {
	return c.file, c.setting, c.account
}

func (c Credential) WaitsOut(err error) bool {
	return Unreachable(err) || (c.source == SourceServiceToken && Refused(err))
}

func RefuseServiceTokenBesideDaemonSeed(seedFile, tokenFile string, lookup func(string) (string, bool)) error {
	_, tokenSetting, tokenSet := serviceTokenSetting(tokenFile, lookup)
	seed, seedSet := resolve(daemonSeed, seedFile, lookup, nil)
	if !tokenSet || !seedSet {
		return nil
	}
	return fmt.Errorf("%s and %s are both set; the daemon's own NATS connection presents one credential, so set one", tokenSetting, seed.setting)
}

func serviceTokenSetting(tokenFile string, lookup func(string) (string, bool)) (path, setting string, set bool) {
	if tokenFile != "" {
		return tokenFile, ServiceTokenFileKey, true
	}
	if path, set := lookup(ServiceTokenFileVariable); set {
		return path, ServiceTokenFileVariable, true
	}
	return "", "", false
}

func DaemonCredential(seedFile, tokenFile string, urls []string, paneSeed string, lookup func(string) (string, bool)) (Credential, error) {
	if err := RefuseServiceTokenBesideDaemonSeed(seedFile, tokenFile, lookup); err != nil {
		return Credential{}, err
	}
	if path, setting, set := serviceTokenSetting(tokenFile, lookup); set {
		if path == "" {
			return Credential{}, fmt.Errorf("%s is set but empty", setting)
		}
		if err := userinfoURL(urls, setting); err != nil {
			return Credential{}, err
		}
		account, err := ServiceIdentity(path, setting)
		if err != nil {
			return Credential{}, err
		}
		return Credential{source: SourceServiceToken, file: path, setting: setting, account: account}, nil
	}
	seed, err := DaemonSeed(seedFile, lookup)
	switch {
	case err != nil:
		return Credential{}, err
	case seed != "":
		return Credential{source: SourceDaemonSeed, seed: seed}, nil
	case paneSeed != "":
		return Credential{source: SourcePaneSeed, seed: paneSeed}, nil
	default:
		return Credential{source: SourceNone}, nil
	}
}

func ServiceIdentity(path, setting string) (string, error) {
	token, err := natscred.ServiceFile(path, setting).Read()
	if err != nil {
		return "", err
	}
	account, err := natscred.Identity(token)
	if err != nil {
		return "", fmt.Errorf("%s names %s, whose token names no account: %w", setting, path, err)
	}
	return account, nil
}

func userinfoURL(urls []string, setting string) error {
	for index, raw := range urls {
		server := strings.TrimSpace(raw)
		if server == "" {
			continue
		}
		if !strings.Contains(server, "://") {
			server = "nats://" + server
		}
		if parsed, err := url.Parse(server); err == nil && parsed.User != nil {
			return fmt.Errorf("the NATS server URL %d of %d carries a user name, which the NATS client presents in place of user %s and the service token %s names: write the URL with no user name or password",
				index+1, len(urls), natscred.ServiceUser, setting)
		}
	}
	return nil
}

func ConnectService(urls []string, tokenFile, setting, name string, options ...nats.Option) (*nats.Conn, error) {
	if err := unreadableURL(urls); err != nil {
		return nil, err
	}
	if err := userinfoURL(urls, setting); err != nil {
		return nil, err
	}
	credential, keeper := natscred.Service(natscred.ServiceFile(tokenFile, setting))
	// arch: sends id=daemon-broker-nats-admission in="Legion daemon" to="Secrets broker" via="NATS (authorization callout)" crosses="Daemon service credentials and the broker's access decision" direction="two-way" when="NATS_DAEMON_SERVICE_TOKEN_FILE or nats_daemon_service_token_file"
	conn, err := dial(urls, name, append(options, credential, natsconn.PromptReconnect(nil), reportRefusals(time.Now)))
	if err != nil {
		return nil, err
	}
	go keeper.Keep(context.Background(), conn)
	return conn, nil
}

func Refused(err error) bool {
	return fault.NATS(fault.NATSServiceAuth, err).RecognizedTransient()
}

const refusalReportEvery = time.Minute

func reportRefusals(now func() time.Time) nats.Option {
	return func(o *nats.Options) error {
		report, restored := o.AsyncErrorCB, o.ReconnectedCB
		if report == nil {
			return nil
		}
		outage := &refusalOutage{now: now}
		o.AsyncErrorCB = func(c *nats.Conn, sub *nats.Subscription, err error) {
			if sub == nil && Refused(err) && !outage.pass() {
				return
			}
			report(c, sub, err)
		}
		o.ReconnectedCB = func(c *nats.Conn) {
			outage.end()
			if restored != nil {
				restored(c)
			}
		}
		return nil
	}
}

type refusalOutage struct {
	now func() time.Time

	mu       sync.Mutex
	reported bool
	last     time.Time
}

func (r *refusalOutage) pass() bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	at := r.now()
	if r.reported && at.Sub(r.last) < refusalReportEvery {
		return false
	}
	r.reported, r.last = true, at
	return true
}

func (r *refusalOutage) end() {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.reported = false
}
