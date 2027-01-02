package buckets

import (
	"context"
	"crypto/rand"
	"encoding/base64"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nats-io/jwt/v2"
	natsgo "github.com/nats-io/nats.go"
	"github.com/nats-io/nkeys"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/natscred"
)

const (
	loginBound  = 20 * time.Second
	createBound = 3 * refusalRetry
)

func noCredential(string) (string, bool) { return "", false }

func bucketsGrant() testnats.Grant {
	publish, subscribe := Grant()
	return testnats.Grant{Publish: testnats.GrantRules{Allow: publish}, Subscribe: testnats.GrantRules{Allow: subscribe}}
}

func bucketsService(token string) testnats.GrantedUser {
	return testnats.GrantedUser{User: natscred.ServiceUser, Password: token, Grant: bucketsGrant()}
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

func runCreateWithin(t *testing.T, env func(string) (string, bool), args ...string) (int, string, string) {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), createBound)
	defer cancel()
	run, client := noProof(t)
	var stdout, stderr strings.Builder
	code := command(ctx, clock.Real(), env, args, &stdout, &stderr, run, client)
	return code, stdout.String(), stderr.String()
}

func platformToken(expiry time.Time) string {
	part := func(claims string) string { return base64.RawURLEncoding.EncodeToString([]byte(claims)) }
	return part(`{"alg":"none"}`) + "." + part(fmt.Sprintf(`{"sub":"buckets-%s","exp":%d}`, rand.Text(), expiry.Unix())) + "." + part("unsigned")
}

type hubLogin struct {
	name, token string
	admitted    bool
}

type calloutHub struct {
	url    string
	logins chan hubLogin

	mu     sync.Mutex
	admits map[string]bool
}

func startCalloutHub(t *testing.T, tokens ...string) *calloutHub {
	t.Helper()
	keys := testnats.NewCalloutKeys(t)
	_, url := testnats.StartWithCalloutServer(t, keys)
	h := &calloutHub{url: url, logins: make(chan hubLogin, 64)}
	h.admitOnly(tokens...)
	issuer, err := nkeys.FromSeed([]byte(keys.IssuerSeed))
	if err != nil {
		t.Fatalf("read the callout issuer's seed: %v", err)
	}
	curve, err := nkeys.FromSeed([]byte(keys.XKeySeed))
	if err != nil {
		t.Fatalf("read the callout's curve seed: %v", err)
	}
	service, err := natsgo.Connect(url, testnats.SeedOption(t, keys.ServiceSeed), natsgo.NoReconnect())
	if err != nil {
		t.Fatalf("connect as the callout service: %v", err)
	}
	t.Cleanup(service.Close)
	publish, subscribe := Grant()
	if _, err := service.Subscribe("$SYS.REQ.USER.AUTH", func(msg *natsgo.Msg) {
		serverKey := msg.Header.Get("Nats-Server-Xkey")
		opened, err := curve.Open(msg.Data, serverKey)
		if err != nil {
			t.Errorf("open a login request: %v", err)
			return
		}
		request, err := jwt.DecodeAuthorizationRequestClaims(string(opened))
		if err != nil {
			t.Errorf("read a login request: %v", err)
			return
		}
		login := hubLogin{name: request.ConnectOptions.Name, token: request.ConnectOptions.Password}
		h.mu.Lock()
		login.admitted = request.ConnectOptions.Username == natscred.ServiceUser && h.admits[login.token]
		h.mu.Unlock()
		response := jwt.NewAuthorizationResponseClaims(request.UserNkey)
		response.Audience = request.Server.ID
		if login.admitted {
			user := jwt.NewUserClaims(request.UserNkey)
			user.Audience = "$G"
			user.Pub.Allow.Add(publish...)
			user.Sub.Allow.Add(subscribe...)
			if response.Jwt, err = user.Encode(issuer); err != nil {
				t.Errorf("sign a login's user: %v", err)
				return
			}
		} else {
			response.Error = "the test admits no such login"
		}
		answer, err := response.Encode(issuer)
		if err != nil {
			t.Errorf("sign a login's answer: %v", err)
			return
		}
		sealed, err := curve.Seal([]byte(answer), serverKey)
		if err != nil {
			t.Errorf("seal a login's answer: %v", err)
			return
		}
		_ = msg.Respond(sealed)
		select {
		case h.logins <- login:
		default:
		}
	}); err != nil {
		t.Fatalf("answer logins: %v", err)
	}
	if err := service.Flush(); err != nil {
		t.Fatalf("flush the callout's subscription: %v", err)
	}
	return h
}

