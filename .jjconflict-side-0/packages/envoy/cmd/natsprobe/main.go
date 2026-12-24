// Command natsprobe tries one subject on a NATS hub whose connections the auth service admits
// (internal/cipher/natscallout), as a session, as a service or with no credential at all, and
// says what the hub answered:
//
//	natsprobe --servers <url> (--subscribe <subject> | --publish <subject>)
//	          [--service-token-file <path> | --service-google-audience <audience> | --no-credential]
//	          [--wait 3s]
//
// With no credential flag it connects as a session: it trades this machine's identity for one of
// the broker's access tokens, as every Go client of the broker does (AGENT_SECRETS_URL,
// AGENT_SECRETS_MACHINE_IDENTITY and its variables, AGENT_SECRETS_SESSION, AGENT_SECRETS_PROJECTS;
// internal/cipherclient). With AGENT_SECRETS_MACHINE_IDENTITY=kubernetes and AGENT_SECRETS_KEY_DIR
// set, it proves key.pem in that directory and stops before the trade when that file cannot be
// read or is not a PKCS#8 P-256 key (cipherclient.MachineKey); otherwise it proves a fresh key. A
// dev-stack.sh banner shell exports AGENT_SECRETS_KEY_DIR for a directory with no key.pem, so a
// hand run there unsets it or runs under env -i with only the variables a trade reads, as
// scripts/callout-check.sh does. It presents the token with natscred.Session. With a service flag
// it presents that platform token with natscred.Service, and with --no-credential nothing.
//
// It prints `connected as <name>`, the name the hub reports the connection by for a session
// (session/<id>) and the account its token names for a service, then one of: `served <subject>`,
// exit 0; `refused: <the server's text>`, exit 3, when the hub refused the subscribe or publish;
// `not admitted: <the server's text>`, exit 4, when the hub refused the connection, its
// Authorization Violation (nats.ErrAuthorization). A usage error exits 2 and any other failure 1,
// a connection that fails any other way, such as a hub that is not listening, included; a
// session's credential tried on a hub with no auth service, which sends no nonce to sign, is such
// a failure, and names the flags of the credentials that hub takes. It prints no token.
//
// It is an operator tool: no image or release ships it.
package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"strings"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/cipheraddr"
	"github.com/sjawhar/envoy/internal/cipherclient"
	"github.com/sjawhar/envoy/internal/clock"
	"github.com/sjawhar/envoy/natsconn"
	"github.com/sjawhar/envoy/natscred"
	"github.com/sjawhar/envoy/natsurl"
)

const (
	exitServed      = 0
	exitFailed      = 1
	exitUsage       = 2
	exitRefused     = 3
	exitNotAdmitted = 4
)

const connectTimeout = 20 * time.Second

func main() {
	os.Exit(run(clock.Real(), nil, os.Args[1:], os.Getenv, os.Stdout, os.Stderr))
}

