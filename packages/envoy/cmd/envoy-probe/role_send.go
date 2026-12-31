package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"log/slog"
	"strings"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/micro"

	"github.com/cybermonklabs/legion/packages/envoy/cipheraddr"
	"github.com/cybermonklabs/legion/packages/envoy/clock"
	"github.com/cybermonklabs/legion/packages/envoy/cmd/envoy-probe/probe"
	"github.com/cybermonklabs/legion/packages/envoy/internal/bus"
	"github.com/cybermonklabs/legion/packages/envoy/internal/cipherclient"
	"github.com/cybermonklabs/legion/packages/envoy/internal/contracts"
	"github.com/cybermonklabs/legion/packages/envoy/internal/id"
	"github.com/cybermonklabs/legion/packages/envoy/internal/roles"
	"github.com/cybermonklabs/legion/packages/envoy/listenerwire/native"
	"github.com/cybermonklabs/legion/packages/envoy/natscred"
	"github.com/cybermonklabs/legion/packages/envoy/natsurl"
)

const (
	exitTaken      = 0
	exitNotSent    = 2
	exitNotTaken   = 3
	exitUnanswered = 4
)

const (
	roleSendCommand = "role-send"
	roleSendWait    = native.RolePassWait + 3*time.Second
	signInWait      = 20 * time.Second
	testSendText    = "This is a test send of envoy-probe role-send. Nothing needs to be done."
	outcomeError    = "error"
)

const roleSendUsage = `Usage: envoy-probe role-send --project PROJECT --role ROLE [--text TEXT] [--id ID]

Sends one message to a role through the role service, as the session that this environment signs in,
and prints the service's answer as one JSON object on standard output.

  --project  the project of the role, or _ for a role of no project
  --role     the role, as its topic names it after the project
  --text     the message; without it, a text that says that this is a test send
  --id       the publication_id of an earlier send, to make the same send again; without it, a new one

It reads NATS_URLS, and the session's AGENT_SECRETS_URL, AGENT_SECRETS_MACHINE_IDENTITY,
AGENT_SECRETS_SESSION and the variables that its identity needs.

Exit codes:
  0  delivered or stored
  2  nothing was sent: a wrong argument or setting, this help, no sign-in, or no right to send
  3  the role service answered something else: refused, unavailable or an error
  4  no answer came: no hub, no role service there, or the wait ended
`

type roleMessage struct {
	project, role, text, id string
}

type roleSendResult struct {
	PublicationID string `json:"publication_id"`
	Outcome       string `json:"outcome"`
	Reason        string `json:"reason"`
	EventID       string `json:"event_id"`
	Holder        string `json:"holder,omitempty"`
}

func roleSend(c clock.Clock, args []string, lookup func(string) (string, bool), stdout, stderr io.Writer) int {
	say := func(format string, args ...any) { fmt.Fprintf(stderr, "envoy-probe role-send: "+format+"\n", args...) }
	message, err := readRoleMessage(args, stderr)
	if errors.Is(err, flag.ErrHelp) {
		return exitNotSent
	}
	if err != nil {
		say("%v", err)
		return exitNotSent
	}
	sender, err := signInRoleSender(lookup)
	if err != nil {
		say("%v", err)
		return exitNotSent
	}
	request, err := sender.request(message)
	if err != nil {
		say("the message cannot be sent: %v", err)
		return exitNotSent
	}
	say("sending %s as session %s", message.id, sender.session)
	result, code, why := sender.send(c, request, lookup, slog.New(slog.NewTextHandler(stderr, nil)))
	if why != "" {
		say("%s", why)
	}
	result.PublicationID = message.id
	if err := json.NewEncoder(stdout).Encode(result); err != nil {
		say("write the answer: %v", err)
	}
	return code
}