func (h *calloutHub) admitOnly(tokens ...string) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.admits = map[string]bool{}
	for _, token := range tokens {
		h.admits[token] = true
	}
}

func (h *calloutHub) awaitAdmitted(t *testing.T, what, token string) {
	t.Helper()
	end := time.Now().Add(loginBound)
	var seen []string
	for {
		login, ok := testwait.Within(h.logins, time.Until(end))
		if !ok {
			t.Fatalf("no login of the command's own connection with %s came within %s; logins seen: %v", what, loginBound, seen)
		}
		if login.token == token && login.admitted && !strings.HasSuffix(login.name, " probe") {
			return
		}
		seen = append(seen, fmt.Sprintf("%q admitted=%t with the token %s", login.name, login.admitted, tokenName(login.token, token)))
	}
}

func tokenName(token, awaited string) string {
	if token == awaited {
		return "awaited"
	}
	return "another"
}

func connectAsBuckets(t *testing.T, url, file string) *bus.Client {
	t.Helper()
	inbox, _ := inboxOption(InboxPrefix)
	var stderr strings.Builder
	nc := connect(t.Context(), &stderr, url, natscred.ServiceFile(file, "--token-file"),
		append(inbox, bus.WithEnvironment(operatorEnvironment(noCredential)), bus.WithName(t.Name()))...)
	if nc == nil {
		t.Fatalf("connect as the buckets service: %s", stderr.String())
	}
	t.Cleanup(nc.Close)
	if stderr.Len() != 0 {
		t.Fatalf("connect wrote to standard error: %s", stderr.String())
	}
	return nc
}

func metadataServer(t *testing.T, audience, token string) *atomic.Int64 {
	t.Helper()
	var asked atomic.Int64
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		asked.Add(1)
		if r.URL.Path != "/computeMetadata/v1/instance/service-accounts/default/identity" || r.Header.Get("Metadata-Flavor") != "Google" ||
			r.URL.Query().Get("audience") != audience {
			http.NotFound(w, r)
			return
		}
		_, _ = fmt.Fprint(w, token)
	}))
	t.Cleanup(server.Close)
	t.Setenv("GCE_METADATA_HOST", strings.TrimPrefix(server.URL, "http://"))
	return &asked
}

