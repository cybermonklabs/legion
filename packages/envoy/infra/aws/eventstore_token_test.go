package aws_test

import (
	"bytes"
	"compress/gzip"
	"encoding/base64"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	p "github.com/pulumi/pulumi-go-provider"
	"github.com/pulumi/pulumi/sdk/v3/go/common/resource"
	"github.com/pulumi/pulumi/sdk/v3/go/common/tokens"
	"github.com/pulumi/pulumi/sdk/v3/go/pulumi"
	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/infra/internal/pulumitest"
)

const (
	storeTokenFile     = "/run/event-store/nats-token/token"
	storeReaderNATSEnv = "/run/event-store/reader-nats.env"
	storeUnitDir       = "/etc/systemd/system/"
)

func TestEventStoreReaderSignsInWithARoleToken(t *testing.T) {
	children, _, err := runStoreOn(t, zonedStoreMocks(), replicatedStoreArgs())
	require.NoError(t, err)
	for _, tc := range []struct {
		machine, stream string
		reads           bool
	}{{"example-store", "", true}, {"example-store-replica", "-replica", false}} {
		t.Run(tc.machine, func(t *testing.T) {
			command := eventStoreCommand(t, children, tc.machine)
			files, enabled := eventStoreHostFiles(t, children, tc.machine)
			for _, seed := range []string{storeSeedArn, "NKEY", "nkey_file", "/run/secrets/nats-seed"} {
				require.NotContains(t, command, seed, "the host document names no NATS seed")
				for path, text := range files {
					require.NotContains(t, text, seed, "%s names no NATS seed", path)
				}
			}
			require.Equal(t, readGolden(t, "eventstore-reader.golden.yaml"), files["/etc/event-store/reader/redpanda-connect.yaml"])
			require.Contains(t, files["/etc/event-store/reader.env"], "\nLEGION_READER_NATS_USER=clickhouse\n")

			writer := files[storeUnitDir+"event-store-nats-token.service"]
			require.Contains(t, writer, " --network host ")
			require.Contains(t, writer, " --entrypoint /usr/local/bin/envoy-infra "+exampleStoreArgs().EnvoyImage+
				" aws-role-token --audience "+storeNatsAudience+" --file "+storeTokenFile+"\n")
			require.Contains(t, writer, "awslogs-stream=event-store-nats-token"+tc.stream+" ")
			require.Contains(t, writer, "\nRestart=always\n")
			require.Contains(t, command, "docker pull '"+exampleStoreArgs().EnvoyImage+"'\n")

			path := files[storeUnitDir+"event-store-reader-token.path"]
			require.Contains(t, path, "\nPathChanged="+storeTokenFile+"\n")
			require.Contains(t, path, "\nUnit=event-store-reader-token.service\n")
			require.Contains(t, files[storeUnitDir+"event-store-reader-token.timer"], "\nOnUnitInactiveSec=1min\n")
			require.Contains(t, files[storeUnitDir+"event-store-reader-token.service"],
				"\nExecStart=/etc/event-store/restart-reader-on-renewal "+storeTokenFile+" "+storeReaderNATSEnv+" event-store-reader.service\n")

			monitor := files[storeUnitDir+"event-store-nats-token-monitor.service"]
			require.Contains(t, monitor, ` -e "ROLE_TOKEN_METRIC_NAMESPACE=\"Envoy/example-store\"" -e "ROLE_TOKEN_METRIC_ENVIRONMENT=\"`+tc.machine+`\"" `)
			require.Contains(t, monitor, " --entrypoint /bin/sh "+exampleStoreArgs().EnvoyImage+" -e /etc/event-store/nats-token-monitor "+storeTokenFile+"\n")

			reader := files[storeUnitDir+"event-store-reader.service"]
			require.Contains(t, reader, " --env-file "+storeReaderNATSEnv+" ")
			require.Contains(t, reader, "\nExecStartPre=/etc/event-store/write-reader-nats-env "+storeTokenFile+" "+storeReaderNATSEnv+"\n")
			require.Contains(t, reader, "\nExecStartPre=/etc/event-store/fetch-reader-secrets arn:example:example-store-connect-password example-region-1\n",
				"the reader fetches its ClickHouse password alone")

			units := strings.Fields(enabled)
			for _, unit := range []string{"event-store-nats-token.service", "event-store-nats-token-monitor.service", "event-store-reader-token.path", "event-store-reader-token.timer"} {
				require.Contains(t, units, unit)
			}
			require.Equal(t, tc.reads, slices.Contains(units, "event-store-reader.service"))
		})
	}
}

