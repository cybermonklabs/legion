// Package natsauth resolves the NATS credential a Legion process connects to Envoy's NATS with (an
// nkey user's seed, or the daemon's platform identity token, which the NATS auth service admits),
// and connects with it.
package natsauth

import (
	"errors"
	"fmt"
	"log/slog"
	"net"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/nats-io/nkeys"

	"github.com/sjawhar/envoy/natsconn"
	"github.com/sjawhar/envoy/natsurl"
	"github.com/sjawhar/envoy/natsversion"
	"github.com/sjawhar/envoy/subjectforms"

	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/tlsalert"
)

// SeedFileKey is the configuration key naming the seed's file, in `legion.yaml` and the operator's
// controller configuration alike. SeedFileVariable and SeedVariable are the two variables a process
// names it with otherwise: a file holding the seed, or the seed itself. The Envoy clients read the
// same two (packages/envoy/internal/bus/nkey.go), and SeedVariable is also the name of the launch
// secret every pane receives the seed as, behind a SeedFileVariable pointer.
const (
	SeedFileKey      = "nats_nkey_seed_file"
	SeedFileVariable = "NATS_NKEY_SEED_FILE"
	SeedVariable     = "NATS_NKEY_SEED"
)

// DaemonSeedFileKey, DaemonSeedFileVariable and DaemonSeedVariable name the seed the daemon's own
// connection authenticates with, the same three ways: a `legion.yaml` key, a variable naming a file,
// and a variable holding the seed. No pane is ever handed it; unset, the daemon connects with its
// service token when one is set (ServiceTokenFileKey), else as the pane seed, else with no
// credential.
const (
	DaemonSeedFileKey      = "nats_daemon_nkey_seed_file"
	DaemonSeedFileVariable = "NATS_DAEMON_NKEY_SEED_FILE"
	DaemonSeedVariable     = "NATS_DAEMON_NKEY_SEED"
)

// names are the three names one seed is read under: the configuration key naming its file, the
// variable naming its file, and the variable holding it.
type names struct{ fileKey, fileVariable, variable string }

var (
	paneSeed   = names{SeedFileKey, SeedFileVariable, SeedVariable}
	daemonSeed = names{DaemonSeedFileKey, DaemonSeedFileVariable, DaemonSeedVariable}
)

// Configured reports whether Seed reads a seed at all: file (the SeedFileKey's, "" when the
// configuration names none) is set, or either variable is, whatever it holds.
func Configured(file string, lookup func(string) (string, bool)) bool {
	_, ok := resolve(paneSeed, file, lookup, nil)
	return ok
}

// Seed is the nkey seed of the NATS user a process connects as: the trimmed contents of file, the
// file the configuration's SeedFileKey names ("" when it names none); else those of the file
// NATS_NKEY_SEED_FILE names; else NATS_NKEY_SEED. The first source set is authoritative: an empty
// NATS_NKEY_SEED_FILE, or a missing, unreadable, or blank file, or one whose mode lets more than
// its owner read it, is an error naming the key or variable, and the path of a file that was
// opened (one that could not be is named by the key or variable and the system's reason alone,
// since the path is where a person who pasted the seed itself puts it), never a fallback to the
// next source or to no credential; so is a blank NATS_NKEY_SEED, and a seed that is not a user nkey
// seed. The file's group may read it only when root owns it and the reader is not root
// (config.ReadGroupSecretPointer): a non-root process in a pod — the daemon, or `legion
// probe-image` in the probe pod — reads a kubelet-mounted Secret file, root's, through the pod's
// fsGroup. None set is "": the connection carries no credential, as every connection did before
// servers required one. No error carries the seed.
// Deploy order: a process gets a seed only after its server has nkey users (the SRE's stage 1, with
// the no_auth_user fallback); a server with no users sends no nonce, and nats.go then refuses the
// nkey ("nats: nkeys not supported by the server") rather than connecting without it.
func Seed(file string, lookup func(string) (string, bool)) (string, error) {
	src, ok := resolve(paneSeed, file, lookup, config.ReadGroupSecretPointer)
	if !ok {
		return "", nil
	}
	return src.seed()
}

