package main

import (
	"bytes"
	"compress/gzip"
	"encoding/base64"
	"encoding/json"
	"io"
	"maps"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/cybermonklabs/legion/packages/envoy/infra/internal/censusfixturetest"
)

func censusProcessEnv(extra ...[]string) []string {
	env := map[string]string{}
	for _, values := range append([][]string{os.Environ()}, extra...) {
		for _, value := range values {
			key, text, found := strings.Cut(value, "=")
			if found {
				env[key] = text
			}
		}
	}
	keys := slices.Sorted(maps.Keys(env))
	values := make([]string, 0, len(keys))
	for _, key := range keys {
		values = append(values, key+"="+env[key])
	}
	return values
}

func censusReadArgs(fixture *censusfixturetest.Fixture) []string {
	return []string{"census", "read", "--kubeconfig", fixture.KubeconfigFile, "--hub-namespace", "hub", "--census-namespace", "census",
		"--statefulset", "hub", "--broker-url", fixture.BrokerURL, "--credentials-file", fixture.CredentialsFile,
		"--reader-service-account", fixture.ReaderServiceAccount, "--broker-audience", fixture.BrokerAudience,
		"--run-id", "9007199254740993", "--attempt", "2", "--commit", strings.Repeat("a", 40)}
}

func censusProcessEnvelope(t *testing.T, output []byte) map[string]json.RawMessage {
	t.Helper()
	decoder := json.NewDecoder(bytes.NewReader(output))
	var envelope map[string]json.RawMessage
	require.NoError(t, decoder.Decode(&envelope), "%s", output)
	require.ErrorIs(t, decoder.Decode(new(any)), io.EOF)
	require.ElementsMatch(t, []string{"schemaVersion", "runId", "attempt", "commit", "reading", "reason"}, slices.Collect(maps.Keys(envelope)))
	require.Equal(t, "1", string(envelope["schemaVersion"]))
	require.NotEqual(t, string(envelope["reading"]) == "null", string(envelope["reason"]) == "null", "exactly one result must be present")
	require.Equal(t, 1, bytes.Count(output, []byte("\n")), "one JSON envelope occupies one line")
	require.LessOrEqual(t, len(output), 450*1024)
	return envelope
}

func censusProcessReading(t *testing.T, envelope map[string]json.RawMessage) map[string]json.RawMessage {
	t.Helper()
	var encoded struct{ Encoding, Data string }
	require.NoError(t, json.Unmarshal(envelope["reading"], &encoded))
	require.Equal(t, "gzip+base64", encoded.Encoding)
	compressed, err := base64.StdEncoding.DecodeString(encoded.Data)
	require.NoError(t, err)
	reader, err := gzip.NewReader(bytes.NewReader(compressed))
	require.NoError(t, err)
	payload, err := io.ReadAll(reader)
	require.NoError(t, err)
	require.NoError(t, reader.Close())
	var reading map[string]json.RawMessage
	require.NoError(t, json.Unmarshal(payload, &reading))
	return reading
}

