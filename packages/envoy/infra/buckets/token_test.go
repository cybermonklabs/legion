package buckets

import (
	"crypto/rand"
	"os"
	"path/filepath"
	"strings"
	"testing"

	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/natscred"
)

func noCredential(string) (string, bool) { return "", false }

func bucketsService(token string) testnats.GrantedUser {
	publish, subscribe := Grant()
	return testnats.GrantedUser{User: natscred.ServiceUser, Password: token,
		Grant: testnats.Grant{Publish: testnats.GrantRules{Allow: publish}, Subscribe: testnats.GrantRules{Allow: subscribe}}}
}

func writeToken(t *testing.T, path, token string) {
	t.Helper()
	next := path + ".next"
	if err := os.WriteFile(next, []byte(token+"\n"), 0o600); err != nil {
		t.Fatalf("write the token: %v", err)
	}
	if err := os.Rename(next, path); err != nil {
		t.Fatalf("rename the token into place: %v", err)
	}
}

func TestTheBucketsServiceRunsCreateAndCheckWithItsTokenFile(t *testing.T) {
	token := "buckets-token-" + rand.Text()
	hub := testnats.StartGranted(t, bucketsService(token))
	_, js := jetStream(t, hub.AdminURL)
	file := filepath.Join(t.TempDir(), "token")
	writeToken(t, file, token)
	create := []string{"create", "--nats", hub.URL(), "--bucket", bus.KnownSessionBucket}

	if code, stdout, stderr := runCreateWithEnv(t, noCredential, create...); code != 1 || stdout != "" || !strings.Contains(strings.ToLower(stderr), "authorization violation") {
		t.Fatalf("control: create with no credential = %d, want 1 and the server's refusal\nstdout: %s\nstderr: %s", code, stdout, stderr)
	}
	code, stdout, stderr := runCreateWithEnv(t, noCredential, append(create, "--token-file", file)...)
	if want := "created " + bus.KnownSessionBucket + " (1 copies)" + uncertainCreateSuffix; code != 0 || stdout != want || stderr != "" {
		t.Fatalf("create as the buckets service = %d, want 0, %q and nothing on standard error\nstdout: %s\nstderr: %s", code, want, stdout, stderr)
	}
	streamOf(t, js, bus.KnownSessionBucket)

	w := &world{hostAnswers: map[string][]string{"box-1": {clean(150)}}}
	code, stdout, stderr = runCommandOn(t, clock.Real(), noCredential, w, nil, "check", "--nats", hub.URL(), "--token-file", file, "--bucket", bus.KnownSessionBucket, "--host", "box-1")
	if code != 0 || !strings.Contains(stdout, "proven: no writer of the buckets runs") {
		t.Fatalf("check as the buckets service = %d, want 0 and the proof\nstdout: %s\nstderr: %s", code, stdout, stderr)
	}
}

func TestTheBucketsServiceReadsItsTokenAgainAtEachLogin(t *testing.T) {
	first, second := "buckets-token-"+rand.Text(), "buckets-token-"+rand.Text()
	hub := testnats.StartGranted(t, bucketsService(first))
	file := filepath.Join(t.TempDir(), "token")
	writeToken(t, file, first)
	inbox, _ := inboxOption(InboxPrefix)
	var stderr strings.Builder
	nc := connect(t.Context(), &stderr, hub.URL(), natscred.ServiceFile(file, "--token-file"),
		append(inbox, bus.WithEnvironment(operatorEnvironment(noCredential)), bus.WithName(t.Name()))...)
	if nc == nil {
		t.Fatalf("connect as the buckets service with the first token: %s", stderr.String())
	}
	defer nc.Close()
	relogged := nc.Conn.StatusChanged(natsgo.CONNECTED)
	defer nc.Conn.RemoveStatusListener(relogged)

	writeToken(t, file, second)
	hub.Regrant(t, bucketsService(second))
	_ = nc.Conn.ForceReconnect()
	testwait.Receive(t, "the connection to log in again with the token renamed into place", relogged)
	if _, err := nc.JS().AccountInfo(); err != nil {
		t.Fatalf("JetStream account info after the login with the second token: %v", err)
	}
	if stderr.Len() != 0 {
		t.Fatalf("connect wrote to standard error: %s", stderr.String())
	}
}