// DaemonSeed is Seed of the daemon's own seed, under its own names: the file the configuration's
// DaemonSeedFileKey names ("" when it names none), else the file NATS_DAEMON_NKEY_SEED_FILE names,
// else NATS_DAEMON_NKEY_SEED, with Seed's refusals and file mode rule. None set is "": the daemon
// then connects with its service token when one is set (DaemonCredential), else as the pane seed,
// else with no credential. It never falls back to the pane seed's names, nor they to it.
func DaemonSeed(file string, lookup func(string) (string, bool)) (string, error) {
	src, ok := resolve(daemonSeed, file, lookup, config.ReadGroupSecretPointer)
	if !ok {
		return "", nil
	}
	return src.seed()
}

// SeedFile is Seed of the file the configuration's SeedFileKey names, alone, refused when its group
// or others can read it (config.ReadPrivateSecretPointer): what `legion controller start` checks,
// on the operator's own machine, before handing its Oh My Pi that file.
func SeedFile(file string) (string, error) {
	return fileSource(paneSeed.fileKey, file, config.ReadPrivateSecretPointer).seed()
}

// seedSource is one place a seed is read from: the key or variable that names it (setting), its
// name, which every refusal of what it holds carries (the setting, and a file's path), and read,
// which answers the seed or why the source holds none.
type seedSource struct {
	setting, name string
	read          func() (string, error)
}

// resolve is the one precedence every reader of a seed shares, under n's names: file when the
// configuration names one, else the file variable when set, else the seed variable when set,
// whatever each holds; ok is false when none is. read reads a file source (the key or variable
// naming it, and its path).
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

// fileSource is the file path that key (a configuration key or a variable) names, which read reads.
func fileSource(key, path string, read func(key, path string) (string, error)) seedSource {
	return seedSource{key, fmt.Sprintf("%s (%s)", key, path), func() (string, error) { return read(key, path) }}
}

// seed is the source's seed, refused unless it is a user's nkey seed.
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

// Connect dials urls as the nkey user seed is the seed of, a seed Seed answered; "" connects
// without a credential. Every connection it opens pings as detectSilentCuts sets, as every one
// ConnectService opens does, because the daemon dials NATS through these two alone and both dial
// the one way (dial): the pings are this package's, not a caller's to pass.
//
// Every connection it opens also keeps no reconnect buffer (nats.ReconnectBufSize(-1)): a publish
// made while the connection is cut fails at once, where nats.go's default would hold it and send
// it on the new connection. Each daemon connection creates or updates consumers of the daemon's
// family, and a create that a guard passed before a cut must not reach the server after a hold's
// release on its own, unchecked. An acknowledgement made while cut fails too and is logged; its
// message is delivered again, which the daemon applies once.
//
// name is what the connection calls itself to the server, and it is a parameter rather than an
// option because an option can be forgotten and an unnamed connection is one nobody can place:
// an operator reading /connz on the Envoy NATS sees which process holds each connection, and a
// test fixture reporting a connection a test left open can say which client it was. The daemon
// names its build after its name (ConnectionName). It is appended after the caller's own options,
// beside detectSilentCuts and the empty reconnect buffer, so a caller's own nats.Name or buffer
// does not win here. A server URL whose userinfo cannot be read as userinfo is refused naming it
// by its position in urls alone (unreadableURL), before any dial. A connect that fails prints as
// its class alone (natsconn.ConnectionError), never nats.go's text, which names the server it
// failed at by its host and port; errors.Is and errors.As still read the error beneath it.
//
// It leaves nats.go's IgnoreAuthErrorAbort at its default, so a connection with a seed, or with no
// credential, that the server refuses the same way twice while reconnecting closes: that refusal
// is a misconfiguration no wait fixes. The credential the NATS auth service decides, the daemon's
// service token, is ConnectService's, which retries a refusal.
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

