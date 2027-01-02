package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"net"
	"net/http"
	"strings"
	"time"
)

const callLimit = 60 * time.Second

type topicRefusal struct {
	Topic  string `json:"topic"`
	Reason string `json:"reason"`
}

type ownSession struct {
	Session   string `json:"session"`
	Title     string `json:"title"`
	MachineID string `json:"machine_id"`
	Dir       string `json:"dir"`
	Role      string `json:"role"`
	Connected bool   `json:"connected"`
	Topics    []struct {
		Topic  string `json:"topic"`
		Source string `json:"source"`
	} `json:"topics"`
	Refused           []topicRefusal `json:"refused"`
	RegistrationError string         `json:"registration_error"`
}

// ask puts one request to Envoy's program beside this agent. The program is away for a moment when it
// starts again, and each of its requests may come twice, so a request that got no answer goes again.
func (e *envoy) ask(ctx context.Context, method, path string, body, into any) ([]byte, error) {
	if e.socket == "" {
		return nil, errors.New("ENVOY_AGENT_SOCKET is not set, so Envoy's own program does not run beside this agent. Use the Envoy tools that the agent has")
	}
	sent := []byte(nil)
	if body != nil {
		var err error
		if sent, err = json.Marshal(body); err != nil {
			return nil, err
		}
	}
	client := &http.Client{Timeout: callLimit, Transport: &http.Transport{DisableKeepAlives: true, DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
		return new(net.Dialer).DialContext(ctx, "unix", e.socket)
	}}}
	for end := time.Now().Add(e.patience); ; {
		raw, status, err := roundTrip(ctx, client, method, "http://envoy"+path, sent)
		if err == nil && status == http.StatusOK {
			return raw, json.Unmarshal(raw, into)
		}
		if err == nil {
			var refused struct {
				Code string `json:"code"`
				Text string `json:"error"`
			}
			if json.Unmarshal(raw, &refused) != nil || refused.Text == "" {
				return nil, fmt.Errorf("the program beside this agent, envoy-agent, answered with status %d: %.300s", status, raw)
			}
			return nil, fmt.Errorf("%s (%s)", refused.Text, refused.Code)
		}
		if time.Now().After(end) || ctx.Err() != nil {
			return nil, fmt.Errorf("the program beside this agent, envoy-agent, does not answer: %w", err)
		}
		time.Sleep(e.pause / 4)
	}
}

func roundTrip(ctx context.Context, client *http.Client, method, address string, sent []byte) ([]byte, int, error) {
	request, err := http.NewRequestWithContext(ctx, method, address, bytes.NewReader(sent))
	if err != nil {
		return nil, 0, err
	}
	response, err := client.Do(request)
	if err != nil {
		return nil, 0, err
	}
	defer func() { _ = response.Body.Close() }()
	raw, err := io.ReadAll(response.Body)
	return raw, response.StatusCode, err
}

func (e *envoy) own(ctx context.Context) (ownSession, []byte, error) {
	var session ownSession
	raw, err := e.ask(ctx, http.MethodGet, "/session", nil, &session)
	if err == nil && session.Session == "" {
		err = errors.New("the program beside this agent, envoy-agent, names no session")
	}
	return session, raw, err
}

// print writes the answer as it came with --json, and else the lines.
func (e *envoy) print(raw []byte, lines *strings.Builder) error {
	text := lines.String()
	if e.json {
		text = strings.TrimRight(string(raw), "\n") + "\n"
	}
	_, err := io.WriteString(e.out, text)
	return err
}

func each(lines *strings.Builder, before string, values []string) {
	for _, value := range values {
		fmt.Fprintf(lines, "%s%s\n", before, value)
	}
}

func troubles(lines *strings.Builder, refused []topicRefusal, registration string) {
	for _, r := range refused {
		fmt.Fprintf(lines, "Envoy refuses %s: %s\n", r.Topic, r.Reason)
	}
	if registration != "" {
		fmt.Fprintf(lines, "Saved, and not at Envoy yet, which is tried again: %s\n", registration)
	}
}