func TestCensusCommandAlwaysReportsAReadingOrReason(t *testing.T) {
	binary := buildCLI(t, "envoy-infra", "-tags", "hubruletest")
	fixture, err := censusfixturetest.New(t.TempDir())
	require.NoError(t, err)
	defer fixture.Close()
	args := censusReadArgs(fixture)
	run := func(t *testing.T, args []string, extra ...[]string) (map[string]json.RawMessage, string) {
		t.Helper()
		command := exec.CommandContext(t.Context(), binary, args...)
		command.Env = censusProcessEnv(append([][]string{fixture.Env()}, extra...)...)
		var stdout, stderr bytes.Buffer
		command.Stdout, command.Stderr = &stdout, &stderr
		require.NoError(t, command.Run(), "stdout %s\nstderr %s", stdout.String(), stderr.String())
		return censusProcessEnvelope(t, stdout.Bytes()), stderr.String()
	}
	t.Run("reading retains open and guarded closed observations", func(t *testing.T) {
		now := time.Now().UTC()
		connections, err := json.Marshal([]map[string]string{
			{"cid": "9007199254740993", "state": "open", "authorizedUser": "daemon/system:serviceaccount:example:daemon", "class": "auth-service", "kind": "daemon", "user": "", "lang": "go", "type": "CLIENT", "start": now.Add(-time.Hour).Format(time.RFC3339Nano), "stop": "", "reason": ""},
			{"cid": "2", "state": "closed", "authorizedUser": "UCJMKXFCWVNW2GWIMWLQ7TDNE2ZR57BZAF6YF4DHIXGILV2PLSCPFN3I", "class": "session-user", "kind": "", "user": "members", "lang": "javascript", "type": "WEBSOCKET", "start": now.Add(-time.Hour).Format(time.RFC3339Nano), "stop": now.Format(time.RFC3339Nano), "reason": "Client Closed"},
			{"cid": "3", "state": "closed", "authorizedUser": "dispatch", "class": "static-user", "kind": "", "user": "dispatch", "lang": "go", "type": "CLIENT", "start": now.Add(-time.Hour).Format(time.RFC3339Nano), "stop": now.Add(-30 * time.Minute).Format(time.RFC3339Nano), "reason": "Client Closed"},
		})
		require.NoError(t, err)
		require.NoError(t, fixture.SetConnectionsJSON(connections))
		envelope, _ := run(t, args)
		require.Equal(t, "null", string(envelope["reason"]))
		require.Equal(t, `"9007199254740993"`, string(envelope["runId"]))
		require.Equal(t, `"2"`, string(envelope["attempt"]))
		require.Equal(t, `"`+strings.Repeat("a", 40)+`"`, string(envelope["commit"]))
		reading := censusProcessReading(t, envelope)
		var servers []struct {
			Connections []struct{ CID, State, Class, Kind, User, Lang, Type string }
		}
		require.NoError(t, json.Unmarshal(reading["servers"], &servers))
		require.Len(t, servers, 1)
		require.Len(t, servers[0].Connections, 2)
		require.Equal(t, "9007199254740993", servers[0].Connections[0].CID)
		require.Equal(t, "daemon", servers[0].Connections[0].Kind)
		require.Equal(t, "members", servers[0].Connections[1].User)
		require.Equal(t, "session-user", servers[0].Connections[1].Class)
		require.Equal(t, "javascript", servers[0].Connections[1].Lang)
		require.Equal(t, "WEBSOCKET", servers[0].Connections[1].Type)
		require.Equal(t, censusfixturetest.Effects{Jobs: 1, Mints: 2, HoldReads: 2, Deletes: 1}, fixture.Effects())
	})
	for _, flag := range []string{"--kubeconfig", "--hub-namespace", "--census-namespace", "--statefulset", "--broker-url", "--credentials-file", "--reader-service-account", "--broker-audience", "--run-id", "--attempt", "--commit"} {
		t.Run("missing "+flag, func(t *testing.T) {
			index := slices.Index(args, flag)
			missing := slices.Delete(slices.Clone(args), index, index+2)
			before := fixture.Effects()
			envelope, _ := run(t, missing, []string{"KUBECONFIG=" + fixture.KubeconfigFile, "GOOGLE_APPLICATION_CREDENTIALS=" + fixture.CredentialsFile, "GOOGLE_IMPERSONATE_SERVICE_ACCOUNT=" + fixture.ReaderServiceAccount})
			require.Equal(t, "null", string(envelope["reading"]))
			var reason struct{ Code string }
			require.NoError(t, json.Unmarshal(envelope["reason"], &reason))
			require.Equal(t, "invalid_input", reason.Code)
			require.Equal(t, before, fixture.Effects())
		})
	}
	for _, extra := range [][]string{{"--help"}, {"--hold-id", "foreign"}, {"--job-name", "other"}, {"--timeout", "1s"}, {"--token", "token-canary"}, {"extra-word"}} {
		t.Run(strings.Join(extra, " "), func(t *testing.T) {
			before := fixture.Effects()
			envelope, diagnostic := run(t, append(slices.Clone(args), extra...))
			require.Equal(t, "null", string(envelope["reading"]))
			var reason struct{ Code string }
			require.NoError(t, json.Unmarshal(envelope["reason"], &reason))
			require.Equal(t, "invalid_input", reason.Code)
			require.Equal(t, before, fixture.Effects())
			require.NotContains(t, diagnostic, "token-canary")
		})
	}
	t.Run("malformed census log remains no reading", func(t *testing.T) {
		fixture.SetLog("census-gzip-base64 begin\nnot-base64\ncensus-gzip-base64 end lines=1\nverdict session-user UNKNOWN\nverdict static-users UNKNOWN\n")
		envelope, _ := run(t, args)
		require.Equal(t, "null", string(envelope["reading"]))
		var reason struct{ Code string }
		require.NoError(t, json.Unmarshal(envelope["reason"], &reason))
		require.Equal(t, "census_output", reason.Code)
	})
	for _, row := range []struct {
		name, want string
		configure  func(*censusfixturetest.Fixture)
	}{
		{"failed job", "job_failed", func(fixture *censusfixturetest.Fixture) { fixture.SetJobFailure("BackoffLimitExceeded") }},
		{"job bound", "job_deadline", func(fixture *censusfixturetest.Fixture) { fixture.SetJobFailure("DeadlineExceeded") }},
		{"forbidden hub StatefulSet", "read_failed", func(fixture *censusfixturetest.Fixture) {
			fixture.SetKubernetesReadStatus("statefulset", http.StatusForbidden)
		}},
		{"refused broker", "hold_unreadable", func(fixture *censusfixturetest.Fixture) {
			fixture.SetHoldResponse(http.StatusForbidden, json.RawMessage(`{"error":"forbidden"}`))
		}},
		{"unverified no-row", "hold_unreadable", func(fixture *censusfixturetest.Fixture) {
			fixture.SetHoldResponse(http.StatusNotFound, json.RawMessage(`{"error":"no_row","message":"absent","hold_read":true}`))
		}},
	} {
		t.Run(row.name, func(t *testing.T) {
			failed, err := censusfixturetest.New(t.TempDir())
			require.NoError(t, err)
			defer failed.Close()
			row.configure(failed)
			command := exec.CommandContext(t.Context(), binary, censusReadArgs(failed)...)
			command.Env = censusProcessEnv(failed.Env())
			var stdout, stderr bytes.Buffer
			command.Stdout, command.Stderr = &stdout, &stderr
			require.NoError(t, command.Run(), "stdout %s; stderr %s", stdout.String(), stderr.String())
			envelope := censusProcessEnvelope(t, stdout.Bytes())
			require.Equal(t, "null", string(envelope["reading"]))
			var reason struct{ Code, Message string }
			require.NoError(t, json.Unmarshal(envelope["reason"], &reason))
			require.Equal(t, row.want, reason.Code)
			require.NotEmpty(t, reason.Message)
		})
	}
	t.Run("broken pipe after a full read still exits zero with diagnostic", func(t *testing.T) {
		piped, err := censusfixturetest.New(t.TempDir())
		require.NoError(t, err)
		defer piped.Close()
		reader, writer, err := os.Pipe()
		require.NoError(t, err)
		require.NoError(t, reader.Close())
		defer writer.Close()
		command := exec.CommandContext(t.Context(), binary, censusReadArgs(piped)...)
		command.Env = censusProcessEnv(piped.Env())
		var stderr bytes.Buffer
		command.Stdout, command.Stderr = writer, &stderr
		require.NoError(t, command.Run(), "%s", stderr.String())
		require.Contains(t, stderr.String(), "could not write stdout")
		require.Contains(t, strings.ToLower(stderr.String()), "broken pipe")
		require.Equal(t, censusfixturetest.Effects{Jobs: 1, Mints: 2, HoldReads: 2, Deletes: 1}, piped.Effects())
	})
}