// dial is the dial Connect and ConnectService share, once each has refused what it refuses and
// added its credential to options: urls joined with commas, the server list nats.go reads, with
// options and then the options every daemon connection carries, so neither function can drop one:
// detectSilentCuts, no reconnect buffer (nats.ReconnectBufSize(-1), Connect) and nats.Name(name),
// last, so these pings, this buffer and this name hold whatever the options before them set. A
// connect that fails prints as its class alone (natsconn.ConnectionError).
func dial(urls []string, name string, options []nats.Option) (*nats.Conn, error) {
	options = append(options, detectSilentCuts, nats.ReconnectBufSize(-1), nats.Name(name))
	conn, err := nats.Connect(strings.Join(urls, ","), options...)
	if err != nil {
		return nil, natsconn.ConnectionError(err)
	}
	return conn, nil
}

// unreadableURL refuses the first of urls that nats.go would read other than as written once
// Connect joins the list with commas: one holding a comma (natsurl.CommaReason), or one the rules
// natsurl.CheckEntries runs on the list as nats.go reads it refuse (a URL that does not parse, an
// "@" after its host, a websocket URL whose handshake URL does not parse, a later scheme-less URL
// read with the pool's scheme), each read trimmed and an empty one dropped, as nats.go reads them.
// Not the tail rule: the configuration ran it (config.readNatsURLs runs natsurl.Check on the list,
// and refuses every unquoted flow item that carries a user name, so a YAML list that split a
// credential at its comma never loads), and Connect dials what the configuration accepted, so a
// later entry with a user name and any scheme connects. Nor the configuration's mixing and address
// rules: every rule here is one the configuration runs too, so Connect refuses no list it loads. It
// names the URL by its position in urls alone, as the configuration's refusal of a nats_urls entry
// does (config.readNatsURLs), with natsurl's fixed reason: any text of such a URL can be a part of
// the credential, and url.Parse's error quotes the URL whole.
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

// fullCommit is a whole commit id, the only form of a build a connection name carries.
var fullCommit = regexp.MustCompile(`^[0-9a-f]{40}$`)

// ConnectionName is name with the build of the binary built from commit revision after it,
// legion@<revision>, or name alone when revision is no whole commit id (a build nothing stamped).
// legacy-subjects-gate.sh reads each connection's build from the end of its name in the hub's census
// of connections, and a connection that names none keeps the gate from opening.
func ConnectionName(name, revision string) string {
	if !fullCommit.MatchString(revision) {
		return name
	}
	return name + " legion@" + revision
}

// ReconnectForever is the connection option that never gives up reconnecting. nats.go's own
// default policy (60 attempts, nats.DefaultMaxReconnect, about two minutes at
// nats.DefaultReconnectWait) closes the connection for good once it gives up; with MaxReconnect
// negative, nats.go's own server-pool logic never drops a server for having failed too many times
// (selectNextServer) and doReconnect loops until Close, so a NATS outage mid-run costs degraded
// minutes of nats.go's own default 2 s reconnect wait rather than a closed connection (LEGION-580).
func ReconnectForever() nats.Option {
	return nats.MaxReconnects(-1)
}

// silentCutPingInterval and silentCutMaxPingsOut are the pings of detectSilentCuts. nats.go counts
// a ping out at each interval and declares the connection stale on the interval that would put a
// third one out, and any PONG clears the count, so a server that stops answering is found two to
// three seconds later, while a PONG may still take two seconds before a loaded server is taken for
// a cut one. The daemon's ReconnectForever makes that mistake cheap: a false cut costs a redial,
// never a closed connection.
const (
	silentCutPingInterval = time.Second
	silentCutMaxPingsOut  = 2
)