func topicList(*flag.FlagSet) func(context.Context, *envoy, []string) error {
	return func(ctx context.Context, e *envoy, named []string) error {
		if err := none(named); err != nil {
			return err
		}
		session, raw, err := e.own(ctx)
		if err != nil {
			return err
		}
		var lines strings.Builder
		for _, topic := range session.Topics {
			lines.WriteString(topic.Topic + "\n")
		}
		troubles(&lines, session.Refused, session.RegistrationError)
		return e.print(raw, &lines)
	}
}

func topicFollow(*flag.FlagSet) func(context.Context, *envoy, []string) error {
	return func(ctx context.Context, e *envoy, named []string) error {
		topic, err := one(named, "topic")
		if err != nil {
			return err
		}
		var answer struct {
			Added, Already, Warnings []string
			Refused                  []topicRefusal
			RegistrationError        string `json:"registration_error"`
		}
		raw, err := e.ask(ctx, http.MethodPost, "/subscribe", map[string][]string{"topics": {topic}}, &answer)
		if err != nil {
			return err
		}
		var lines strings.Builder
		each(&lines, "Follows ", answer.Added)
		each(&lines, "Follows already ", answer.Already)
		each(&lines, "Warning: ", answer.Warnings)
		troubles(&lines, answer.Refused, answer.RegistrationError)
		if err := e.print(raw, &lines); err != nil || len(answer.Refused) == 0 {
			return err
		}
		return errors.New("the topic is not followed")
	}
}

func topicUnfollow(flags *flag.FlagSet) func(context.Context, *envoy, []string) error {
	all := flags.Bool("all", false, "Stop following every topic that this agent may leave")
	return func(ctx context.Context, e *envoy, named []string) error {
		topics := []string{}
		if *all {
			if err := none(named); err != nil {
				return err
			}
		} else {
			topic, err := one(named, "topic, or use --all")
			if err != nil {
				return err
			}
			topics = append(topics, topic)
		}
		var answer struct {
			Removed, Kept     []string
			RegistrationError string `json:"registration_error"`
		}
		raw, err := e.ask(ctx, http.MethodPost, "/unsubscribe", map[string][]string{"topics": topics}, &answer)
		if err != nil {
			return err
		}
		var lines strings.Builder
		each(&lines, "No longer follows ", answer.Removed)
		each(&lines, "Stays, for it belongs to the agent or its role: ", answer.Kept)
		if len(answer.Removed)+len(answer.Kept) == 0 {
			lines.WriteString("There was nothing to leave.\n")
		}
		troubles(&lines, nil, answer.RegistrationError)
		return e.print(raw, &lines)
	}
}

func roleClaim(*flag.FlagSet) func(context.Context, *envoy, []string) error {
	return func(ctx context.Context, e *envoy, named []string) error {
		role, err := one(named, "role")
		if err != nil {
			return err
		}
		var answer struct {
			Role, Released string
			Warnings       []string
		}
		raw, err := e.ask(ctx, http.MethodPost, "/role", map[string]string{"role": role}, &answer)
		if err != nil {
			return err
		}
		var lines strings.Builder
		fmt.Fprintf(&lines, "Has the role %s\n", answer.Role)
		if answer.Released != "" {
			fmt.Fprintf(&lines, "Gave back the role %s\n", answer.Released)
		}
		each(&lines, "Warning: ", answer.Warnings)
		return e.print(raw, &lines)
	}
}

func inboxView(flags *flag.FlagSet) func(context.Context, *envoy, []string) error {
	limit := flags.Int("limit", 50, "At most this `number` of messages, from 1 to 50")
	return func(ctx context.Context, e *envoy, named []string) error {
		if err := none(named); err != nil {
			return err
		}
		if *limit < 1 || *limit > 50 {
			return usage("--limit takes a number from 1 to 50")
		}
		var answer struct {
			Messages []struct{ ID, At, From, Topic, Text, State string }
		}
		raw, err := e.ask(ctx, http.MethodGet, fmt.Sprintf("/inbox?limit=%d", *limit), nil, &answer)
		if err != nil {
			return err
		}
		var lines strings.Builder
		for _, m := range answer.Messages {
			fmt.Fprintf(&lines, "%s from %s (%s, %s, message %s)\n%s\n\n", m.At, m.From, m.Topic, m.State, m.ID, strings.TrimRight(m.Text, "\n"))
		}
		if len(answer.Messages) == 0 {
			lines.WriteString("No message came since Envoy's program started.\n")
		}
		return e.print(raw, &lines)
	}
}
