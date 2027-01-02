package natsauth

import (
	"fmt"
	"log/slog"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/nats-io/nkeys"

	"github.com/sjawhar/envoy/listenerwire"
	"github.com/sjawhar/envoy/natsconn"
	"github.com/sjawhar/envoy/natsurl"

	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/fault"
)

const (
	SeedFileKey      = "nats_nkey_seed_file"
	SeedFileVariable = "NATS_NKEY_SEED_FILE"
	SeedVariable     = "NATS_NKEY_SEED"
)

const (
	DaemonSeedFileKey      = "nats_daemon_nkey_seed_file"
	DaemonSeedFileVariable = "NATS_DAEMON_NKEY_SEED_FILE"
	DaemonSeedVariable     = "NATS_DAEMON_NKEY_SEED"
)

type names struct{ fileKey, fileVariable, variable string }

var (
	paneSeed   = names{SeedFileKey, SeedFileVariable, SeedVariable}
	daemonSeed = names{DaemonSeedFileKey, DaemonSeedFileVariable, DaemonSeedVariable}
)

func Configured(file string, lookup func(string) (string, bool)) bool {
	_, ok := resolve(paneSeed, file, lookup, nil)
	return ok
}

func Seed(file string, lookup func(string) (string, bool)) (string, error) {
	src, ok := resolve(paneSeed, file, lookup, config.ReadGroupSecretPointer)
	if !ok {
		return "", nil
	}
	return src.seed()
}

func DaemonSeed(file string, lookup func(string) (string, bool)) (string, error) {
	src, ok := resolve(daemonSeed, file, lookup, config.ReadGroupSecretPointer)
	if !ok {
		return "", nil
	}
	return src.seed()
}

func SeedFile(file string) (string, error) {
	return fileSource(paneSeed.fileKey, file, config.ReadPrivateSecretPointer).seed()
}

type seedSource struct {
	setting, name string
	read          func() (string, error)
}

func resolve(n names, file string, lookup func(string) (string, bool), read func(key, path string) (string, error)) (seedSource, bool) {
	if file != "" {
		return fileSource(n.fileKey, file, read), true
	}
	if path, set := lookup(n.fileVariable); set {
		if path == "" {
			return seedSource{n.fileVariable, n.fileVariable, func() (string, error) {
				return "", fmt.Errorf("%s is set but empty", n.fileVariable)
			}}, true
		}
		return fileSource(n.fileVariable, path, read), true
	}
	if value, set := lookup(n.variable); set {
		return seedSource{n.variable, n.variable, func() (string, error) {
			if seed := strings.TrimSpace(value); seed != "" {
				return seed, nil
			}
			return "", fmt.Errorf("%s is set but empty", n.variable)
		}}, true
	}
	return seedSource{}, false
}

func fileSource(key, path string, read func(key, path string) (string, error)) seedSource {
	return seedSource{key, fmt.Sprintf("%s (%s)", key, path), func() (string, error) { return read(key, path) }}
}

func (s seedSource) seed() (string, error) {
	seed, err := s.read()
	if err != nil {
		return "", err
	}
	if _, err := userKey(seed, s.name); err != nil {
		return "", err
	}
	return seed, nil
}

func Connect(urls []string, seed string, name string, options ...nats.Option) (*nats.Conn, error) {
	if err := unreadableURL(urls); err != nil {
		return nil, err
	}
	if seed != "" {
		user, err := userKey(seed, "the NATS nkey seed")
		if err != nil {
			return nil, err
		}
		public, err := user.PublicKey()
		if err != nil {
			return nil, err
		}
		options = append(options, nats.Nkey(public, user.Sign))
	}
	return dial(urls, name, options)
}

func dial(urls []string, name string, options []nats.Option) (*nats.Conn, error) {
	options = append(options, detectSilentCuts, nats.ReconnectBufSize(-1), nats.Name(name))
	conn, err := natsconn.Connect(strings.Join(urls, ","), options...)
	if err != nil {
		return nil, natsconn.ConnectionError(err)
	}
	return conn, nil
}

func unreadableURL(urls []string) error {
	for index, raw := range urls {
		if strings.Contains(raw, ",") {
			return fmt.Errorf("the NATS server URL %d of %d cannot be read: %s", index+1, len(urls), natsurl.CommaReason)
		}
	}
	if _, position, why := natsurl.CheckEntries(urls); why != "" {
		return fmt.Errorf("the NATS server URL %d of %d cannot be read: %s", position, len(urls), why)
	}
	return nil
}

