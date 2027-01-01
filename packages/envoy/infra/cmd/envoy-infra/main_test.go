package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"k8s.io/client-go/kubernetes"

	"github.com/sjawhar/envoy/infra/accountgate"
	"github.com/sjawhar/envoy/infra/core"
	"github.com/sjawhar/envoy/infra/routes"
	"github.com/sjawhar/envoy/infra/seed"
	"github.com/sjawhar/envoy/internal/cmdtest"
	"github.com/sjawhar/envoy/internal/testport"
	"github.com/sjawhar/envoy/internal/testwait"
)

func TestMain(m *testing.M) { os.Exit(cmdtest.Main(m)) }

func buildCLI(t *testing.T, name string, args ...string) string {
	t.Helper()
	return cmdtest.BuildCommand(t, cmdtest.Command{Name: name, Flags: args})
}

func awsEnv(t *testing.T, endpoint string) []string {
	t.Helper()
	home := t.TempDir()
	return []string{
		"PATH=/usr/bin:/bin", "HOME=" + home,
		"AWS_ENDPOINT_URL=" + endpoint, "AWS_ACCESS_KEY_ID=AKIDEXAMPLE", "AWS_SECRET_ACCESS_KEY=example-signing-key",
		"AWS_CONFIG_FILE=" + filepath.Join(home, "config"), "AWS_SHARED_CREDENTIALS_FILE=" + filepath.Join(home, "credentials"),
		"AWS_EC2_METADATA_DISABLED=true",
	}
}

func TestVersionPrintsTheStampedRelease(t *testing.T) {
	stamped := buildCLI(t, "stamped", "-ldflags", "-X main.version=9.9.9")
	local := buildCLI(t, "local")

	for _, c := range []struct{ binary, want string }{{stamped, "9.9.9\n"}, {local, "0.0.0-dev\n"}} {
		var stdout, stderr bytes.Buffer
		cmd := exec.Command(c.binary, "--version")
		cmd.Env = []string{"PATH=/usr/bin:/bin"}
		cmd.Stdout, cmd.Stderr = &stdout, &stderr
		if err := cmd.Run(); err != nil {
			t.Fatalf("%s --version: %v; stderr %q", c.binary, err, stderr.String())
		}
		if stdout.String() != c.want || stderr.Len() != 0 {
			t.Errorf("%s --version: stdout %q, stderr %q; want stdout %q and no stderr", c.binary, stdout.String(), stderr.String(), c.want)
		}
	}
}

func noCluster(t *testing.T) accountgate.Opener {
	return func() (kubernetes.Interface, error) {
		t.Helper()
		t.Fatal("the command opened a cluster")
		return nil, nil
	}
}

func TestAccountGateCompareIsACommandOfThisBinary(t *testing.T) {
	t.Parallel()
	var stdout, stderr bytes.Buffer
	open := func() (kubernetes.Interface, error) { return nil, errors.New("no cluster here") }
	args := []string{"accounts-compare", "--namespace", "envoy", "--statefulset", "envoy-nats", "--service", "envoy-hub"}
	if code := run(t.Context(), args, &stdout, &stderr, noStore(t), noHub(t), noStack(t), open); code != 1 {
		t.Fatalf("exit %d, want 1", code)
	}
	if want := "envoy-infra accounts-compare: no cluster here\n"; stderr.String() != want || stdout.Len() != 0 {
		t.Errorf("stdout %q, stderr %q, want %q", stdout.String(), stderr.String(), want)
	}
}

func noHub(t *testing.T) routes.Opener {
	return func(routes.Target) (routes.Source, error) {
		t.Helper()
		t.Fatal("the command opened a hub")
		return nil, nil
	}
}

func noStore(t *testing.T) seed.Stores {
	return seed.Stores{seed.AWSSecretsManager: {Open: func(context.Context, string, string) (seed.Store, error) {
		t.Error("a store was opened")
		return nil, errors.New("no store in this test")
	}}}
}

