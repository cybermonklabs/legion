package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"strings"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/cipheraddr"
	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/internal/cipherclient"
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
	exitErrorReply  = 5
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
	request := flags.String("request", "", "the subject to send a request to, printing its reply")
	data := flags.String("data", "", "the body of the --request")
	inboxPrefix := flags.String("inbox-prefix", "", "the prefix of the inbox that a reply comes to, for a grant that subscribes only its own inbox")
	tokenFile := flags.String("service-token-file", "", "connect as a service presenting the platform token in this file")
	googleAudience := flags.String("service-google-audience", "", "connect as a service presenting this VM's Google identity token for this audience")
	none := flags.Bool("no-credential", false, "connect presenting no credential")
	wait := flags.Duration("wait", 3*time.Second, "how long to wait for refusal (zero checks a subscription at its flush reply)")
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
	case countSet(*subscribe != "", *publish != "", *request != "") != 1:
		return usage("name one of --subscribe, --publish and --request")
	case *data != "" && *request == "":
		return usage("--data goes with --request")
	case countSet(*tokenFile != "", *googleAudience != "", *none) > 1:
		return usage("name at most one of --service-token-file, --service-google-audience and --no-credential")
	case *wait < 0 || *wait == 0 && *subscribe == "":
		return usage("--wait must be positive, or zero with --subscribe")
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
	options := []nats.Option{option, nats.Name("natsprobe"), nats.Timeout(connectTimeout), nats.NoReconnect(),
		nats.ErrorHandler(func(_ *nats.Conn, _ *nats.Subscription, err error) {
			select {
			case refusals <- err:
			default:
			}
		})}
	if *inboxPrefix != "" {
		options = append(options, nats.CustomInboxPrefix(*inboxPrefix))
	}
	nc, err := natsconn.Connect(strings.Join(urls, ","), options...)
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
	if *request != "" {
		return ask(c, nc, *request, []byte(*data), *wait, refusals, stdout, stderr)
	}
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
	if flushed != nil || *wait == 0 {
		last := nc.LastError()
		if flushed != nil {
			flushed(last)
		}
		if *wait == 0 {
			// The NATS read loop records the subscription error before the PONG that ends Flush.
			if last == nil {
				say(stdout, "served %s\n", subject)
				return exitServed
			}
			if reason := serverText(last); strings.HasPrefix(reason, "Permissions Violation for Subscription to ") {
				say(stdout, "refused: %s\n", reason)
				return exitRefused
			}
			say(stderr, "natsprobe: %s\n", natsconn.ConnectionClass(last))
			return exitFailed
		}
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

// ask sends one request and prints its reply. A publish or subscribe the hub refuses ends it as a
// refusal, and a refused inbox ends it before the request goes out; no reply within wait ends it as
// a failure. A reply that is a JetStream API error, such as 404 for a message that is not stored,
// ends it with exitErrorReply, so a runbook that reads the exit code does not take the error for the
// message.
func ask(c clock.Clock, nc *nats.Conn, subject string, data []byte, wait time.Duration, refusals <-chan error, stdout, stderr io.Writer) int {
	inbox := nc.NewInbox()
	sub, err := nc.SubscribeSync(inbox)
	if err == nil {
		// The hub refuses an inbox that the login may not hear after SubscribeSync returns. The NATS
		// read loop records that refusal before the PONG that ends Flush, so the request goes out only
		// when the inbox stands: otherwise the hub would carry it out and answer on an inbox that
		// another login of the account may hear.
		err = nc.Flush()
	}
	if err == nil {
		if last := nc.LastError(); last != nil {
			if reason := serverText(last); strings.HasPrefix(reason, "Permissions Violation for Subscription to ") {
				say(stdout, "refused: %s\n", reason)
				return exitRefused
			}
		}
		err = nc.PublishRequest(subject, inbox, data)
	}
	if err == nil {
		err = nc.Flush()
	}
	if err != nil {
		say(stderr, "natsprobe: %s\n", natsconn.ConnectionClass(err))
		return exitFailed
	}
	replies := make(chan *nats.Msg, 1)
	go func() {
		if reply, err := sub.NextMsg(wait); err == nil {
			replies <- reply
		}
	}()
	select {
	case refused := <-refusals:
		say(stdout, "refused: %s\n", serverText(refused))
		return exitRefused
	case reply := <-replies:
		say(stdout, "reply to %s: %s\n", subject, reply.Data)
		if failure := jetStreamError(reply.Data); failure != "" {
			say(stderr, "natsprobe: %s answered with an error: %s\n", subject, failure)
			return exitErrorReply
		}
		return exitServed
	case <-c.After(wait):
		say(stdout, "no reply to %s within %s\n", subject, wait)
		return exitFailed
	}
}

// jetStreamError is the error of a JetStream API reply, as "<code> (<err_code>): <description>", or ""
// when the reply holds none.
func jetStreamError(reply []byte) string {
	var answer struct {
		Error *struct {
			Code        int    `json:"code"`
			ErrCode     int    `json:"err_code"`
			Description string `json:"description"`
		} `json:"error"`
	}
	if json.Unmarshal(reply, &answer) != nil || answer.Error == nil {
		return ""
	}
	return fmt.Sprintf("%d (%d): %s", answer.Error.Code, answer.Error.ErrCode, answer.Error.Description)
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
