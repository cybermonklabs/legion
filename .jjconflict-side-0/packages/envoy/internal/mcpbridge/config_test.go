package mcpbridge

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"regexp/syntax"
	"strings"
	"testing"
)

func writeConfig(t *testing.T, path, body string) {
	t.Helper()
	if err := os.WriteFile(path, []byte(body), 0600); err != nil {
		t.Fatal(err)
	}
}

func TestLoadConfig(t *testing.T) {
	const urlHTTP = "http://localhost:3456"
	const urlHTTPS = "https://mcp.example.com"
	const pattern = `whatsapp://messages/(?P<phone>[^/]+)/(?P<jid>.+)`
	const topic = "notifications.whatsapp.{phone}.{jid}.message"
	const fields = `"resources":["whatsapp://messages/new"],"source":"whatsapp",` +
		`"topic_template":"notifications.whatsapp.{phone}.{jid}.message",` +
		`"uri_pattern":"whatsapp://messages/(?P<phone>[^/]+)/(?P<jid>.+)"`
	dir := t.TempDir()
	command := filepath.Join(dir, "mock-server")
	if err := os.WriteFile(command, []byte("#!/bin/sh\nexit 0\n"), 0700); err != nil {
		t.Fatal(err)
	}
	missing := filepath.Join(dir, "missing-server")
	cmd := fmt.Sprintf(`"command":[%q,"hello"],`, command)
	server := func(config string) string { return `{"servers":[{` + config + `}]}` }
	stdio := ServerConfig{
		Name: "whatsapp", Transport: "stdio", Command: []string{command, "hello"},
		Resources: []string{"whatsapp://messages/new"}, Source: "whatsapp",
		TopicTemplate: topic, URIPattern: pattern,
	}
	withEnv := stdio
	withEnv.Env = map[string]string{"WHATSAPP_DATA_DIR": "/data/whatsapp"}
	httpConfig := stdio
	httpConfig.Command = nil
	httpConfig.Transport, httpConfig.URL = "http", urlHTTP
	httpsConfig := httpConfig
	httpsConfig.URL = urlHTTPS
	for _, row := range []struct {
		name, body string
		want       ServerConfig
		wantField  string
		wantError  func(error) bool
	}{
		{name: "stdio with env", body: server(`"name":"whatsapp","transport":"stdio",` + cmd +
			`"env":{"WHATSAPP_DATA_DIR":"/data/whatsapp"},` + fields), want: withEnv},
		{name: "default stdio", body: server(`"name":"whatsapp",` + cmd + fields), want: stdio},
		{name: "http", body: server(`"name":"whatsapp","transport":"http","url":"` + urlHTTP + `",` + fields), want: httpConfig},
		{name: "https", body: server(`"name":"whatsapp","transport":"http","url":"` + urlHTTPS + `",` + fields), want: httpsConfig},
		{name: "missing file", wantError: func(err error) bool { return errors.Is(err, os.ErrNotExist) }},
		{name: "malformed JSON", body: `{"servers":`, wantError: func(err error) bool {
			var malformed *json.SyntaxError
			return errors.As(err, &malformed)
		}},
		{name: "no servers", body: `{"servers":[]}`, wantField: "servers"},
		{name: "missing name", body: server(cmd + fields), wantField: "name"},
		{name: "unsupported transport", body: server(`"name":"test","transport":"grpc",` + cmd + fields), wantField: `"grpc"`},
		{name: "bad regex", body: server(`"name":"test",` + cmd + `"source":"test","topic_template":"test.{phone}","uri_pattern":"["`),
			wantError: func(err error) bool {
				var invalid *syntax.Error
				return errors.As(err, &invalid)
			}},
		{name: "missing capture group", body: server(`"name":"test",` + cmd +
			`"source":"test","topic_template":"test.{phone}.{jid}","uri_pattern":"test://(?P<phone>.+)"`), wantField: "{jid}"},
		{name: "no placeholders", body: server(`"name":"test",` + cmd +
			`"source":"test","topic_template":"test.fixed","uri_pattern":"test://(?P<phone>.+)"`), wantField: "topic_template"},
		{name: "missing executable", body: server(`"name":"test",` + fmt.Sprintf(`"command":[%q],`, missing) + fields),
			wantError: func(err error) bool { return errors.Is(err, os.ErrNotExist) }},
		{name: "http without url", body: server(`"name":"test","transport":"http",` + fields), wantField: "url"},
		{name: "unsupported URL scheme", body: server(`"name":"test","transport":"http","url":"ftp://fixture.example.com",` + fields), wantField: "url"},
		{name: "http with command", body: server(`"name":"test","transport":"http","url":"` + urlHTTP + `",` + cmd + fields), wantField: "command"},
		{name: "stdio with url", body: server(`"name":"test","transport":"stdio","url":"` + urlHTTP + `",` + cmd + fields), wantField: "url"},
	} {
		t.Run(row.name, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "config.json")
			if row.body != "" {
				writeConfig(t, path, row.body)
			}
			got, err := LoadConfig(path)
			if row.wantField != "" || row.wantError != nil {
				if got != nil || err == nil {
					t.Fatalf("LoadConfig = (%+v, %v), want a refusal", got, err)
				}
				if row.wantError != nil && !row.wantError(err) {
					t.Fatalf("unexpected error type: %T (%v)", err, err)
				}
				if row.wantField != "" && !strings.Contains(err.Error(), row.wantField) {
					t.Fatalf("error = %v, want a refusal about %s", err, row.wantField)
				}
				return
			}
			if err != nil || got == nil || len(got.Servers) != 1 {
				t.Fatalf("LoadConfig = (%+v, %v), want one server", got, err)
			}
			actual := got.Servers[0]
			if re := actual.CompiledPattern(); re == nil || re.String() != pattern {
				t.Fatalf("compiled pattern = %v, want %s", re, pattern)
			}
			actual.compiled = nil
			if !reflect.DeepEqual(actual, row.want) {
				t.Fatalf("server = %+v, want %+v", actual, row.want)
			}
		})
	}
}

func TestRenderTopic(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "config.json")
	writeConfig(t, path, `{"servers": [{"name": "whatsapp", "transport": "stdio", "command": ["echo"], "source": "whatsapp", "topic_template": "notifications.whatsapp.{phone}.{jid}.message", "uri_pattern": "whatsapp://messages/(?P<phone>[^/]+)/(?P<jid>.+)"}]}`)
	cfg, err := LoadConfig(path)
	if err != nil {
		t.Fatalf("load config: %v", err)
	}
	cases := []struct {
		uri  string
		want string
		ok   bool
	}{
		{uri: "whatsapp://messages/15551234567/5551234567@s.whatsapp.net", want: "notifications.whatsapp.15551234567.5551234567@s.whatsapp.net.message", ok: true},
		{uri: "whatsapp://messages/15559876543/group-abc@g.us", want: "notifications.whatsapp.15559876543.group-abc@g.us.message", ok: true},
		{uri: "something://else/entirely", ok: false},
	}
	for _, tc := range cases {
		got, err := cfg.Servers[0].RenderTopic(tc.uri)
		if tc.ok {
			if err != nil {
				t.Fatalf("RenderTopic(%s): unexpected error: %v", tc.uri, err)
			}
			if got != tc.want {
				t.Fatalf("RenderTopic(%s) = %s, want %s", tc.uri, got, tc.want)
			}
		} else if err == nil {
			t.Fatalf("RenderTopic(%s): expected error, got %s", tc.uri, got)
		}
	}
}