type brokenStdout struct{}

func (brokenStdout) Write([]byte) (int, error) {
	return 0, errors.New("write /dev/stdout: bad file descriptor")
}

// If this test fails because it is brittle, delete it.
func TestVersionItCannotPrintExitsOne(t *testing.T) {
	var stderr bytes.Buffer
	if code := run(context.Background(), []string{"--version"}, brokenStdout{}, &stderr, noStore(t), noHub(t), noStack(t), noCluster(t)); code != 1 {
		t.Fatalf("exit %d, want 1", code)
	}
	if want := "envoy-infra: could not print the version: write /dev/stdout: bad file descriptor\n"; stderr.String() != want {
		t.Errorf("stderr %q, want %q", stderr.String(), want)
	}
}

func TestVersionStandsAlone(t *testing.T) {
	const canary = "SUCANARYNOTASEED"
	var stdout, stderr bytes.Buffer
	args := []string{"--version", canary}
	if code := run(t.Context(), args, &stdout, &stderr, noStore(t), noHub(t), noStack(t), noCluster(t)); code != 2 {
		t.Fatalf("exit %d, want 2", code)
	}
	if stdout.Len() != 0 {
		t.Errorf("stdout %q, want none", stdout.String())
	}
	if stderr.Len() == 0 {
		t.Error("a rejected invocation printed no diagnostic")
	}
	if strings.Contains(stderr.String(), canary) {
		t.Errorf("stderr echoes the word given: %q", stderr.String())
	}
	stderr.Reset()
	if code := run(t.Context(), args[:1], &stdout, &stderr, noStore(t), noHub(t), noStack(t), noCluster(t)); code != 0 ||
		strings.TrimSpace(stdout.String()) == "" || stderr.Len() != 0 {
		t.Fatalf("version with the extra argument removed exited %d, stdout %q, stderr %q", code, stdout.String(), stderr.String())
	}
}

func TestECSTaskARNRefusesMissingMetadata(t *testing.T) {
	t.Setenv("ECS_CONTAINER_METADATA_URI_V4", "")
	var stdout, stderr bytes.Buffer
	code := run(t.Context(), []string{"ecs-task-arn"}, &stdout, &stderr, noStore(t), noHub(t), noStack(t), noCluster(t))
	if code != 1 || stdout.Len() != 0 || !strings.Contains(stderr.String(), "ECS_CONTAINER_METADATA_URI_V4") {
		t.Fatalf("ecs-task-arn outside ECS = exit %d, stdout %q, stderr %q, want exit 1 with a missing metadata error", code, stdout.String(), stderr.String())
	}
}