func run(c clock.Clock, flushed func(error), args []string, getenv func(string) string, stdout, stderr io.Writer) int {
	flags := flag.NewFlagSet("natsprobe", flag.ContinueOnError)
	flags.SetOutput(stderr)
	servers := flags.String("servers", "", "the hub's NATS URLs, comma separated")
	subscribe := flags.String("subscribe", "", "the subject to subscribe to")
	publish := flags.String("publish", "", "the subject to publish to")
	tokenFile := flags.String("service-token-file", "", "connect as a service presenting the platform token in this file")
	googleAudience := flags.String("service-google-audience", "", "connect as a service presenting this VM's Google identity token for this audience")
	none := flags.Bool("no-credential", false, "connect presenting no credential")
	wait := flags.Duration("wait", 3*time.Second, "how long to wait for the hub to refuse the subscribe or publish")
	if err := flags.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return exitServed
		}
		return exitUsage
	}
	usage := func(message string) int {
		say(stderr, "natsprobe: %s\n", message)
		return exitUsage
	}
	switch {
	case *servers == "":
		return usage("--servers is required")
	case (*subscribe == "") == (*publish == ""):
		return usage("name one of --subscribe and --publish")
	case countSet(*tokenFile != "", *googleAudience != "", *none) > 1:
		return usage("name at most one of --service-token-file, --service-google-audience and --no-credential")
	case *wait <= 0:
		return usage("--wait must be positive")
	}

	listed := strings.Split(*servers, ",")
	urls, position, why := natsurl.Check(listed)
	if why != "" {
		say(stderr, "natsprobe: --servers: NATS server URL %d of %d cannot be read: %s\n", position, len(listed), why)
		return exitUsage
	}
	option, name, err := credential(c, getenv, *tokenFile, *googleAudience, *none)
	if err != nil {
		say(stderr, "natsprobe: %v\n", err)
		return exitFailed
	}
	refusals := make(chan error, 8)
	nc, err := nats.Connect(strings.Join(urls, ","), option, nats.Name("natsprobe"), nats.Timeout(connectTimeout), nats.NoReconnect(),
		nats.ErrorHandler(func(_ *nats.Conn, _ *nats.Subscription, err error) {
			select {
			case refusals <- err:
			default:
			}
		}))
	if err != nil {
		if errors.Is(err, nats.ErrAuthorization) {
			say(stdout, "not admitted: %s\n", serverText(err))
			return exitNotAdmitted
		}
		if errors.Is(err, cipherclient.ErrNoNonce) {
			say(stderr, "natsprobe: %v; name the credential it does take: --no-credential, --service-token-file or --service-google-audience\n", err)
			return exitFailed
		}
		say(stderr, "natsprobe: connect: %s (tried the %d servers --servers names)\n", natsconn.ConnectionClass(err), len(urls))
		return exitFailed
	}
	defer nc.Close()
	say(stdout, "connected as %s\n", name)

	subject := *subscribe
	if subject != "" {
		_, err = nc.SubscribeSync(subject)
	} else {
		subject = *publish
		err = nc.Publish(subject, []byte("natsprobe"))
	}
	if err == nil {
		err = nc.Flush()
	}
	if err != nil {
		say(stderr, "natsprobe: %s\n", natsconn.ConnectionClass(err))
		return exitFailed
	}
	if flushed != nil {
		flushed(nc.LastError())
	}
	select {
	case refused := <-refusals:
		say(stdout, "refused: %s\n", serverText(refused))
		return exitRefused
	case <-c.After(*wait):
		say(stdout, "served %s\n", subject)
		return exitServed
	}
}

func say(w io.Writer, format string, args ...any) {
	_, _ = fmt.Fprintf(w, format, args...)
}

func credential(c clock.Clock, getenv func(string) string, tokenFile, googleAudience string, none bool) (nats.Option, string, error) {
	if none {
		return func(*nats.Options) error { return nil }, "no credential", nil
	}
	if tokenFile != "" || googleAudience != "" {
		reader := natscred.ServiceFile(tokenFile, "--service-token-file")
		if googleAudience != "" {
			reader = natscred.ServiceGoogle(googleAudience, "--service-google-audience")
		}
		token, err := reader.Read()
		if err != nil {
			return nil, "", err
		}
		account, err := natscred.Identity(token)
		if err != nil {
			return nil, "", err
		}
		option, _ := natscred.Service(reader)
		return option, "service " + account, nil
	}
	subject, err := cipherclient.MachineIdentity(getenv)
	if err != nil {
		return nil, "", err
	}
	if subject == nil {
		return nil, "", fmt.Errorf("%s names no identity, so this machine has no broker token to connect as a session with; name a service token or --no-credential instead", cipherclient.IdentityVar)
	}
	session := cipherclient.TradeSession(getenv, "")
	if session == "" {
		return nil, "", fmt.Errorf("%s names no session to connect as", cipherclient.SessionVar)
	}
	projects, err := cipherclient.TradeProjects(getenv)
	if err != nil {
		return nil, "", err
	}
	key, err := cipherclient.MachineKey(getenv)
	if err != nil {
		return nil, "", err
	}
	client, err := cipherclient.New(cipherclient.Config{
		BrokerURL: cipheraddr.New(getenv(cipherclient.BrokerURLVar)), Key: key, Subject: subject, Session: session,
		Projects: projects, NoLauncherCredential: true, HTTP: cipherclient.HTTPClient(), Now: c.Now,
	})
	if err != nil {
		return nil, "", err
	}
	ctx, cancel := context.WithTimeout(context.Background(), connectTimeout)
	defer cancel()
	if _, err := client.Token(ctx); err != nil {
		return nil, "", fmt.Errorf("trade for session %s: %w", session, err)
	}
	option, _ := natscred.Session(client)
	return option, "session/" + session, nil
}

func countSet(set ...bool) int {
	count := 0
	for _, each := range set {
		if each {
			count++
		}
	}
	return count
}

func serverText(err error) string {
	text := strings.TrimPrefix(err.Error(), "nats: ")
	text = strings.TrimPrefix(text, "permissions violation: ")
	return strings.Trim(text, "'")
}