func TestEventStoreAlarmsWhenAHostLacksACurrentToken(t *testing.T) {
	args := replicatedStoreArgs()
	args.AlarmTopicArn = pulumi.String("arn:aws:sns:example-region-1:000000000000:example-alarms")
	children, _, err := runStoreOn(t, zonedStoreMocks(), args)
	require.NoError(t, err)
	for _, host := range []string{"example-store", "example-store-replica"} {
		files, _ := eventStoreHostFiles(t, children, host)
		require.Contains(t, files[storeUnitDir+"event-store-nats-token-monitor.service"], ` -e "ROLE_TOKEN_METRIC_ENVIRONMENT=\"`+host+`\"" `,
			"each host reports under its own name, so a healthy host cannot fill the periods of a silent one")
		alarm := inputsOf(t, children, host+"-nats-token-stale")
		require.Equal(t, metricAlarmType, children[host+"-nats-token-stale"].Type)
		require.Equal(t, "Envoy/example-store", alarm["namespace"])
		require.Equal(t, "RoleTokenFresh", alarm["metricName"])
		require.Equal(t, map[string]any{"Environment": host}, alarm["dimensions"], host)
		require.Equal(t, "breaching", alarm["treatMissingData"], "a host whose monitor stops reporting alarms too")
		require.Equal(t, "LessThanThreshold", alarm["comparisonOperator"])
		require.Equal(t, []any{"arn:aws:sns:example-region-1:000000000000:example-alarms"}, alarm["alarmActions"])
	}

	children, _ = mustRunStore(t, exampleStoreArgs())
	require.NotContains(t, inputsOf(t, children, "example-store-nats-token-stale"), "alarmActions")
	require.NotContains(t, children, "example-store-replica-nats-token-stale", "a store without a copy has one alarm")
}

func TestEventStoreAlarmTakesATopicFromAnotherResource(t *testing.T) {
	const topic = "arn:aws:sns:example-region-1:000000000000:example-alarms"
	m := newStoreMocks()
	args := inputs(t, exampleStoreArgs(), fromUpstream)
	args["alarmTopicArn"] = fromUpstream(topic)
	_, err := pulumitest.Construct(t, m, eventStoreType, "example-store", args, false,
		map[tokens.Package]p.ProviderReference{
			"aws":    {Urn: resource.URN(providerURN), ID: "example-aws-id"},
			"random": {Urn: "urn:pulumi:s::p::pulumi:providers:random::example-random", ID: "example-random-id"},
		})
	require.NoError(t, err)
	children := childrenOf(t, m)
	require.Equal(t, []any{topic}, inputsOf(t, children, "example-store-nats-token-stale")["alarmActions"])
	require.Contains(t, children["example-store-nats-token-stale"].RPC.GetPropertyDependencies()["alarmActions"].GetUrns(), string(upstream))
}

type storeTokenRig struct {
	dir, token, env, bin string
}