func TestHelpNamesVersion(t *testing.T) {
	var stdout, stderr bytes.Buffer
	if code := run(context.Background(), []string{"--help"}, &stdout, &stderr, noStore(t), noHub(t), noStack(t), noCluster(t)); code != 0 {
		t.Fatalf("exit %d, want 0", code)
	}
	for _, line := range []string{
		"usage: envoy-infra seed {check|generate|verify}",
		"usage: envoy-infra render {nats-start-script|webhook-listener-env|metric-filters}",
		"usage: envoy-infra buckets create|recreate|check --nats URL",
		"usage: envoy-infra routes record --namespace <ns> --statefulset <name> --out <file>",
		"       envoy-infra routes check --namespace <ns> --statefulset <name> --record <file>",
		"usage: envoy-infra waiting-items-metrics --monitor <http URL> --account <account> --listen <address>",
		"usage: envoy-infra barrier-read --namespace <ns> --statefulset <name> <census flags>",
		"       envoy-infra step-read --namespace <ns> --statefulset <name> <census flags>",
		"usage: envoy-infra accounts-compare --namespace <ns> --statefulset <name> --service <name>",
		"usage: envoy-infra aws-role-token --audience <audience> --file <absolute path> [--owner <user>]",
		"       envoy-infra aws-role-token --check --file <absolute path>",
	} {
		if !strings.Contains(stderr.String(), line) {
			t.Errorf("the usage lacks %q: %q", line, stderr.String())
		}
	}
	if !slices.Contains(strings.Fields(stderr.String()), "--version") {
		t.Error("root help does not advertise the version option")
	}
	if strings.Contains(stderr.String(), "the command is seed") {
		t.Errorf("--help reports a usage error: %q", stderr.String())
	}

	rootHelp := stderr.String()
	commandHelp := func(help, command string) []string {
		for line := range strings.Lines(help) {
			words := strings.Fields(line)
			if i := slices.Index(words, command); i >= 0 {
				return words[i:]
			}
		}
		return nil
	}
	t.Run("Cloud SQL backup probe", func(t *testing.T) {
		const command = "cloudsql-backup-probe"
		rootFlags := commandHelp(rootHelp, command)
		if len(rootFlags) == 0 {
			t.Fatalf("root help does not advertise %s", command)
		}
		var stdout, stderr bytes.Buffer
		code := run(t.Context(), []string{command, "--help"}, &stdout, &stderr, noStore(t), noHub(t), noStack(t), noCluster(t))
		if code != 0 || stdout.Len() != 0 {
			t.Fatalf("%s help exited %d, stdout %q, stderr %q", command, code, stdout.String(), stderr.String())
		}
		flags := commandHelp(stderr.String(), command)
		args := []string{command}
		for _, flag := range []struct{ name, value string }{
			{"--project", "fixture-sql"}, {"--instance", "fixture-db"}, {"--backup-start-time", "25:00"},
		} {
			if !slices.Contains(rootFlags, flag.name) || !slices.Contains(flags, flag.name) {
				t.Fatalf("%s help did not advertise %s", command, flag.name)
			}
			args = append(args, flag.name, flag.value)
		}
		stderr.Reset()
		ctx, cancel := context.WithCancel(t.Context())
		cancel()
		code = run(ctx, args, &stdout, &stderr, noStore(t), noHub(t), noStack(t), noCluster(t))
		var result struct{ Result, Stage string }
		err := json.Unmarshal(stdout.Bytes(), &result)
		if code != 2 || stderr.Len() != 0 || err != nil || result.Result != "unknown" || result.Stage != "configuration" {
			t.Fatalf("invalid time must reach the advertised probe's configuration check, got exit %d, stdout %q, stderr %q", code, stdout.String(), stderr.String())
		}
	})
	t.Run("ECS task ARN", func(t *testing.T) {
		const command = "ecs-task-arn"
		if len(commandHelp(rootHelp, command)) == 0 {
			t.Fatalf("root help does not advertise %s", command)
		}
		t.Setenv("ECS_CONTAINER_METADATA_URI_V4", "")
		for _, row := range []struct {
			extra []string
			code  int
		}{
			{[]string{"--help"}, 0},
			{[]string{"fixture-unexpected-argument"}, 2},
			{nil, 1},
		} {
			var stdout, stderr bytes.Buffer
			code := run(t.Context(), append([]string{command}, row.extra...), &stdout, &stderr, noStore(t), noHub(t), noStack(t), noCluster(t))
			if code != row.code || stdout.Len() != 0 {
				t.Fatalf("%s %v exited %d, want %d without a task ARN, stdout %q, stderr %q", command, row.extra, code, row.code, stdout.String(), stderr.String())
			}
		}
	})
}