var fullCommit = regexp.MustCompile(`^[0-9a-f]{40}$`)

func ConnectionName(name, revision string) string {
	if !fullCommit.MatchString(revision) {
		return name
	}
	return name + " legion@" + revision
}

func ReconnectForever() nats.Option {
	return nats.MaxReconnects(-1)
}

const (
	silentCutPingInterval = time.Second
	silentCutMaxPingsOut  = 2
)

func detectSilentCuts(o *nats.Options) error {
	o.PingInterval = silentCutPingInterval
	o.MaxPingsOut = silentCutMaxPingsOut
	return nil
}

var permissionRefusal = regexp.MustCompile(`(?i)(publish|subscription) to "([^"]+)"`)

func refusal(err error) (operation, subject string) {
	if err == nil || fault.NATS(fault.NATSAsync, err).Class != fault.Permanent {
		return "", ""
	}
	if m := permissionRefusal.FindStringSubmatch(err.Error()); m != nil {
		return strings.ToLower(m[1]), m[2]
	}
	return "", ""
}

// RefusedSubscription answers the subject of the subscription that err, an error NATS reports
// asynchronously, says the server refused the daemon's NATS user, and "" for any other error.
func RefusedSubscription(err error) string {
	if operation, subject := refusal(err); operation == "subscription" {
		return subject
	}
	return ""
}

func LogEvents(log *slog.Logger) nats.Option {
	return func(o *nats.Options) error {
		servers := slices.Clone(o.Servers)
		o.AsyncErrorCB = func(_ *nats.Conn, sub *nats.Subscription, err error) {
			if fault.NATS(fault.NATSAsync, err).Class != fault.Permanent {
				subject := ""
				if sub != nil {
					subject = sub.Subject
				}
				log.Warn("NATS reported an asynchronous error", "subject", subject, "error", natsconn.ConnectionClass(err))
				return
			}
			operation, subject := refusal(err)
			if operation == "subscription" && subject == listenerwire.GitHubRepositoryCacheSubject {
				log.Warn("workflow: repository cache events unavailable; recheck on demand", "subject", subject, "error", natsconn.ConnectionClass(err))
				return
			}
			if operation == "subscription" && slices.Contains(listenerwire.GitHubInstallationSubjects(), subject) {
				log.Warn("workflow: installation events unavailable; a repository GitHub answers a role App is not installed on is read again on the reread lane's timer, and each App's installation list lasts five minutes",
					"subject", subject, "error", natsconn.ConnectionClass(err))
				return
			}
			log.Error("NATS refused the daemon a permission: its NATS user lacks that grant", "operation", operation, "subject", subject, "error", natsconn.ConnectionClass(err))
		}
		o.DisconnectedErrCB = func(_ *nats.Conn, err error) {
			if err != nil {
				log.Warn("NATS connection lost", "error", natsconn.ConnectionClass(err))
			}
		}
		o.ReconnectedCB = func(c *nats.Conn) {
			log.Info("NATS connection restored", "server", natsconn.ServerPosition(servers, c.ConnectedUrl()))
		}
		o.NoCallbacksAfterClientClose = true
		o.ClosedCB = func(c *nats.Conn) {
			if err := c.LastError(); err != nil {
				log.Error("NATS connection closed", "error", natsconn.ConnectionClass(err))
			}
		}
		return nil
	}
}

func WithLastError(err error, conn *nats.Conn) error {
	if !conn.IsClosed() {
		return err
	}
	if last := conn.LastError(); last != nil {
		return fmt.Errorf("%w (the NATS connection's last error: %w)", err, natsconn.ConnectionError(last))
	}
	return err
}

func Unreachable(err error) bool {
	return fault.NATS(fault.NATSConnect, err).RecognizedTransient()
}

func PublicKey(seed string) (string, error) {
	user, err := userKey(seed, "the NATS nkey seed")
	if err != nil {
		return "", err
	}
	return user.PublicKey()
}

func userKey(seed, source string) (nkeys.KeyPair, error) {
	user, err := nkeys.FromSeed([]byte(seed))
	if err != nil {
		return nil, fmt.Errorf("%s does not hold a valid nkey seed: %w", source, err)
	}
	public, err := user.PublicKey()
	if err != nil {
		return nil, fmt.Errorf("%s does not hold a valid nkey seed: %w", source, err)
	}
	if !nkeys.IsValidPublicUserKey(public) {
		return nil, fmt.Errorf("%s holds an nkey seed that is not a user's (public key %s)", source, public)
	}
	return user, nil
}