func newStoreTokenRig(t *testing.T) *storeTokenRig {
	t.Helper()
	dir := t.TempDir()
	r := &storeTokenRig{dir: dir, token: filepath.Join(dir, "nats-token", "token"), env: filepath.Join(dir, "run", "reader-nats.env"), bin: filepath.Join(dir, "bin")}
	require.NoError(t, os.MkdirAll(filepath.Dir(r.token), 0o700))
	require.NoError(t, os.MkdirAll(r.bin, 0o700))
	require.NoError(t, os.WriteFile(filepath.Join(r.bin, "sleep"), []byte("#!/bin/sh\nprintf 'sleep %s\\n' \"$*\" >> \"$RIG_TRACE\"\n"), 0o700))
	require.NoError(t, os.WriteFile(filepath.Join(r.bin, "systemctl"), []byte(`#!/bin/sh
printf 'systemctl %s\n' "$*" >> "$RIG_TRACE"
case "$1" in
is-active) exit "${READER_ACTIVE:-0}" ;;
esac
`), 0o700))
	return r
}

func (r *storeTokenRig) issue(t *testing.T, token string, expires time.Time) {
	t.Helper()
	next := r.token + ".next"
	require.NoError(t, os.WriteFile(next, []byte(token), 0o600))
	require.NoError(t, os.Chtimes(next, time.Time{}, expires))
	require.NoError(t, os.Rename(next, r.token))
}

func (r *storeTokenRig) run(t *testing.T, script string, env []string, args ...string) (string, string, error) {
	t.Helper()
	path := filepath.Join(r.dir, "script")
	require.NoError(t, os.WriteFile(path, []byte(script), 0o700))
	trace := filepath.Join(t.TempDir(), "trace")
	require.NoError(t, os.WriteFile(trace, nil, 0o600))
	cmd := exec.Command(path, args...)
	cmd.Env = append([]string{"PATH=" + r.bin + ":/usr/bin:/bin", "RIG_TRACE=" + trace}, env...)
	out, err := cmd.CombinedOutput()
	traced, readErr := os.ReadFile(trace)
	require.NoError(t, readErr)
	return string(out), string(traced), err
}

func storeTokenScripts(t *testing.T) map[string]string {
	t.Helper()
	children, _ := mustRunStore(t, exampleStoreArgs())
	files, _ := eventStoreHostFiles(t, children, "example-store")
	for _, path := range []string{"/etc/event-store/write-reader-nats-env", "/etc/event-store/restart-reader-on-renewal"} {
		require.NotEmpty(t, files[path], "the host document installs %s", path)
	}
	return files
}

func TestEventStoreWritesTheReaderOnlyACurrentToken(t *testing.T) {
	script := storeTokenScripts(t)["/etc/event-store/write-reader-nats-env"]
	const token = "example-header.example-payload.example_signature-0"
	t.Run("a current token", func(t *testing.T) {
		r := newStoreTokenRig(t)
		expires := time.Now().Add(50 * time.Minute).Truncate(time.Second)
		r.issue(t, token, expires)
		out, traced, err := r.run(t, script, nil, r.token, r.env)
		require.NoError(t, err, out)
		require.Empty(t, traced, "a current token starts the reader at once")
		written, err := os.ReadFile(r.env)
		require.NoError(t, err)
		require.Equal(t, "LEGION_READER_NATS_PASSWORD="+token+"\n", string(written))
		info, err := os.Stat(r.env)
		require.NoError(t, err)
		require.Equal(t, os.FileMode(0o600), info.Mode().Perm(), "only root reads the token")
		require.Equal(t, expires.Unix(), info.ModTime().Unix(), "the file records the expiry of the token it holds, which the restart compares")
	})
	for _, tc := range []struct {
		name, token string
		expires     time.Duration
		want        string
	}{
		{"an expired token", token, -time.Minute, "holds no current role token after 240 seconds"},
		{"an empty file", "", time.Hour, "holds no current role token after 240 seconds"},
		{"a token with a space", "refused token", time.Hour, "holds something other than one token"},
		{"a token of two lines", "refused\ntoken", time.Hour, "holds something other than one token"},
		{"a token with a quote", "refused'token", time.Hour, "holds something other than one token"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := newStoreTokenRig(t)
			r.issue(t, tc.token, time.Now().Add(tc.expires))
			out, _, err := r.run(t, script, nil, r.token, r.env)
			var exit *exec.ExitError
			require.ErrorAs(t, err, &exit, out)
			require.Contains(t, out, tc.want)
			if tc.token != "" {
				require.NotContains(t, out, tc.token, "the refusal does not echo the file")
			}
			require.NoFileExists(t, r.env, "the reader gets no password")
		})
	}
	t.Run("no token file", func(t *testing.T) {
		r := newStoreTokenRig(t)
		out, traced, err := r.run(t, script, nil, r.token, r.env)
		require.Error(t, err, out)
		require.Equal(t, 119, strings.Count(traced, "sleep 2\n"), "the reader waits for the writer before it gives up")
		require.NoFileExists(t, r.env)
	})
}