func TestHelpFindsAWSRoleToken(t *testing.T) {
	const command = "aws-role-token"
	var stdout, stderr bytes.Buffer
	if code := run(t.Context(), []string{"--help"}, &stdout, &stderr, noStore(t), noHub(t), noStack(t), noCluster(t)); code != 0 {
		t.Fatalf("root help exited %d, want 0", code)
	}
	if !slices.Contains(strings.Fields(stderr.String()), command) {
		t.Errorf("root help omits %s", command)
	}
	stderr.Reset()
	if code := run(t.Context(), []string{command, "--help"}, &stdout, &stderr, noStore(t), noHub(t), noStack(t), noCluster(t)); code != 0 {
		t.Fatalf("%s help exited %d, want 0", command, code)
	}
	const audience, token = "help-fixture", "fixture.help.role-token"
	path := filepath.Join(t.TempDir(), "token")
	var mintArgs, checkArgs []string
	for line := range strings.Lines(stderr.String()) {
		words := strings.Fields(line)
		for i, word := range words {
			if word != command || !slices.Contains(words[i:], "--file") {
				continue
			}
			switch {
			case slices.Contains(words[i:], "--audience"):
				mintArgs = []string{word, "--audience", audience, "--file", path}
			case slices.Contains(words[i:], "--check"):
				checkArgs = []string{word, "--check", "--file", path}
			}
		}
	}
	if len(mintArgs) == 0 || len(checkArgs) == 0 {
		t.Fatalf("%s help must describe both minting and checking a token file", command)
	}
	var calls atomic.Int32
	sts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		if err := r.ParseForm(); err != nil || r.PostForm.Get("Audience.member.1") != audience {
			t.Error("the documented mint command did not send its audience")
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		w.Header().Set("Content-Type", "text/xml")
		writeRoleTokenFixture(w, token, time.Now().Add(5*time.Minute))
	}))
	t.Cleanup(sts.Close)
	setRoleTokenFixtureEnv(t, sts.URL)
	check := func(want int) {
		t.Helper()
		var stdout, stderr bytes.Buffer
		if code := run(t.Context(), checkArgs, &stdout, &stderr, noStore(t), noHub(t), noStack(t), noCluster(t)); code != want ||
			stdout.Len() != 0 || stderr.Len() != 0 {
			t.Fatalf("documented readiness command exited %d, want %d and no output", code, want)
		}
	}
	check(1)
	if calls.Load() != 0 {
		t.Fatal("the documented readiness check for a missing token contacted STS")
	}
	runRoleTokenUntilPublished(t, mintArgs, path, token)
	check(0)
	if calls.Load() != 1 {
		t.Fatalf("the documented mint and check commands made %d STS calls, want one", calls.Load())
	}
}

// If this test fails because it is brittle, delete it.
func TestTheCommandKnowsBothStores(t *testing.T) {
	var stdout, stderr bytes.Buffer
	code := run(context.Background(), []string{"seed", "check", "--store", "elsewhere", "--name", "example"}, &stdout, &stderr, stores, noHub(t), noStack(t), noCluster(t))
	if code != 2 {
		t.Fatalf("exit %d, want 2", code)
	}
	if want := "envoy-infra seed: --store is one of: aws-secrets-manager, gcp-secret-manager\n"; !strings.Contains(stderr.String(), want) {
		t.Errorf("stderr %q lacks %q", stderr.String(), want)
	}
}

func TestRoutesOpensTheHubItIsGiven(t *testing.T) {
	var stdout, stderr bytes.Buffer
	var opened routes.Target
	open := func(target routes.Target) (routes.Source, error) {
		opened = target
		return nil, errors.New("no kubeconfig here")
	}
	code := run(context.Background(), []string{"routes", "record", "--namespace", "envoy", "--statefulset", "envoy-nats", "--out", filepath.Join(t.TempDir(), "r.json")},
		&stdout, &stderr, noStore(t), open, noStack(t), noCluster(t))
	if code != 2 || opened.Namespace != "envoy" || opened.StatefulSet != "envoy-nats" || opened.Kubectl != "kubectl" {
		t.Fatalf("exit %d, opened %+v; want 2 and envoy/envoy-nats through kubectl", code, opened)
	}
	if want := "envoy-infra routes record: no kubeconfig here\n"; stderr.String() != want {
		t.Errorf("stderr %q, want %q", stderr.String(), want)
	}
}