// detectSilentCuts is the connection option, set by dial itself on every connection Connect and
// ConnectService open, that finds a server which stops answering without closing the connection:
// packets that stop, with no reset. nats.go's own defaults (a ping every two minutes, two
// outstanding) leave the daemon reading connected for minutes into such a cut, and the daemon reads
// nothing in those minutes. A connection declared lost here reconnects as one whose server closed
// it does.
func detectSilentCuts(o *nats.Options) error {
	o.PingInterval = silentCutPingInterval
	o.MaxPingsOut = silentCutMaxPingsOut
	return nil
}

// permissionRefusal is the operation and subject a server's permissions violation names
// (`Permissions Violation for Subscription to "<subject>"`, or `… Publish to …`).
var permissionRefusal = regexp.MustCompile(`(?i)(publish|subscription) to "([^"]+)"`)

// LogEvents is the connection option that logs what the server reports about the connection
// asynchronously: at error, every permission the server refuses it, a subscription or a publish,
// the JetStream API requests a consumer makes included, and a terminal close (a fatal server -ERR,
// or — for a caller that has not also set ReconnectForever — reconnects exhausted), once, with
// its cause; at warn, every other asynchronous error, with the subject of the subscription it
// names, and every disconnect, with its cause; at info, every reconnect, with the server, named by
// its position in the servers the connection was configured with (natsconn.ServerPosition), never by
// its URL: nats.go presents a URL's user name as the connection's token, ConnectedUrlRedacted masks
// only a password, and the rest of a URL is a person's to write. One refusal is logged at warn, in
// words of its own, in place of the error every other refusal gets: the subscribe of a private
// role-exception lane (SubscribeRoleExceptions), which the grant of an auth service earlier than
// the private subjects does not carry. That grant costs the daemon only the reports of a private
// project's listener, and nats.go sends the subscribe again at each reconnect, so the server
// refuses it, and this logs it, once for each connect. It is read by the refused subject alone:
// the private form of a project (subjectforms.SplitPrivate) whose public name is under the
// role-exception lanes' prefix. Every error and cause prints as its class
// (natsconn.ConnectionClass): a dial's error names the server by its host and port, and an
// error nats.go formats from what the server sent quotes those bytes; nats.go's own fixed words and
// a server's refusal, a permission's subject among them, print as they are. nats.go's
// default handler writes a refusal to stderr unlabelled and nothing for the rest. It owns the
// connection's AsyncErrorCB, DisconnectedErrCB, ReconnectedCB and ClosedCB: an option after it
// that sets one replaces its handler. It also sets NoCallbacksAfterClientClose, so the daemon's
// own Close runs neither of the last two.
func LogEvents(log *slog.Logger) nats.Option {
	return func(o *nats.Options) error {
		// Connect has set the servers by the time an option runs (nats.Connect).
		servers := slices.Clone(o.Servers)
		o.AsyncErrorCB = func(_ *nats.Conn, sub *nats.Subscription, err error) {
			if !errors.Is(err, nats.ErrPermissionViolation) {
				subject := ""
				if sub != nil {
					subject = sub.Subject
				}
				log.Warn("NATS reported an asynchronous error", "subject", subject, "error", natsconn.ConnectionClass(err))
				return
			}
			operation, subject := "", ""
			if m := permissionRefusal.FindStringSubmatch(err.Error()); m != nil {
				operation, subject = strings.ToLower(m[1]), m[2]
			}
			if project, private := privateRoleExceptionLane(operation, subject); private {
				log.Warn("NATS refused the daemon the private role-exception lane: the grant of this auth service does not carry it, and the daemon subscribes it again at each reconnect",
					"project", project, "subject", subject, "error", natsconn.ConnectionClass(err))
				return
			}
			log.Error("NATS refused the daemon a permission: its NATS user lacks that grant", "operation", operation, "subject", subject, "error", natsconn.ConnectionClass(err))
		}
		// A nil cause is a terminal close, which ClosedCB logs with its cause.
		o.DisconnectedErrCB = func(_ *nats.Conn, err error) {
			if err != nil {
				log.Warn("NATS connection lost", "error", natsconn.ConnectionClass(err))
			}
		}
		o.ReconnectedCB = func(c *nats.Conn) {
			log.Info("NATS connection restored", "server", natsconn.ServerPosition(servers, c.ConnectedUrl()))
		}
		// The daemon's own Close runs no callback (NoCallbacksAfterClientClose), so a close here is
		// terminal and its cause is the connection's LastError. A permission refusal or a slow
		// consumer also sets LastError and leaves it set, but only while the connection is up.
		o.NoCallbacksAfterClientClose = true
		o.ClosedCB = func(c *nats.Conn) {
			if err := c.LastError(); err != nil {
				log.Error("NATS connection closed", "error", natsconn.ConnectionClass(err))
			}
		}
		return nil
	}
}

