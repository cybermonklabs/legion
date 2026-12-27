package main

import (
	"bytes"
	"encoding/base64"
	"encoding/json"
	"maps"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

func TestNATSRequestPrintsTheAnswerUnderTheConfiguredInboxPrefix(t *testing.T) {
	t.Parallel()
	const (
		prefix = "_INBOX_envoy.dispatch.host%2Eexample"
		send   = "envoy.roles.v1.send.dispatch.host%2Eexample"
		read   = "envoy.roles.v1.read.dispatch.host%2Eexample"
	)
	seed, public := testnats.User(t)
	hub := testnats.StartGranted(t, testnats.GrantedUser{Public: public, Grant: testnats.Grant{
		Publish: testnats.GrantRules{Allow: []string{">"}}, Subscribe: testnats.GrantRules{Allow: []string{prefix + ".>", "_INBOX.>"}},
	}})
	configured := map[string]string{
		"NATS_URLS": hub.URL(), "NATS_NKEY_SEED": seed,
		"ENVOY_MACHINE_ID": "host.example", "DISPATCH_INBOX_PREFIX": prefix,
	}
	unprefixed := maps.Clone(configured)
	delete(unprefixed, "DISPATCH_INBOX_PREFIX")
	run := func(values map[string]string, stdin string, args ...string) (code int, stdout, stderr string) {
		var out, errOut bytes.Buffer
		code = runNATSRequest(testwait.Context(t), args, envGetter(values), strings.NewReader(stdin), &out, &errOut)
		return code, out.String(), errOut.String()
	}

	service := testnats.Connect(t, hub.AdminURL)
	heard := make(chan *nats.Msg, 16)
	answering, err := service.Subscribe("envoy.roles.v1.>", func(request *nats.Msg) {
		heard <- request
		answer := &nats.Msg{Subject: request.Reply, Data: append([]byte{0xff, 0x00}, request.Data...)}
		if strings.HasPrefix(request.Subject, "envoy.roles.v1.read.") {
			answer.Header = nats.Header{"X-Example": {"second", "first"}}
		}
		_ = service.PublishMsg(answer)
	})
	require.NoError(t, err)
	require.NoError(t, service.Flush())

	for _, row := range []struct {
		subject, replies string
		env              map[string]string
		headers          map[string][]string
	}{
		{read, `^_INBOX_envoy\.dispatch\.host%2Eexample\.[^.]+$`, configured, map[string][]string{"X-Example": {"second", "first"}}},
		{send, `^_INBOX_envoy\.dispatch\.host%2Eexample\.[^.]+$`, configured, map[string][]string{}},
		{read, `^_INBOX\.[^.]+$`, unprefixed, map[string][]string{"X-Example": {"second", "first"}}},
	} {
		code, stdout, stderr := run(row.env, "ping", "--subject", row.subject, "--timeout", "1m")
		require.Zero(t, code, stderr)
		request := testwait.Receive(t, "the role service to hear the command's request", heard)
		require.Equal(t, row.subject, request.Subject)
		require.Equal(t, "ping", string(request.Data))
		require.Regexp(t, row.replies, request.Reply)
		require.Equal(t, 1, strings.Count(stdout, "\n"), stdout)
		var printed map[string]json.RawMessage
		require.NoError(t, json.Unmarshal([]byte(stdout), &printed), stdout)
		require.Len(t, printed, 4, stdout)
		var answer struct {
			ReplySubject string              `json:"reply_subject"`
			Subject      string              `json:"subject"`
			Headers      map[string][]string `json:"headers"`
			Body         string              `json:"body_base64"`
		}
		require.NoError(t, json.Unmarshal([]byte(stdout), &answer))
		require.Equal(t, request.Reply, answer.ReplySubject)
		require.Equal(t, request.Reply, answer.Subject)
		require.Equal(t, row.headers, answer.Headers)
		body, err := base64.StdEncoding.DecodeString(answer.Body)
		require.NoError(t, err)
		require.Equal(t, []byte("\xff\x00ping"), body)
	}

	before := len(hub.Connections(t))
	for _, refused := range []struct {
		env  map[string]string
		args []string
		want []string
	}{
		{configured, []string{"--subject", "envoy.roles.v1.execute", "--timeout", "1m"}, []string{"envoy.roles.v1.send.dispatch.<caller>", "envoy.roles.v1.read.dispatch.<caller>"}},
		{configured, []string{"--subject", "envoy.roles.v1.send.dispatch.host.example", "--timeout", "1m"}, []string{"envoy.roles.v1.send.dispatch.<caller>"}},
		{configured, []string{"--subject", read}, []string{"--timeout"}},
		{configured, []string{"--timeout", "1m"}, []string{"--subject"}},
		{map[string]string{"NATS_URLS": hub.URL(), "NATS_NKEY_SEED": seed, "ENVOY_MACHINE_ID": "other", "DISPATCH_INBOX_PREFIX": prefix},
			[]string{"--subject", read, "--timeout", "1m"}, []string{"DISPATCH_INBOX_PREFIX", "ENVOY_MACHINE_ID"}},
	} {
		var stdout, stderr bytes.Buffer
		code := runSubcommand(testwait.Context(t), append([]string{"nats-request"}, refused.args...), envGetter(refused.env), &stdout, &stderr)
		require.Equal(t, 2, code, stderr.String())
		require.Empty(t, stdout.String())
		for _, want := range refused.want {
			require.Contains(t, stderr.String(), want)
		}
	}
	require.Len(t, hub.Connections(t), before, "a refused run opened a connection")
	require.Empty(t, heard, "a refused run reached the role service")

	named := regexp.MustCompile(`reply_subject (_INBOX_envoy\.dispatch\.host%2Eexample\.[^. ]+):`)
	require.NoError(t, answering.Unsubscribe())
	require.NoError(t, service.Flush())
	code, stdout, stderr := run(configured, "ping", "--subject", read, "--timeout", "1m")
	require.Equal(t, 1, code, stderr)
	require.Empty(t, stdout)
	require.Contains(t, stderr, "no responder")
	require.Regexp(t, named, stderr)

	_, err = service.Subscribe(read, func(request *nats.Msg) { heard <- request })
	require.NoError(t, err)
	require.NoError(t, service.Flush())
	started := time.Now()
	code, stdout, stderr = run(configured, "ping", "--subject", read, "--timeout", "3s")
	require.Equal(t, 1, code, stderr)
	require.GreaterOrEqual(t, time.Since(started), 3*time.Second)
	require.Empty(t, stdout)
	require.Contains(t, stderr, "timeout")
	request := testwait.Receive(t, "the silent role service to hear the command's request", heard)
	require.Equal(t, []string{request.Reply}, named.FindStringSubmatch(stderr)[1:])
}