// If this test fails because it is brittle, delete it.
func TestRenderPrintsToStdout(t *testing.T) {
	var stdout, stderr bytes.Buffer
	args := []string{"render", "metric-filters", "--component", "nats-service", "--metric-namespace", "example/NATS",
		"--logical-name-prefix", "example-bus", "--json"}
	if code := run(context.Background(), args, &stdout, &stderr, noStore(t), noHub(t), noStack(t), noCluster(t)); code != 0 {
		t.Fatalf("exit %d, want 0; stderr %q", code, stderr.String())
	}
	if !strings.Contains(stdout.String(), `"logicalName": "example-bus-route-disconnect-filter"`) || stderr.Len() != 0 {
		t.Errorf("stdout %q, stderr %q; want the NATS service's filters and no stderr", stdout.String(), stderr.String())
	}
}

const calloutUsers = `"users": [
    {"name": "example-hub", "nkey": "UCVLUXHFBITELHZUNIQG35K5PGQJIP6RX4LUG32L5I22JL7VGXKJQ4BV", "publish": {"allow": ["notifications.>"], "deny": ["notifications.envoy.hold.barrier", "notifications.envoy.mailbox.hold.barrier"]}, "subscribe": {"allow": ["_INBOX.>"]}, "hasSeed": true},
    {"name": "example-sessions", "nkey": "UAZUULVPMGDGSEXFS26DBYEAMLBGWFX6HKOCQGIWTDBZARXTK3VRF5W5", "publish": {"allow": ["notifications.agent.>"]}, "subscribe": {"allow": ["_INBOX.>"]}},
    {"name": "example-auth", "nkey": "UD5BKU3BU7COAOUCXHGXWOSLNVLL4TEXCWPJHDUQE4C47ZNOYFOZVKUN", "publish": {"allow": ["$SYS._INBOX.>"]}, "subscribe": {"allow": ["$SYS.REQ.USER.AUTH"]}, "hasSeed": true}
  ]`

const calloutJSON = `"callout": {"issuer": "AB2TCXFBYSIN24KFPVJARBN5CHCL4ZCV5SBWSONTZ2WYXS3XTAEK6S3G", "xkey": "XBVCTZK3PV5Y7TBIVYTDZBP3O2YGHUUL7MMENN4DTZIREJCPGLTAF6EL", "serviceUser": "example-auth"}`

const startScriptWithout = `set -eu; printf '%s' '# x
authorization {
  users: [
    # example-hub
    {"nkey": "UCVLUXHFBITELHZUNIQG35K5PGQJIP6RX4LUG32L5I22JL7VGXKJQ4BV", "permissions": {"publish": {"allow": ["notifications.>"], "deny": ["notifications.envoy.hold.barrier", "notifications.envoy.mailbox.hold.barrier"]}, "subscribe": {"allow": ["_INBOX.>"]}}}
    # example-sessions
    {"nkey": "UAZUULVPMGDGSEXFS26DBYEAMLBGWFX6HKOCQGIWTDBZARXTK3VRF5W5", "permissions": {"publish": {"allow": ["notifications.agent.>"]}, "subscribe": {"allow": ["_INBOX.>"]}}}
    # example-auth
    {"nkey": "UD5BKU3BU7COAOUCXHGXWOSLNVLL4TEXCWPJHDUQE4C47ZNOYFOZVKUN", "permissions": {"publish": {"allow": ["$SYS._INBOX.>"]}, "subscribe": {"allow": ["$SYS.REQ.USER.AUTH"]}}}
  ]
}
# example-sessions: a client presenting no credential becomes this user
no_auth_user: "UAZUULVPMGDGSEXFS26DBYEAMLBGWFX6HKOCQGIWTDBZARXTK3VRF5W5"
' > /tmp/n.conf; exec nats-server --config /tmp/n.conf -js`

