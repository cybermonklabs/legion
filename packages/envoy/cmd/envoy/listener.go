package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/sjawhar/envoy/internal/cipherclient"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/listenerclient"
	"github.com/sjawhar/envoy/listenerwire"
)

const (
	sendTries    = 3
	sendTryLimit = 10 * time.Second
	stoppedFor   = "Envoy keeps the message for it for up to 72 hours"
)

// at returns Envoy's listener as this agent's session sees it, and that session.
func (e *envoy) at(ctx context.Context) (*listenerclient.Client, string, error) {
	session, _, err := e.own(ctx)
	if err != nil {
		return nil, "", err
	}
	if e.listener == "" {
		return nil, "", errors.New("ENVOY_URL is not set, so there is no Envoy to ask")
	}
	transport, err := e.login(session.Session)
	if err != nil {
		return nil, "", err
	}
	return &listenerclient.Client{URL: e.listener, HTTP: &http.Client{Transport: transport, Timeout: callLimit, CheckRedirect: noRedirect}}, session.Session, nil
}

// noRedirect keeps the agent's login from a host that an answer names.
func noRedirect(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }

// refusal says what Envoy answered in its own words.
func refusal(err error) error {
	var refused *listenerclient.Refusal
	if !errors.As(err, &refused) {
		return err
	}
	var answer struct {
		Error string `json:"error"`
	}
	if json.Unmarshal(refused.Body, &answer) != nil || answer.Error == "" {
		return err
	}
	return fmt.Errorf("refused by Envoy: %s (status %d)", answer.Error, refused.Status)
}

func (e *envoy) fetch(ctx context.Context, path string, into any) ([]byte, error) {
	client, _, err := e.at(ctx)
	if err != nil {
		return nil, err
	}
	var raw json.RawMessage
	if _, err := client.Call(ctx, http.MethodGet, path, nil, &raw); err != nil {
		return nil, err
	}
	return raw, json.Unmarshal(raw, into)
}

func clockTime(ms int64) string { return time.UnixMilli(ms).UTC().Format(time.RFC3339) }

func sessionLine(lines *strings.Builder, s listenerwire.SessionInfo) {
	fmt.Fprintf(lines, "%s  %s  last seen %s  %q  in %s on %s", s.SessionID, s.State, clockTime(s.LastSeen), s.Title, s.Dir, s.MachineID)
	if len(s.Roles) > 0 {
		fmt.Fprintf(lines, "  roles: %s", strings.Join(s.Roles, ", "))
	}
	lines.WriteString("\n")
}

func sessionList(flags *flag.FlagSet) func(context.Context, *envoy, []string) error {
	var query listenerwire.SessionsQuery
	flags.StringVar(&query.Machine, "machine", "", "Only sessions on this `machine`")
	flags.StringVar(&query.Dir, "dir", "", "Only sessions whose directory has this `text`")
	flags.StringVar(&query.Title, "title", "", "Only sessions whose title has this `text`")
	flags.IntVar(&query.Limit, "limit", 100, "At most this `number` of sessions, from 1 to 1000")
	subagents := flags.Bool("subagents", false, "Also the subagents of a session")
	return func(ctx context.Context, e *envoy, named []string) error {
		if err := none(named); err != nil {
			return err
		}
		if query.Limit < 1 || query.Limit > 1000 {
			return usage("--limit takes a number from 1 to 1000")
		}
		query.IncludeUnresponsive, query.OmitSubagents = true, !*subagents
		var sessions []listenerwire.SessionInfo
		raw, err := e.fetch(ctx, "/v1/sessions?"+query.Values().Encode(), &sessions)
		if err != nil {
			return refusal(err)
		}
		var lines strings.Builder
		for _, s := range sessions {
			sessionLine(&lines, s)
		}
		switch len(sessions) {
		case 0:
			lines.WriteString("No session matches.\n")
		case query.Limit:
			fmt.Fprintf(&lines, "Only %d are shown. Narrow the search, or raise --limit.\n", query.Limit)
		}
		return e.print(raw, &lines)
	}
}