// roleExceptionPrefix begins every name the Envoy listener reports a role-lane forward it could
// not complete on: notifications.envoy.exceptions.<the original role topic>
// (packages/envoy/cmd/listener/delivery.go, publishDeliveryException). noticeExceptionSubjects,
// every name under it, is the public role-exception lane. A role topic is outside the notification
// stream, so the report goes over core NATS and reaches only a subscriber connected when it is
// sent. The role topic has two forms while every reader takes both, the role alone and its
// project first, so the lane takes every name under the role lanes' prefix, which the daemon's
// grant names whole (natsgrant.Daemon), and the daemon's reader of a report (internal/daemon's
// exceptionNotice) reads either form.
const (
	roleExceptionPrefix     = "notifications.envoy.exceptions." + subjectforms.RoleTopicPrefix
	noticeExceptionSubjects = roleExceptionPrefix + ">"
)

// SubscribeRoleExceptions subscribes handle to every role-lane exception on conn, handing it each
// report's data: the public lane (noticeExceptionSubjects) always, and, when serviceToken says
// conn presents the daemon's service token (ConnectService), also its private form for project,
// subjectforms.PrivateSubject(project, noticeExceptionSubjects), where the listener of a private
// project reports. The auth service's answers to that token carry the private lane: the held grant
// for each project of its exchange entry (natsgrant.WithinProjects) and a daemon/-/* entry's for
// every project (natsgrant.DaemonAnswer). A seed's connection (Connect) subscribes the public lane
// alone: a hub's static users carry no private project, and their grant (natsgrant.Daemon) holds no
// private lane. Under the answer of an auth service earlier than the private subjects,
// natsgrant.Daemon whole, the server refuses the private subscribe after it is made, and LogEvents
// logs that refusal at warn once for each connect, while the public lane is heard all the same.
// The subscriptions come back public first. A subscribe that fails here, on a connection that is
// closed or draining, ends the ones made before it and fails naming its lane.
func SubscribeRoleExceptions(conn *nats.Conn, project string, serviceToken bool, handle func(data []byte)) ([]*nats.Subscription, error) {
	lanes := []string{noticeExceptionSubjects}
	if serviceToken {
		lanes = append(lanes, subjectforms.PrivateSubject(project, noticeExceptionSubjects))
	}
	subscriptions := make([]*nats.Subscription, 0, len(lanes))
	for _, lane := range lanes {
		sub, err := conn.Subscribe(lane, func(msg *nats.Msg) { handle(msg.Data) })
		if err != nil {
			for _, made := range subscriptions {
				_ = made.Unsubscribe()
			}
			return nil, fmt.Errorf("subscribe to role-lane exceptions on %s: %w", lane, err)
		}
		subscriptions = append(subscriptions, sub)
	}
	return subscriptions, nil
}

// privateRoleExceptionLane reports whether a refused operation on subject is the subscribe of a
// private role-exception lane (SubscribeRoleExceptions), and the project whose lane it is.
func privateRoleExceptionLane(operation, subject string) (project string, private bool) {
	project, public, ok := subjectforms.SplitPrivate(subject)
	return project, ok && operation == "subscription" && strings.HasPrefix(public, roleExceptionPrefix)
}