// If this test fails because it is brittle, delete it.
func TestRenderNatsStartScriptWithACallout(t *testing.T) {
	render := func(t *testing.T, authorization string) (string, string, int) {
		t.Helper()
		path := filepath.Join(t.TempDir(), "a.json")
		if err := os.WriteFile(path, []byte(authorization), 0o600); err != nil {
			t.Fatal(err)
		}
		var stdout, stderr bytes.Buffer
		args := []string{"render", "nats-start-script", "--authorization-file", path,
			"--config-header", "x", "--server-arg", "-js", "--config-path", "/tmp/n.conf"}
		code := run(context.Background(), args, &stdout, &stderr, noStore(t), noHub(t), noStack(t), noCluster(t))
		return stdout.String(), stderr.String(), code
	}

	t.Run("with a callout", func(t *testing.T) {
		stdout, stderr, code := render(t, `{`+calloutUsers+`, "noAuthUser": "example-sessions", `+calloutJSON+`}`)
		if code != 0 || stderr != "" {
			t.Fatalf("exit %d, stderr %q; want 0 and no stderr", code, stderr)
		}
		want := strings.Replace(startScriptWithout, "  ]\n}\n", "  ]\n"+
			"  auth_callout {\n"+
			`    issuer: "AB2TCXFBYSIN24KFPVJARBN5CHCL4ZCV5SBWSONTZ2WYXS3XTAEK6S3G"`+"\n"+
			`    auth_users: ["UCVLUXHFBITELHZUNIQG35K5PGQJIP6RX4LUG32L5I22JL7VGXKJQ4BV", "UAZUULVPMGDGSEXFS26DBYEAMLBGWFX6HKOCQGIWTDBZARXTK3VRF5W5", "UD5BKU3BU7COAOUCXHGXWOSLNVLL4TEXCWPJHDUQE4C47ZNOYFOZVKUN"]`+"\n"+
			`    xkey: "XBVCTZK3PV5Y7TBIVYTDZBP3O2YGHUUL7MMENN4DTZIREJCPGLTAF6EL"`+"\n"+
			"  }\n"+
			"  timeout: 2\n"+
			"}\n", 1)
		want = strings.Replace(want, "\n' > /tmp/n.conf", "\n"+
			`# a replica of the auth service that answers nothing is dropped from the callout'"'"'s queue group within 80 s`+"\n"+
			`ping_interval: "20s"`+"\n"+
			"ping_max: 2\n"+
			"' > /tmp/n.conf", 1)
		if stdout != want {
			t.Errorf("stdout:\n%s\nwant:\n%s", stdout, want)
		}
	})
	t.Run("without a callout", func(t *testing.T) {
		stdout, stderr, code := render(t, `{`+calloutUsers+`, "noAuthUser": "example-sessions"}`)
		if code != 0 || stderr != "" {
			t.Fatalf("exit %d, stderr %q; want 0 and no stderr", code, stderr)
		}
		if stdout != startScriptWithout {
			t.Errorf("stdout:\n%s\nwant:\n%s", stdout, startScriptWithout)
		}
	})
	refused := func(t *testing.T, authorization, want string) {
		t.Helper()
		stdout, stderr, code := render(t, authorization)
		want = "refused: --authorization-file: authorization: " + want + "\n"
		if code != 2 || stdout != "" || stderr != want {
			t.Errorf("exit %d, stdout %q, stderr %q; want exit 2, no stdout and stderr %q", code, stdout, stderr, want)
		}
	}
	t.Run("a callout without an xkey is refused", func(t *testing.T) {
		refused(t, `{`+calloutUsers+`, "callout": {"issuer": "AB2TCXFBYSIN24KFPVJARBN5CHCL4ZCV5SBWSONTZ2WYXS3XTAEK6S3G", "serviceUser": "example-auth"}}`,
			"callout.xkey is required: without it nats-server sends each connecting client's token to the auth service unsealed, on $SYS.REQ.USER.AUTH")
	})
	t.Run("private projects beside a session user are refused, naming it", func(t *testing.T) {
		refused(t, `{`+calloutUsers+`, "noAuthUser": "example-sessions", `+calloutJSON+`, "privateProjects": true}`,
			`privateProjects: users[1] "example-sessions" is noAuthUser: a client presenting no credential would become it while a project is private`)
	})
	t.Run("private projects beside a service user granted everything are refused, naming the entry", func(t *testing.T) {
		refused(t, `{"users": [{"name": "example-auth", "nkey": "UD5BKU3BU7COAOUCXHGXWOSLNVLL4TEXCWPJHDUQE4C47ZNOYFOZVKUN", "publish": {"allow": [">"], "deny": ["notifications.envoy.hold.barrier", "notifications.envoy.mailbox.hold.barrier", "$JS.FC.KV_envoy_context_records.>", "$JS.FC._.*.KV_envoy_context_records.>"]}, "subscribe": {"allow": [">"]}, "hasSeed": true}], `+
			calloutJSON+`, "privateProjects": true}`,
			`privateProjects: callout.serviceUser "example-auth": publish.allow[0] ">" is wider than the auth service's grant, which subscribes $SYS.REQ.USER.AUTH and publishes only its replies under $SYS._INBOX.; with a wider grant the service user is a client that connects past the auth service`)
	})
}