func sessionView(flags *flag.FlagSet) func(context.Context, *envoy, []string) error {
	self := flags.Bool("self", false, "This agent's own session, which is its address for other agents")
	return func(ctx context.Context, e *envoy, named []string) error {
		var lines strings.Builder
		if *self {
			if err := none(named); err != nil {
				return err
			}
			own, raw, err := e.own(ctx)
			if err != nil {
				return err
			}
			fmt.Fprintf(&lines, "session: %s\ntitle: %s\ndirectory: %s\nmachine: %s\nconnected: %t\n", own.Session, own.Title, own.Dir, own.MachineID, own.Connected)
			if own.Role != "" {
				fmt.Fprintf(&lines, "role: %s\n", own.Role)
			}
			for _, topic := range own.Topics {
				fmt.Fprintf(&lines, "topic: %s\n", topic.Topic)
			}
			troubles(&lines, own.Refused, own.RegistrationError)
			return e.print(raw, &lines)
		}
		session, err := one(named, "session, or use --self")
		if err != nil {
			return err
		}
		query := listenerwire.SessionsQuery{IDs: []string{session}, IncludeUnresponsive: true}
		var found []listenerwire.SessionInfo
		raw, err := e.fetch(ctx, "/v1/sessions?"+query.Values().Encode(), &found)
		if err != nil {
			return refusal(err)
		}
		if len(found) == 0 {
			return fmt.Errorf("no live session %s is at Envoy", session)
		}
		sessionLine(&lines, found[0])
		each(&lines, "topic: ", found[0].Topics)
		return e.print(raw, &lines)
	}
}

func roleView(*flag.FlagSet) func(context.Context, *envoy, []string) error {
	return func(ctx context.Context, e *envoy, named []string) error {
		role, err := one(named, "role")
		if err != nil {
			return err
		}
		var holder listenerwire.RoleHolder
		raw, err := e.fetch(ctx, "/v1/roles/"+url.PathEscape(role)+"?include=unresponsive", &holder)
		var refused *listenerclient.Refusal
		if errors.As(err, &refused) && refused.Status == http.StatusNotFound {
			return fmt.Errorf("nobody live holds the role %s: %w", role, refusal(err))
		}
		if err != nil {
			return refusal(err)
		}
		var lines strings.Builder
		fmt.Fprintf(&lines, "%s is held by %s (%s), %q in %s on %s\n", role, holder.Holder, holder.HolderState, holder.Title, holder.Dir, holder.MachineID)
		return e.print(raw, &lines)
	}
}

type message struct {
	file, key, inReplyTo, supersedes, urgency, expectsReply string
	expiresAt                                               int64
}

func messageFlags(flags *flag.FlagSet) *message {
	m := new(message)
	flags.StringVar(&m.file, "message-file", "", "Read the message from this `path`, or from stdin with -")
	flags.StringVar(&m.inReplyTo, "in-reply-to", "", "The `ID` of the message that this one answers")
	flags.StringVar(&m.supersedes, "supersedes", "", "The `ID` of an earlier message that this one replaces")
	flags.StringVar(&m.urgency, "urgency", "", "`low`, med, high or blocking")
	flags.StringVar(&m.expectsReply, "expects-reply", "", "`false`, optional or required")
	flags.Int64Var(&m.expiresAt, "expires-at", 0, "When the message ends, in `milliseconds` since 1970")
	flags.StringVar(&m.key, "idempotency-key", "", "The `key` of an earlier try of this same message")
	return m
}

func (m *message) sent(lines *strings.Builder, id, to string, duplicate bool) {
	if duplicate && m.key != "" {
		fmt.Fprintf(lines, "Envoy already had message %s to %s under this key, and sent nothing new. A new text needs a new key.\n", id, to)
		return
	}
	fmt.Fprintf(lines, "Sent message %s to %s.\n", id, to)
}

var keyPattern = regexp.MustCompile(contracts.IdempotencyKeyPattern)