func TestCensusCommandUsesNoCredentialFromItsEnvironment(t *testing.T) {
	binary := buildCLI(t, "envoy-infra", "-tags", "hubruletest")
	for _, row := range []struct {
		name, want string
		source     func(origin, program string) map[string]any
	}{
		{"no credentials file", "invalid_input", nil},
		{"a credentials file that names the ambient AWS credential", "token_mint", func(origin, _ string) map[string]any {
			return map[string]any{"environment_id": "aws1", "region_url": origin + "/region", "url": origin + "/security-credentials",
				"regional_cred_verification_url": origin + "/aws-sts?Action=GetCallerIdentity&Version=2011-06-15"}
		}},
		{"a credentials file that runs a program", "token_mint", func(_, program string) map[string]any {
			return map[string]any{"executable": map[string]any{"command": program, "timeout_millis": 5000}}
		}},
		{"a credentials file that is absent", "token_mint", func(string, string) map[string]any { return nil }},
	} {
		t.Run(row.name, func(t *testing.T) {
			fixture, err := censusfixturetest.New(t.TempDir())
			require.NoError(t, err)
			defer fixture.Close()
			dir := t.TempDir()
			program, ran, credentials := filepath.Join(dir, "program"), filepath.Join(dir, "program-ran"), filepath.Join(dir, "credentials.json")
			require.NoError(t, os.WriteFile(program, []byte("#!/bin/sh\n: > "+ran+"\n"), 0o700))
			args := censusReadArgs(fixture)
			index := slices.Index(args, "--credentials-file")
			if row.source == nil {
				args = slices.Delete(args, index, index+2)
			} else {
				args[index+1] = credentials
				if source := row.source(fixture.BrokerURL, program); source != nil {
					subjectType := "urn:ietf:params:oauth:token-type:jwt"
					if source["environment_id"] != nil {
						subjectType = "urn:ietf:params:aws:token-type:aws4_request"
					}
					body, err := json.Marshal(map[string]any{"type": "external_account", "audience": "//iam.googleapis.com/projects/123/locations/global/workloadIdentityPools/example/providers/example",
						"subject_token_type": subjectType, "token_url": fixture.BrokerURL + "/sts/token", "credential_source": source})
					require.NoError(t, err)
					require.NoError(t, os.WriteFile(credentials, body, 0o600))
				}
			}
			command := exec.CommandContext(t.Context(), binary, args...)
			command.Env = censusProcessEnv(fixture.Env(), []string{
				"GOOGLE_APPLICATION_CREDENTIALS=" + fixture.CredentialsFile, "GOOGLE_IMPERSONATE_SERVICE_ACCOUNT=" + fixture.ReaderServiceAccount,
				"GOOGLE_EXTERNAL_ACCOUNT_ALLOW_EXECUTABLES=1", "AWS_ACCESS_KEY_ID=AKIAIOSFODNN7EXAMPLE", "AWS_SECRET_ACCESS_KEY=census-ambient-secret", "AWS_REGION=us-east-1",
			})
			var stdout, stderr bytes.Buffer
			command.Stdout, command.Stderr = &stdout, &stderr
			require.NoError(t, command.Run(), "stdout %s\nstderr %s", stdout.String(), stderr.String())
			envelope := censusProcessEnvelope(t, stdout.Bytes())
			require.Equal(t, "null", string(envelope["reading"]))
			var reason struct{ Code string }
			require.NoError(t, json.Unmarshal(envelope["reason"], &reason))
			require.Equal(t, row.want, reason.Code)
			require.NoFileExists(t, ran, "the command ran the credentials file's program")
			require.Equal(t, censusfixturetest.Effects{}, fixture.Effects())
			for _, request := range fixture.Trace() {
				require.True(t, row.source != nil && strings.HasPrefix(request.Path, "/api"), "the command used a credential of its environment: %s %s", request.Method, request.Path)
			}
		})
	}
}