func TestAnInterruptDuringTheWriteEndsAsAnErrorAfterWriting(t *testing.T) {
	const name = "example/envoy/nats-nkey-seed-example-host-a"
	binary := buildCLI(t, "envoy-infra")
	putArrived, release := make(chan struct{}), make(chan struct{})
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.Copy(io.Discard, r.Body)
		w.Header().Set("Content-Type", "application/x-amz-json-1.1")
		switch r.Header.Get("X-Amz-Target") {
		case "secretsmanager.DescribeSecret":
			_, _ = w.Write([]byte(`{"ARN": "arn:aws:secretsmanager:us-east-1:000000000000:secret:` + name + `", "Name": "` + name + `"}`))
		case "secretsmanager.ListSecretVersionIds":
			_, _ = w.Write([]byte(`{"Versions": []}`))
		case "secretsmanager.PutSecretValue":
			close(putArrived)
			select {
			case <-r.Context().Done():
			case <-release:
			}
		default:
			t.Errorf("unexpected request %q", r.Header.Get("X-Amz-Target"))
			w.WriteHeader(http.StatusBadRequest)
		}
	}))
	defer server.Close()
	defer close(release)

	var stdout, stderr bytes.Buffer
	cmd := exec.Command(binary, "seed", "generate", "--store", "aws-secrets-manager", "--name", name, "--region", "us-east-1")
	cmd.Env = awsEnv(t, server.URL)
	cmd.Stdout, cmd.Stderr = &stdout, &stderr
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = cmd.Process.Kill() })
	testwait.Receive(t, "the PutSecretValue request the seed generate makes", putArrived)
	if err := cmd.Process.Signal(os.Interrupt); err != nil {
		t.Fatal(err)
	}
	err := cmd.Wait()
	var exit *exec.ExitError
	if !errors.As(err, &exit) || exit.ExitCode() != 1 {
		t.Fatalf("generate ended with %v, want exit 1; stdout %q, stderr %q", err, stdout.String(), stderr.String())
	}
	key, rest, _ := strings.Cut(strings.TrimPrefix(stdout.String(), "public key: "), "\n")
	if !core.IsUserPublicKey(key) || rest != "version id: unknown\n" {
		t.Errorf("stdout %q, want the public key and `version id: unknown`", stdout.String())
	}
	if want := "error after writing: put-secret-value " + name + " failed: canceled; whether a version was written is unknown, run check\n"; stderr.String() != want {
		t.Errorf("stderr %q, want %q", stderr.String(), want)
	}
}