// WithLastError is err naming the last error of conn, when conn is closed: the cause of a terminal
// close (a fatal server -ERR, or — for a caller that has not also set ReconnectForever —
// reconnects exhausted) that nats.go hands no handler. It is err itself while conn is up, whose
// LastError may be an earlier asynchronous error (a permission refusal, a slow consumer) that
// caused nothing, and when a closed conn has none. The join is %w, not %v: a caller that closes
// conn right after a failed call and then wraps with WithLastError can still match the refusal
// with errors.Is (nats.ErrPermissionViolation, say), since Close does not clear LastError. The last
// error prints as its class (natsconn.ConnectionError): when reconnects ran out it is a dial's,
// which names the server by its host and port.
func WithLastError(err error, conn *nats.Conn) error {
	if !conn.IsClosed() {
		return err
	}
	if last := conn.LastError(); last != nil {
		return fmt.Errorf("%w (the NATS connection's last error: %w)", err, natsconn.ConnectionError(last))
	}
	return err
}

// Unreachable reports whether err means NATS is not reachable yet, or not reachable for now: a
// request made while the connection is cut fails at once with nats.ErrReconnectBufExceeded, since
// every daemon connection keeps no reconnect buffer (Connect), and a read of the server's version
// made while it is cut answers natsversion.ErrNotConnected at its deadline; the boot waits each cut
// out as it waits out a server not up yet. It answers false for a misconfiguration
// — a permission or an authorization violation the server itself refuses, a TLS alert, on the
// handshake or on a later record (tlsalert.In: a server that demands a client certificate, say, or
// speaks no TLS version this client does), or a malformed seed (userKey, before any dial is
// attempted) — that no wait fixes. The alert is read before the dial's shape because crypto/tls
// returns it as a *net.OpError too, which would otherwise read as a NATS not up yet and be waited
// out forever.
// Matched by concrete, named shapes only, never the net.Error interface: two unrelated
// standard library types satisfy that interface without being network failures at all —
// context.DeadlineExceeded and *url.Error — so a caller must never classify by the interface
// alone. A permission violation reports its cause asynchronously and never closes the
// connection, so the blocked call's own synchronous error is a bare context.DeadlineExceeded with
// no sign of it, until a caller folds the connection's own LastError in first
// (natsauth.WithLastError) — the errors.Is check above is what then recognizes it by name. A
// bare context.DeadlineExceeded with nothing joined is refused by the same default a genuinely
// unanswered call takes (a clustered JetStream that is itself unavailable, say): this package has
// no way to tell that shape from an unjoined permission violation, so both are refused rather
// than waited on.
// It knows nothing of the credential, so an authorization violation is a misconfiguration here
// whatever was presented, as it is for a seed and for no credential; the start's wait with the
// daemon's service token waits one out (Credential.WaitsOut, Refused), since the NATS auth service
// refuses a token while it cannot read the key set of the token's issuer, and the server answers
// that refusal as it answers every other.
func Unreachable(err error) bool {
	if errors.Is(err, nats.ErrPermissionViolation) || errors.Is(err, nats.ErrAuthorization) || tlsalert.In(err) {
		return false
	}
	if errors.Is(err, nats.ErrNoServers) || errors.Is(err, nats.ErrReconnectBufExceeded) || errors.Is(err, natsversion.ErrNotConnected) {
		return true
	}
	var opErr *net.OpError
	return errors.As(err, &opErr)
}

// PublicKey is the public key of the nkey user seed is the seed of, a seed Seed answered: what a
// process may say about the seed it holds without the seed leaving it.
func PublicKey(seed string) (string, error) {
	user, err := userKey(seed, "the NATS nkey seed")
	if err != nil {
		return "", err
	}
	return user.PublicKey()
}

// userKey is seed's key pair, refused, naming source, when seed is no nkey seed or the seed of
// something other than a user.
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