func (m *message) body(e *envoy) (listenerwire.MessageBody, error) {
	body := listenerwire.MessageBody{Source: "agent", IdempotencyKey: m.key}
	given := func(value string) *string {
		if value == "" {
			return nil
		}
		return &value
	}
	switch {
	case m.file == "":
		return body, usage("give the message with --message-file PATH, or --message-file - for stdin")
	case m.urgency != "" && !slices.Contains([]string{"low", "med", "high", "blocking"}, m.urgency):
		return body, usage("--urgency takes low, med, high or blocking")
	case m.expectsReply != "" && !slices.Contains([]string{"false", "optional", "required"}, m.expectsReply):
		return body, usage("--expects-reply takes false, optional or required")
	case m.key == "":
		body.IdempotencyKey = uuid.NewString()
	case !keyPattern.MatchString(m.key):
		return body, usage("--idempotency-key must match %s", contracts.IdempotencyKeyPattern)
	}
	read := func() ([]byte, error) { return os.ReadFile(m.file) }
	if m.file == "-" {
		read = func() ([]byte, error) { return io.ReadAll(e.in) }
	}
	text, err := read()
	if err != nil {
		return body, usage("the message cannot be read: %v", err)
	}
	if strings.TrimSpace(string(text)) == "" {
		return body, usage("the message is empty")
	}
	body.Message = string(text)
	body.InReplyTo, body.Supersedes, body.Urgency = given(m.inReplyTo), given(m.supersedes), given(m.urgency)
	if m.expectsReply != "" {
		body.ExpectsReply = json.RawMessage(strconv.Quote(m.expectsReply))
		if m.expectsReply == "false" {
			body.ExpectsReply = json.RawMessage("false")
		}
	}
	if m.expiresAt != 0 {
		body.ExpiresAt = &m.expiresAt
	}
	return body, nil
}

var nothingStored = []string{
	listenerwire.CodeStreamFull, listenerwire.CodeNotSent, listenerwire.CodeBusUnanswered, listenerwire.CodeListenerStopping,
	listenerwire.CodeServiceStarting, listenerwire.CodeRolePassBusy, listenerwire.CodeRolePassUnavailable, listenerwire.CodeRoleViewNotReady,
	listenerwire.CodeRefilling, listenerwire.CodePrivateProjectsUnknown, listenerwire.CodeRepositoriesUnknown, listenerwire.CodeIdentityUnchecked,
	listenerwire.CodeBrokerUnreachable, listenerwire.CodeTokenUnchecked,
}

var storeUnknown = []string{listenerwire.CodeMaybeStored, listenerwire.CodeStoredCopyUnread, listenerwire.CodeStoreConflict}

type failedTry struct{ refused, mayBeStored, passes bool }

func judge(err error) failedTry {
	if cipherclient.IsFinalRefusal(err) {
		return failedTry{refused: true}
	}
	var refused *listenerclient.Refusal
	if !errors.As(err, &refused) {
		var login *cipherclient.RefusedError
		var outage *cipherclient.UnavailableError
		var network *net.OpError
		neverLeft := errors.As(err, &login) || errors.As(err, &outage) || errors.As(err, &network) && network.Op == "dial"
		return failedTry{mayBeStored: !neverLeft, passes: true}
	}
	var answer struct {
		Code   string `json:"code"`
		Reason string `json:"reason"`
	}
	_ = json.Unmarshal(refused.Body, &answer)
	switch {
	case refused.Status < http.StatusInternalServerError && refused.Status != http.StatusRequestTimeout:
		return failedTry{refused: true}
	case slices.Contains(nothingStored, answer.Code), refused.Status == http.StatusGatewayTimeout && answer.Reason == "delivery_failed":
		return failedTry{passes: true}
	}
	return failedTry{mayBeStored: true, passes: slices.Contains(storeUnknown, answer.Code) ||
		answer.Code == "" && refused.Status != http.StatusInternalServerError}
}