func TestEventStoreRestartsItsReaderOnlyForANewerToken(t *testing.T) {
	script := storeTokenScripts(t)["/etc/event-store/restart-reader-on-renewal"]
	held := time.Now().Add(20 * time.Minute).Truncate(time.Second)
	for _, tc := range []struct {
		name     string
		renewed  time.Duration
		held     bool
		inactive bool
		want     string
	}{
		{"a renewed token", 48 * time.Minute, true, false, "systemctl is-active --quiet event-store-reader.service\nsystemctl --no-block try-restart event-store-reader.service\n"},
		{"the token the reader holds", 0, true, false, ""},
		{"a reader that never started", 48 * time.Minute, false, false, "systemctl is-active --quiet event-store-reader.service\nsystemctl --no-block try-restart event-store-reader.service\n"},
		{"a stopped reader", 48 * time.Minute, true, true, "systemctl is-active --quiet event-store-reader.service\n"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := newStoreTokenRig(t)
			r.issue(t, "example.token.a", held.Add(tc.renewed))
			if tc.held {
				require.NoError(t, os.MkdirAll(filepath.Dir(r.env), 0o700))
				require.NoError(t, os.WriteFile(r.env, []byte("LEGION_READER_NATS_PASSWORD=example.token.a\n"), 0o600))
				require.NoError(t, os.Chtimes(r.env, time.Time{}, held))
			}
			var env []string
			if tc.inactive {
				env = append(env, "READER_ACTIVE=3")
			}
			out, traced, err := r.run(t, script, env, r.token, r.env, "event-store-reader.service")
			require.NoError(t, err, out)
			require.Equal(t, tc.want, traced)
		})
	}
	t.Run("no token yet", func(t *testing.T) {
		r := newStoreTokenRig(t)
		out, traced, err := r.run(t, script, nil, r.token, r.env, "event-store-reader.service")
		require.NoError(t, err, out)
		require.Empty(t, traced)
	})
}

func TestEventStoreHostDocumentsStayUnderTheirLimits(t *testing.T) {
	name := "example-event-store-of-deployment"
	children, _, err := runStoreNamedOn(t, zonedStoreMocks(), name, replicatedStoreArgs())
	require.NoError(t, err)
	var documents int
	for logical, registration := range children {
		if registration.Type != "aws:ssm/document:Document" {
			continue
		}
		documents++
		size := len(registration.Inputs["content"].StringValue())
		t.Logf("%s: %d bytes of the 65536 that Systems Manager takes", logical, size)
		require.Less(t, size, 65536, logical)
	}
	require.Equal(t, 5, documents, "the primary, the copy and three keepers each have a document")
	gzipped, err := base64.StdEncoding.DecodeString(inputsOf(t, children, name+"-instance")["userDataBase64"].(string))
	require.NoError(t, err)
	require.Less(t, len(gzipped), 16384)
	reader, err := gzip.NewReader(bytes.NewReader(gzipped))
	require.NoError(t, err)
	var config bytes.Buffer
	_, err = config.ReadFrom(reader)
	require.NoError(t, err)
	require.NotContains(t, config.String(), "token", "the user data only starts the agent that applies the documents")
	t.Logf("user data: %d gzipped bytes of the 16384 that EC2 takes", len(gzipped))
}