func TestTheBucketsServiceRunsCreateAndCheckWithItsTokenFile(t *testing.T) {
	t.Parallel()
	token := "buckets-token-" + rand.Text()
	hub := testnats.StartGranted(t, bucketsService(token))
	_, js := jetStream(t, hub.AdminURL)
	file := filepath.Join(t.TempDir(), "token")
	writeToken(t, file, token)
	create := []string{"create", "--nats", hub.URL(), "--bucket", bus.KnownSessionBucket}

	if code, stdout, stderr := runCreateWithin(t, noCredential, create...); code != 1 || stdout != "" || !strings.Contains(strings.ToLower(stderr), "authorization violation") {
		t.Fatalf("control: create with no credential = %d, want 1 and the server's refusal\nstdout: %s\nstderr: %s", code, stdout, stderr)
	}
	code, stdout, stderr := runCreateWithin(t, noCredential, append(create, "--token-file", file)...)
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

func TestTheBucketsServiceRunsCreateWithItsGoogleIdentityToken(t *testing.T) {
	// Not parallel: it sets GCE_METADATA_HOST, an environment variable of the whole process (t.Setenv).
	const audience = "https://buckets.example"
	token := "google-token-" + rand.Text()
	asked := metadataServer(t, audience, token)
	hub := testnats.StartGranted(t, bucketsService(token))
	_, js := jetStream(t, hub.AdminURL)

	code, stdout, stderr := runCreateWithin(t, noCredential, "create", "--nats", hub.URL(), "--bucket", bus.KnownSessionBucket, "--google-audience", audience)
	if want := "created " + bus.KnownSessionBucket + " (1 copies)" + uncertainCreateSuffix; code != 0 || stdout != want || stderr != "" {
		t.Fatalf("create as the buckets service with its Google identity token = %d, want 0, %q and nothing on standard error\nstdout: %s\nstderr: %s", code, want, stdout, stderr)
	}
	streamOf(t, js, bus.KnownSessionBucket)
	if asked.Load() == 0 {
		t.Fatal("the create asked the metadata server nothing")
	}
}

func TestTheBucketsServiceReadsItsTokenAgainAtEachLogin(t *testing.T) {
	t.Parallel()
	first, second := "buckets-token-"+rand.Text(), "buckets-token-"+rand.Text()
	hub := startCalloutHub(t, first)
	file := filepath.Join(t.TempDir(), "token")
	writeToken(t, file, first)
	nc := connectAsBuckets(t, hub.url, file)
	hub.awaitAdmitted(t, "the first token", first)
	relogged := nc.Conn.StatusChanged(natsgo.CONNECTED)
	defer nc.Conn.RemoveStatusListener(relogged)

	writeToken(t, file, second)
	hub.admitOnly(second)
	if err := nc.Conn.ForceReconnect(); err != nil {
		t.Fatalf("reconnect: %v", err)
	}
	hub.awaitAdmitted(t, "the token renamed into place", second)
	if _, ok := testwait.Within(relogged, loginBound); !ok {
		t.Fatalf("the connection did not read itself connected within %s of the login with the token renamed into place", loginBound)
	}
}

func TestTheBucketsKeeperLogsInAgainWithARenewedTokenBeforeTheLoginEnds(t *testing.T) {
	t.Parallel()
	now := time.Now()
	ending, renewed := platformToken(now.Add(natscred.ShortestDrawnToken+30*time.Second)), platformToken(now.Add(time.Hour))
	hub := startCalloutHub(t, ending, renewed)
	file := filepath.Join(t.TempDir(), "token")
	writeToken(t, file, ending)
	nc := connectAsBuckets(t, hub.url, file)
	hub.awaitAdmitted(t, "the token that ends soon", ending)
	relogged := nc.Conn.StatusChanged(natsgo.CONNECTED)
	defer nc.Conn.RemoveStatusListener(relogged)

	writeToken(t, file, renewed)
	hub.awaitAdmitted(t, "the renewed token, with no disconnect by the hub and no reconnect by the test", renewed)
	if _, ok := testwait.Within(relogged, loginBound); !ok {
		t.Fatalf("the connection did not read itself connected within %s of the login with the renewed token", loginBound)
	}
}

func TestAServiceTokenFlagRefusesANATSURLThatCarriesACredential(t *testing.T) {
	// Not parallel: it sets GCE_METADATA_HOST, an environment variable of the whole process (t.Setenv).
	const audience = "https://buckets.example"
	asked := metadataServer(t, audience, "google-token-"+rand.Text())
	password := "other-password-" + rand.Text()
	hub := testnats.StartGranted(t, testnats.GrantedUser{User: "other", Password: password, Grant: bucketsGrant()})
	_, js := jetStream(t, hub.AdminURL)
	withCredential := "nats://other:" + password + "@" + strings.TrimPrefix(hub.URL(), "nats://")
	absent := filepath.Join(t.TempDir(), "absent")

	for _, flags := range [][]string{{"--token-file", absent}, {"--google-audience", audience}} {
		t.Run(flags[0], func(t *testing.T) {
			code, stdout, stderr := runCreateWithin(t, noCredential, append([]string{"create", "--nats", withCredential, "--bucket", bus.KnownSessionBucket}, flags...)...)
			want := "envoy-infra buckets: " + flags[0] + " signs in as the buckets service, and the --nats URL carries a user name or password, which the NATS client would present in place of the service's token (not echoed): give the URL without it\n"
			if code != 2 || stdout != "" || stderr != want {
				t.Fatalf("create with %s and a URL that carries a credential = %d, want 2 and only %q\nstdout: %s\nstderr: %s", flags[0], code, want, stdout, stderr)
			}
			if strings.Contains(stderr, password) {
				t.Fatalf("the refusal echoes the URL's password: %s", stderr)
			}
		})
	}
	if n := asked.Load(); n != 0 {
		t.Fatalf("the refused runs asked the metadata server %d times, want none", n)
	}
	if _, err := js.StreamInfo("KV_" + bus.KnownSessionBucket); err == nil {
		t.Fatalf("a refused run made KV_%s", bus.KnownSessionBucket)
	}

	code, stdout, stderr := runCreateWithin(t, noCredential, "create", "--nats", withCredential, "--bucket", bus.KnownSessionBucket)
	if code != 0 {
		t.Fatalf("control: create as the URL's user = %d, want 0: its credential signs in\nstdout: %s\nstderr: %s", code, stdout, stderr)
	}
}

func TestAServiceTokenIsReadOnlyAfterTheURLIsChecked(t *testing.T) {
	// Not parallel: it sets GCE_METADATA_HOST, an environment variable of the whole process (t.Setenv).
	const audience = "https://buckets.example"
	asked := metadataServer(t, audience, "google-token-"+rand.Text())
	absent := filepath.Join(t.TempDir(), "absent")
	for _, flags := range [][]string{{"--token-file", absent}, {"--google-audience", audience}} {
		t.Run(flags[0], func(t *testing.T) {
			code, stdout, stderr := runCreateWithin(t, noCredential, append([]string{"create", "--nats", "nats://127.0.0.1:not-a-port", "--bucket", bus.KnownSessionBucket}, flags...)...)
			if code != 1 || stdout != "" || stderr != unreadableURL+"\n" {
				t.Fatalf("create with %s and a URL that does not parse = %d, want 1 and only %q\nstdout: %s\nstderr: %s", flags[0], code, unreadableURL, stdout, stderr)
			}
		})
	}
	if n := asked.Load(); n != 0 {
		t.Fatalf("the runs with a URL that does not parse asked the metadata server %d times, want none", n)
	}
}

func TestTheServiceTokenFlagsRefuseAnotherIdentity(t *testing.T) {
	t.Parallel()
	seed, _ := testnats.User(t)
	dir := t.TempDir()
	file := filepath.Join(dir, "token")
	writeToken(t, file, "unread-token")
	const url = "nats://127.0.0.1:4222"
	const notRegular = "--token-file names no regular file, and a read of anything else, such as a named pipe, can wait without end: name the file that holds the token"
	for _, row := range []struct {
		name string
		env  func(string) (string, bool)
		args []string
		want string
	}{
		{"both flags", noCredential, []string{"--token-file", file, "--google-audience", "https://buckets"},
			"--token-file and --google-audience are both set; a run connects to NATS as one identity, so give one"},
		{"an empty --token-file", noCredential, []string{"--token-file="}, "--token-file is set but names no file"},
		{"a directory", noCredential, []string{"--token-file", dir}, notRegular},
		{"a character device", noCredential, []string{"--token-file", os.DevNull}, notRegular},
		{"an empty --google-audience", noCredential, []string{"--google-audience", "  "}, "--google-audience is set but empty"},
		{"--break-glass", noCredential, []string{"--token-file", file, "--break-glass", "--operator", "oncall", "--bucket", bus.SessionBucket},
			"--token-file signs in as the buckets service, and --break-glass runs as a listener's user from the environment: leave one off"},
		{"a seed in the environment", testnats.SeedOnly(seed), []string{"--token-file", file},
			"--token-file signs in as the buckets service, and NATS_NKEY_SEED is set in the environment; a run connects to NATS as one identity, so unset it"},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			code, stdout, stderr := runCreateWithin(t, row.env, append([]string{"create", "--nats", url}, row.args...)...)
			if code != 2 || stdout != "" || stderr != "envoy-infra buckets: "+row.want+"\n" {
				t.Fatalf("create with %v = %d, want 2 and only %q\nstdout: %s\nstderr: %s", row.args, code, row.want, stdout, stderr)
			}
			if strings.Contains(stderr, seed) {
				t.Fatalf("the refusal echoes the environment's seed: %s", stderr)
			}
		})
	}
	for _, variable := range []string{"NATS_NKEY_SEED_FILE", "NATS_NKEY_SEED", "NATS_SERVICE_TOKEN_FILE", "NATS_SERVICE_GOOGLE_AUDIENCE"} {
		for _, flags := range [][]string{{"--token-file", file}, {"--google-audience", "https://buckets"}} {
			t.Run(variable+" with "+flags[0], func(t *testing.T) {
				t.Parallel()
				env := func(name string) (string, bool) {
					if name == variable {
						return "set", true
					}
					return "", false
				}
				code, _, stderr := runCreateWithin(t, env, append([]string{"create", "--nats", url}, flags...)...)
				if want := flags[0] + " signs in as the buckets service, and " + variable + " is set in the environment"; code != 2 || !strings.Contains(stderr, want) {
					t.Fatalf("create with %s set = %d, want 2 and %q\n%s", variable, code, want, stderr)
				}
			})
		}
	}
}

func TestATokenFileItCannotUseConnectsToNothingAndIsNotEchoed(t *testing.T) {
	t.Parallel()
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
			t.Parallel()
			code, stdout, stderr := runCreateWithin(t, noCredential, "create", "--nats", hub.URL(), "--token-file", row.file, "--bucket", bus.SessionBucket)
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