// post sends a message. Its key makes a second try the same message, so a try without an answer goes again. A refusal
// of a later try does not say that the message of an earlier one did not go.
func (e *envoy) post(ctx context.Context, client *listenerclient.Client, path, key string, request, into any) ([]byte, error) {
	began, pause, mayBeStored := time.Now(), e.pause, false
	for try := 1; ; try++ {
		var raw json.RawMessage
		called, cancel := context.WithTimeout(ctx, sendTryLimit)
		_, err := client.Call(called, http.MethodPost, path, request, &raw)
		cancel()
		if err == nil {
			return raw, json.Unmarshal(raw, into)
		}
		end := judge(err)
		mayBeStored = mayBeStored || end.mayBeStored
		fits := time.Since(began)+pause+sendTryLimit <= e.sendWait
		switch {
		case !end.refused && (try < sendTries || end.passes && fits):
			time.Sleep(pause)
			pause = min(2*pause, 5*e.pause)
		case mayBeStored:
			return nil, &unsureError{fmt.Sprintf("the message may have been sent, and nobody knows: %v\nRun the same command again with --idempotency-key %s: then it goes once.", refusal(err), key)}
		case end.refused:
			return nil, refusal(err)
		default:
			return nil, fmt.Errorf("not sent: Envoy stored nothing in %d tries over %s, and none of them arrives later: %w", try, time.Since(began).Round(time.Second), refusal(err))
		}
	}
}

func sessionSend(flags *flag.FlagSet) func(context.Context, *envoy, []string) error {
	m := messageFlags(flags)
	return func(ctx context.Context, e *envoy, named []string) error {
		target, err := one(named, "session")
		if err != nil {
			return err
		}
		body, err := m.body(e)
		if err != nil {
			return err
		}
		client, own, err := e.at(ctx)
		if err != nil {
			return err
		}
		body.SourceSession = own
		var answer listenerwire.SendResponse
		raw, err := e.post(ctx, client, "/v1/messages/send", body.IdempotencyKey, listenerwire.SendRequest{MessageBody: body, TargetSession: target}, &answer)
		if err != nil {
			return err
		}
		if answer.Recipient == "" {
			answer.Recipient = target
		}
		var lines strings.Builder
		m.sent(&lines, answer.EventID, answer.Recipient, answer.Duplicate)
		switch answer.State {
		case "stopped":
			lines.WriteString("The session is not connected now. " + stoppedFor + ".\n")
		case "no_receiver":
			lines.WriteString("The session takes no messages into its conversation now. " + stoppedFor + ".\n")
		default:
			if answer.RecipientState != "" && answer.RecipientState != "live" {
				fmt.Fprintf(&lines, "The session is %s: it may answer late.\n", answer.RecipientState)
			}
		}
		return e.print(raw, &lines)
	}
}

func topicPublish(flags *flag.FlagSet) func(context.Context, *envoy, []string) error {
	m := messageFlags(flags)
	keep := flags.String("keep", "", "`true` or false: whether Envoy keeps the message for a role without a live holder")
	return func(ctx context.Context, e *envoy, named []string) error {
		topic, err := one(named, "topic")
		if err != nil {
			return err
		}
		body, err := m.body(e)
		if err != nil {
			return err
		}
		request := listenerwire.PublishRequest{Topic: topic}
		if *keep != "" {
			kept, err := strconv.ParseBool(*keep)
			if err != nil {
				return usage("--keep takes true or false")
			}
			request.Keep = &kept
		}
		client, own, err := e.at(ctx)
		if err != nil {
			return err
		}
		body.SourceSession = own
		request.MessageBody = body
		var answer listenerwire.PublishResponse
		raw, err := e.post(ctx, client, "/v1/messages/publish", body.IdempotencyKey, request, &answer)
		if err != nil {
			return err
		}
		var lines strings.Builder
		m.sent(&lines, answer.EventID, topic, answer.Duplicate)
		switch {
		case answer.Kept:
			fmt.Fprintf(&lines, "Nobody live holds the role. Envoy keeps the message until %s.\n", clockTime(answer.KeptUntil))
		case answer.Holder != "":
			fmt.Fprintf(&lines, "The role is held by %s (%s).\n", answer.Holder, answer.HolderState)
		case answer.RecipientsConnected != nil && answer.Recipients != nil:
			fmt.Fprintf(&lines, "%d other sessions follow the topic, %d of them connected.\n", *answer.Recipients, *answer.RecipientsConnected)
		}
		each(&lines, "Warning: ", answer.Warnings)
		return e.print(raw, &lines)
	}
}