func readRoleMessage(args []string, stderr io.Writer) (roleMessage, error) {
	var message roleMessage
	flags := flag.NewFlagSet(roleSendCommand, flag.ContinueOnError)
	flags.SetOutput(io.Discard)
	flags.StringVar(&message.project, "project", "", "")
	flags.StringVar(&message.role, "role", "", "")
	flags.StringVar(&message.text, "text", testSendText, "")
	flags.StringVar(&message.id, "id", "", "")
	if err := flags.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			fmt.Fprint(stderr, roleSendUsage)
		}
		return roleMessage{}, err
	}
	emptyID := false
	flags.Visit(func(set *flag.Flag) { emptyID = emptyID || set.Name == "id" && message.id == "" })
	switch {
	case flags.NArg() > 0:
		return roleMessage{}, fmt.Errorf("unexpected argument %q", flags.Arg(0))
	case message.project == "":
		return roleMessage{}, errors.New("--project is required: the project of the role, or _ for a role of no project")
	case !roles.Valid(message.role):
		return roleMessage{}, fmt.Errorf("--role is required: a role as its topic names it after the project, %s", roles.PatternString)
	case strings.TrimSpace(message.text) == "":
		return roleMessage{}, errors.New("--text holds no text")
	case emptyID:
		return roleMessage{}, errors.New("--id is empty: name the publication_id of the send to repeat, or leave --id out for a new message")
	}
	if _, err := contracts.ClaimProject(message.role, message.project); err != nil {
		return roleMessage{}, err
	}
	if message.id == "" {
		message.id = bus.PublishDedupePrefix + id.New()
	}
	return message, nil
}

type roleSender struct {
	session   string
	urls      []string
	client    *cipherclient.Client
	authority native.TokenAnswer
	subject   string
	replies   string
}

func signInRoleSender(lookup func(string) (string, bool)) (*roleSender, error) {
	getenv := func(name string) string { value, _ := lookup(name); return value }
	urls, position, reason := natsurl.Check(strings.Split(getenv(probe.NATSURLsSetting), ","))
	switch {
	case reason != "":
		return nil, fmt.Errorf("%s entry %d: %s", probe.NATSURLsSetting, position, reason)
	case len(urls) == 0:
		return nil, fmt.Errorf("%s is required: the hub's NATS URLs, comma separated", probe.NATSURLsSetting)
	}
	identity, err := cipherclient.MachineIdentity(getenv)
	if err != nil {
		return nil, err
	}
	if identity == nil {
		return nil, fmt.Errorf("%s names no identity, so there is no session to send as: run this with a session's own environment", cipherclient.IdentityVar)
	}
	sender := &roleSender{urls: urls, session: cipherclient.TradeSession(getenv, "")}
	if sender.session == "" {
		return nil, fmt.Errorf("%s names no session to send as", cipherclient.SessionVar)
	}
	projects, err := cipherclient.TradeProjects(getenv)
	if err != nil {
		return nil, err
	}
	key, err := cipherclient.MachineKey(getenv)
	if err != nil {
		return nil, err
	}
	sender.client, err = cipherclient.New(cipherclient.Config{
		BrokerURL: cipheraddr.New(getenv(cipherclient.BrokerURLVar)), Key: key, Subject: identity, Session: sender.session,
		Projects: projects, NoLauncherCredential: true, HTTP: cipherclient.HTTPClient(),
	})
	if err != nil {
		return nil, err
	}
	ctx, cancel := context.WithTimeout(context.Background(), signInWait)
	defer cancel()
	token, err := sender.client.Token(ctx)
	if err != nil {
		return nil, fmt.Errorf("sign in as session %s: %w", sender.session, err)
	}
	if err := sender.address(token); err != nil {
		return nil, fmt.Errorf("session %s cannot send to a role: %w", sender.session, err)
	}
	return sender, nil
}

func (s *roleSender) address(token *cipherclient.Token) error {
	var err error
	if s.authority, err = token.Authority(); err != nil {
		if errors.Is(err, cipherclient.ErrNoAuthority) {
			return fmt.Errorf("%w: upgrade the auth service", err)
		}
		return err
	}
	if !s.authority.MaySend() {
		return errors.New("its token gives no right to send")
	}
	contextID, err := s.authority.ContextID(s.session)
	if err != nil {
		return err
	}
	if s.subject, err = native.RoleSendSubject(native.RoleCallerSession, s.session, contextID); err != nil {
		return err
	}
	s.replies, err = native.RoleServiceReplyPrefix(native.RoleCallerSession, s.session, contextID)
	return err
}