func TestTheServiceTokenFlagsRefuseAnotherIdentity(t *testing.T) {
	seed, _ := testnats.User(t)
	file := filepath.Join(t.TempDir(), "token")
	writeToken(t, file, "unread-token")
	const url = "nats://127.0.0.1:4222"
	for _, row := range []struct {
		name string
		env  func(string) (string, bool)
		args []string
		want string
	}{
		{"both flags", noCredential, []string{"--token-file", file, "--google-audience", "https://buckets"},
			"--token-file and --google-audience are both set; a run connects to NATS as one identity, so give one"},
		{"an empty --token-file", noCredential, []string{"--token-file="}, "--token-file is set but names no file"},
		{"an empty --google-audience", noCredential, []string{"--google-audience", "  "}, "--google-audience is set but empty"},
		{"--break-glass", noCredential, []string{"--token-file", file, "--break-glass", "--operator", "oncall", "--bucket", bus.SessionBucket},
			"--token-file signs in as the buckets service, and --break-glass runs as a listener's user from the environment: leave one off"},
		{"a seed in the environment", testnats.SeedOnly(seed), []string{"--token-file", file},
			"--token-file signs in as the buckets service, and NATS_NKEY_SEED is set in the environment; a run connects to NATS as one identity, so unset it"},
	} {
		t.Run(row.name, func(t *testing.T) {
			code, stdout, stderr := runCreateWithEnv(t, row.env, append([]string{"create", "--nats", url}, row.args...)...)
			if code != 2 || stdout != "" || stderr != "envoy-infra buckets: "+row.want+"\n" {
				t.Fatalf("create with %v = %d, want 2 and only %q\nstdout: %s\nstderr: %s", row.args, code, row.want, stdout, stderr)
			}
			if strings.Contains(stderr, seed) {
				t.Fatalf("the refusal echoes the environment's seed: %s", stderr)
			}
		})
	}
	for _, variable := range credentialVariables {
		t.Run(variable+" with --google-audience", func(t *testing.T) {
			env := func(name string) (string, bool) {
				if name == variable {
					return "set", true
				}
				return "", false
			}
			code, _, stderr := runCreateWithEnv(t, env, "create", "--nats", url, "--google-audience", "https://buckets")
			if want := "--google-audience signs in as the buckets service, and " + variable + " is set in the environment"; code != 2 || !strings.Contains(stderr, want) {
				t.Fatalf("create with %s set = %d, want 2 and %q\n%s", variable, code, want, stderr)
			}
		})
	}
}

func TestATokenFileItCannotUseConnectsToNothingAndIsNotEchoed(t *testing.T) {
	refused := "refused-token-" + rand.Text()
	hub := testnats.StartGranted(t, bucketsService("buckets-token-"+rand.Text()))
	dir := t.TempDir()
	empty := filepath.Join(dir, "empty")
	if err := os.WriteFile(empty, []byte(" \n"), 0o600); err != nil {
		t.Fatalf("write the empty token file: %v", err)
	}
	wrong := filepath.Join(dir, "wrong")
	writeToken(t, wrong, refused)
	for _, row := range []struct {
		name, file, want string
	}{
		{"a missing file", filepath.Join(dir, "absent"), "envoy-infra buckets: connect: natscred: --token-file names a service token file that could not be read: "},
		{"an empty file", empty, "envoy-infra buckets: connect: natscred: the service token file " + empty + ", which --token-file names, is empty\n"},
		{"a token the hub refuses", wrong, "envoy-infra buckets: connect to "},
	} {
		t.Run(row.name, func(t *testing.T) {
			code, stdout, stderr := runCreateWithEnv(t, noCredential, "create", "--nats", hub.URL(), "--token-file", row.file, "--bucket", bus.SessionBucket)
			if code != 1 || stdout != "" || !strings.HasPrefix(stderr, row.want) {
				t.Fatalf("create with %s = %d, want 1 and %q first\nstdout: %s\nstderr: %s", row.name, code, row.want, stdout, stderr)
			}
			if row.file == wrong && !strings.Contains(strings.ToLower(stderr), "authorization violation") {
				t.Fatalf("create with a token the hub refuses names no refusal: %s", stderr)
			}
			if strings.Contains(stderr, refused) {
				t.Fatalf("the refusal echoes the token: %s", stderr)
			}
		})
	}
}