func TestGenerateRefusesANullStdout(t *testing.T) {
	const name = "example/envoy/nats-nkey-seed-example-host-a"
	binary := buildCLI(t, "envoy-infra")
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		t.Errorf("generate made a call with a null stdout: %q", r.Header.Get("X-Amz-Target"))
		w.WriteHeader(http.StatusBadRequest)
	}))
	defer server.Close()
	env := awsEnv(t, server.URL)
	args := []string{"seed", "generate", "--store", "aws-secrets-manager", "--name", name, "--region", "us-east-1"}
	want := "refused: " + name + ": stdout is the null device, where the public key would be lost (a closed stdout is " +
		"one too: Go opens it on /dev/null); send stdout somewhere you can read. Nothing was written\n"
	for _, c := range []struct {
		name string
		cmd  *exec.Cmd
	}{
		{"stdout on /dev/null", exec.Command(binary, args...)},
		{"stdout closed", exec.Command("/bin/sh", append([]string{"-c", `exec "$0" "$@" >&-`, binary}, args...)...)},
	} {
		t.Run(c.name, func(t *testing.T) {
			var stderr bytes.Buffer
			c.cmd.Env, c.cmd.Stderr = env, &stderr
			err := c.cmd.Run()
			var exit *exec.ExitError
			if !errors.As(err, &exit) || exit.ExitCode() != 2 {
				t.Fatalf("generate ended with %v, want exit 2; stderr %q", err, stderr.String())
			}
			if stderr.String() != want {
				t.Errorf("stderr %q, want %q", stderr.String(), want)
			}
		})
	}
}

func TestWaitingItemsMetricsCommandServesMetadataOnly(t *testing.T) {
	monitor := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/jsz" || r.URL.Query().Get("streams") != "true" || r.URL.Query().Get("consumers") != "" {
			t.Errorf("unexpected metadata request: %s", r.URL)
		}
		_, _ = io.WriteString(w, `{"now":"2026-12-29T12:00:00Z","account_details":[{"id":"STORE","stream_detail":[{"name":"KV_envoy_waiting_items","config":{"max_bytes":1000},"state":{"messages":1,"bytes":100,"first_ts":"2026-12-29T10:00:00Z"}}]}]}`)
	}))
	defer monitor.Close()
	host, ports, err := testport.LoopbackPorts(1)
	if err != nil {
		t.Fatal(err)
	}
	address := net.JoinHostPort(host, strconv.Itoa(ports[0]))
	binary := buildCLI(t, "envoy-infra")
	process := cmdtest.Start(t, "waiting-items metrics", exec.Command(binary, "waiting-items-metrics", "--monitor", monitor.URL, "--account", "STORE", "--listen", address))
	text := testwait.Until(t, "the metrics command to serve", func() (string, bool) {
		response, err := http.Get("http://" + address + "/metrics")
		if err != nil {
			return err.Error(), false
		}
		defer response.Body.Close()
		body, err := io.ReadAll(response.Body)
		return string(body), err == nil && response.StatusCode == http.StatusOK
	})
	for _, line := range []string{"envoy_waiting_items_messages 1\n", "envoy_waiting_items_bytes 100\n", "envoy_waiting_items_oldest_age_seconds 7200\n"} {
		if !strings.Contains(text, line) {
			t.Errorf("metrics lack %q:\n%s", line, text)
		}
	}
	process.Terminate(t)
	process.WaitExit(t, "SIGTERM")
	var stderr bytes.Buffer
	wrong := exec.Command(binary, "waiting-items-metrics", "--monitor", monitor.URL, "--listen", address)
	wrong.Stderr = &stderr
	var exit *exec.ExitError
	if err := wrong.Run(); !errors.As(err, &exit) || exit.ExitCode() != 2 || !strings.Contains(stderr.String(), "--account") {
		t.Fatalf("wrong input: %v; stderr %q", err, stderr.String())
	}
}