func (s *roleSender) request(message roleMessage) ([]byte, error) {
	envelope, err := json.Marshal(contracts.MessageEnvelope(contracts.Message{SourceSession: s.session, Text: message.text},
		contracts.RoleSubject(message.project, message.role), message.id))
	if err != nil {
		return nil, err
	}
	request := native.RoleSendRequest{
		PublicationID: message.id, Role: message.role, Project: message.project, Envelope: envelope,
		DeliveryMode: native.RoleDeliveryOrdinary, Authority: native.RoleRequestAuthority{Scope: &s.authority},
	}
	if message.project != contracts.NoProject {
		request.Projects = []string{message.project}
	}
	return native.EncodeRoleSendRequest(request)
}

func (s *roleSender) send(c clock.Clock, request []byte, lookup func(string) (string, bool), logger *slog.Logger) (roleSendResult, int, string) {
	credential, _ := natscred.Session(s.client)
	conn, err := bus.Dial("envoy-probe-role-send", s.urls, lookup, bus.WithCredential(credential, nil), bus.WithInboxPrefix(s.replies), bus.WithLogger(logger))
	switch {
	case errors.Is(err, nats.ErrAuthorization):
		return roleSendResult{}, exitNotSent, fmt.Sprintf("the hub refused the sign-in of session %s", s.session)
	case err != nil:
		return roleSendResult{}, exitUnanswered, fmt.Sprintf("no answer: the hub cannot be reached: %v", err)
	}
	defer conn.Close()
	ctx, cancel := clock.WithShownTimeout(c, context.Background(), roleSendWait)
	defer cancel()
	reply, err := ask(ctx, conn, s.subject, request)
	switch {
	case errors.Is(err, nats.ErrPermissionViolation):
		return roleSendResult{}, exitNotSent, fmt.Sprintf("the hub does not let session %s send to a role: upgrade the auth service that it asks, or read there why (%v)", s.session, err)
	case errors.Is(err, nats.ErrMaxPayload):
		return roleSendResult{}, exitNotSent, "the text is longer than the hub takes"
	case errors.Is(err, nats.ErrNoResponders):
		return roleSendResult{}, exitUnanswered, "no answer: there is no role service on this hub. Nothing was stored"
	case err != nil:
		return roleSendResult{}, exitUnanswered, fmt.Sprintf("no answer within %s: %v. The message may be stored: send it again with the same --id", roleSendWait, err)
	}
	return readRoleSendAnswer(reply)
}

func ask(ctx context.Context, conn *nats.Conn, subject string, request []byte) (*nats.Msg, error) {
	inbox := conn.NewInbox()
	replies, err := conn.SubscribeSync(inbox)
	if err != nil {
		return nil, err
	}
	if err := conn.PublishRequest(subject, inbox, request); err != nil {
		return nil, err
	}
	if err := conn.FlushWithContext(ctx); err != nil {
		return nil, err
	}
	if refused := conn.LastError(); errors.Is(refused, nats.ErrPermissionViolation) {
		return nil, refused
	}
	return replies.NextMsgWithContext(ctx)
}

func readRoleSendAnswer(reply *nats.Msg) (roleSendResult, int, string) {
	if status := reply.Header.Get(micro.ErrorCodeHeader); status != "" {
		return roleSendResult{Outcome: outcomeError, Reason: status + " " + reply.Header.Get(micro.ErrorHeader)}, exitNotTaken, ""
	}
	answer, err := native.DecodeRoleSendAnswer(reply.Data)
	if err != nil {
		return roleSendResult{Outcome: outcomeError, Reason: err.Error()}, exitNotTaken, "the role service's answer cannot be read. The message may be stored: send it again with the same --id"
	}
	result := roleSendResult{Outcome: answer.Outcome, Reason: answer.Reason, EventID: answer.EventID}
	if answer.Holder != nil {
		result.Holder = answer.Holder.Session
	}
	switch answer.Outcome {
	case native.RoleSendOutcomeDelivered, native.RoleSendOutcomeStored:
		return result, exitTaken, ""
	case native.RoleSendOutcomeUnavailable:
		return result, exitNotTaken, fmt.Sprintf("send it again with the same --id after %s", time.Duration(answer.RetryAfterMS)*time.Millisecond)
	}
	return result, exitNotTaken, ""
}