func TestCensusCommandSendsALoopbackAddressToNoProxy(t *testing.T) {
	binary := buildCLI(t, "envoy-infra", "-tags", "hubruletest")
	for _, field := range []string{"broker-url", "token_url", "credential_source.url"} {
		t.Run(field, func(t *testing.T) {
			fixture, err := censusfixturetest.New(t.TempDir())
			require.NoError(t, err)
			defer fixture.Close()
			var mu sync.Mutex
			var proxied []string
			proxy := httptest.NewServer(http.HandlerFunc(func(out http.ResponseWriter, r *http.Request) {
				mu.Lock()
				defer mu.Unlock()
				proxied = append(proxied, r.Method+" "+r.URL.String())
				http.Error(out, "the recording proxy forwards nothing", http.StatusBadGateway)
			}))
			defer proxy.Close()
			subject := httptest.NewServer(http.HandlerFunc(func(out http.ResponseWriter, _ *http.Request) {
				_, _ = io.WriteString(out, "fixture-workload-subject")
			}))
			defer subject.Close()
			named := func(origin string) string { return strings.Replace(origin, "127.0.0.1", "LOCALHOST", 1) }

			args := censusReadArgs(fixture)
			raw, err := os.ReadFile(fixture.CredentialsFile)
			require.NoError(t, err)
			var credentials map[string]any
			require.NoError(t, json.Unmarshal(raw, &credentials))
			switch field {
			case "broker-url":
				args[slices.Index(args, "--broker-url")+1] = named(fixture.BrokerURL)
			case "token_url":
				credentials["token_url"] = named(fixture.BrokerURL) + "/sts/token"
			case "credential_source.url":
				credentials["credential_source"] = map[string]any{"url": named(subject.URL)}
			}
			raw, err = json.Marshal(credentials)
			require.NoError(t, err)
			require.NoError(t, os.WriteFile(fixture.CredentialsFile, raw, 0o600))

			command := exec.CommandContext(t.Context(), binary, args...)
			command.Env = censusProcessEnv(fixture.Env(), []string{"HTTP_PROXY=" + proxy.URL, "http_proxy=" + proxy.URL})
			var stdout, stderr bytes.Buffer
			command.Stdout, command.Stderr = &stdout, &stderr
			require.NoError(t, command.Run(), "stdout %s\nstderr %s", stdout.String(), stderr.String())
			envelope := censusProcessEnvelope(t, stdout.Bytes())
			mu.Lock()
			defer mu.Unlock()
			require.Empty(t, proxied, "the environment's proxy receives nothing meant for a loopback host")
			require.Equal(t, "null", string(envelope["reason"]), "%s", envelope["reason"])
			require.Equal(t, censusfixturetest.Effects{Jobs: 1, Mints: 2, HoldReads: 2, Deletes: 1}, fixture.Effects())
		})
	}
}
