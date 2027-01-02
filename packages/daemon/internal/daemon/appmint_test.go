package daemon

import (
	"context"
	"crypto/rand"
	"crypto/rsa"
	"crypto/x509"
	"encoding/base64"
	"encoding/json"
	"encoding/pem"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"maps"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/daemon/internal/appauth"
	"github.com/cybermonklabs/legion/packages/daemon/internal/bootprobe"
	"github.com/cybermonklabs/legion/packages/daemon/internal/config"
	"github.com/cybermonklabs/legion/packages/daemon/internal/githubtest"
	"github.com/cybermonklabs/legion/packages/daemon/internal/runtime/fake"
	"github.com/cybermonklabs/legion/packages/daemon/internal/testwait"
)

type gitHubStandIn struct {
	mu          sync.Mutex
	discoveries map[string]int
	exchanges   int
}

func (g *gitHubStandIn) Discoveries() map[string]int {
	g.mu.Lock()
	defer g.mu.Unlock()
	return maps.Clone(g.discoveries)
}

func (g *gitHubStandIn) Exchanges() int {
	g.mu.Lock()
	defer g.mu.Unlock()
	return g.exchanges
}

func jwtIssuer(t *testing.T, r *http.Request) string {
	t.Helper()
	parts := strings.Split(strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer "), ".")
	if len(parts) != 3 {
		t.Errorf("installation discovery without an App JWT: %q", r.Header.Get("Authorization"))
		return ""
	}
	payload, err := base64.RawURLEncoding.DecodeString(parts[1])
	var claims struct {
		Issuer string `json:"iss"`
	}
	if err == nil {
		err = json.Unmarshal(payload, &claims)
	}
	if err != nil {
		t.Errorf("decode the App JWT: %v", err)
	}
	return claims.Issuer
}

func appTokens(t *testing.T, discover func(w http.ResponseWriter, r *http.Request, app string, n int)) (*appauth.Manager, *gitHubStandIn) {
	t.Helper()
	return appTokensWith(t, discover, nil)
}

func appTokensWith(t *testing.T, discover func(w http.ResponseWriter, r *http.Request, app string, n int), answer func(w http.ResponseWriter, r *http.Request) bool) (*appauth.Manager, *gitHubStandIn) {
	t.Helper()
	key, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}
	privatePEM := string(pem.EncodeToMemory(&pem.Block{Type: "RSA PRIVATE KEY", Bytes: x509.MarshalPKCS1PrivateKey(key)}))
	return appTokensFor(t, config.GitHubApps{
		Implement: config.GitHubApp{AppID: "1", PrivateKey: privatePEM},
		Review:    config.GitHubApp{AppID: "2", PrivateKey: privatePEM},
	}, discover, answer)
}

func appTokensFor(t *testing.T, apps config.GitHubApps, discover func(w http.ResponseWriter, r *http.Request, app string, n int), answer func(w http.ResponseWriter, r *http.Request) bool) (*appauth.Manager, *gitHubStandIn) {
	t.Helper()
	standIn := &gitHubStandIn{discoveries: map[string]int{}}
	server := githubtest.Serve(t, githubtest.Spec{Handle: func(w http.ResponseWriter, r *http.Request) {
		if answer != nil && answer(w, r) {
			return
		}
		switch {
		case r.URL.Path == "/app/installations":
			app := jwtIssuer(t, r)
			standIn.mu.Lock()
			standIn.discoveries[app]++
			n := standIn.discoveries[app]
			standIn.mu.Unlock()
			discover(w, r, app, n)
		case strings.HasSuffix(r.URL.Path, "/installation"):
			fmt.Fprint(w, `{"id":77}`)
		case strings.HasSuffix(r.URL.Path, "/access_tokens"):
			standIn.mu.Lock()
			standIn.exchanges++
			standIn.mu.Unlock()
			mintedToken(w, "installation-token", exchangeBody(t, r))
		case strings.HasPrefix(r.URL.Path, "/app/installations/"):
			fmt.Fprint(w, `{"id":77,"permissions":{"actions":"write","checks":"write","contents":"write","metadata":"read","pull_requests":"write","statuses":"write","workflows":"write"}}`)
		case r.URL.Path == "/app":
			fmt.Fprintf(w, `{"slug":"legion-test-%s"}`, jwtIssuer(t, r))
		case strings.HasPrefix(r.URL.Path, "/users/"):
			fmt.Fprint(w, `{"id":42}`)
		default:
			githubtest.Unexpected(t, w, r)
		}
	}})
	return appauth.New(apps, appauth.Options{BaseURL: server.URL, HTTPClient: server.Client()}), standIn
}

func quickAppMints() *appCallBounds {
	calls := productionAppCalls()
	calls.attempt, calls.retry = 500*time.Millisecond, bootprobe.Retry{Initial: 10 * time.Millisecond, Max: 10 * time.Millisecond, Attempts: 3}
	return &calls
}

func installed(w http.ResponseWriter) {
	fmt.Fprint(w, `[{"id":77,"account":{"login":"acme"}}]`)
}

func bootsOn(t *testing.T, cfg config.Config, tokens appauth.Source, calls *appCallBounds, within time.Duration, log *slog.Logger) error {
	t.Helper()
	return bootsOrExitsOn(t, cfg, tokens, repositoriesGitHub(t), within, log, calls)
}

func bootsOrExitsOn(t *testing.T, cfg config.Config, tokens appauth.Source, githubAPI string, within time.Duration, log *slog.Logger, calls *appCallBounds, tune ...func(*overrides)) error {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	o := overrides{
		listen:         heldListen,
		runtime:        fakeRuntime(fake.NewRuntime(), &built{}).runtime,
		clock:          stillClock{},
		workflowTokens: tokens,
		githubAPI:      githubAPI,
		appCalls:       calls,
		owedRest:       testOwedPassRest,
	}
	for _, apply := range tune {
		apply(&o)
	}
	go func() { done <- run(ctx, cfg, log, bootEnviron(cfg, o)) }()
	stopped := false
	t.Cleanup(func() {
		cancel()
		if stopped {
			return
		}
		select {
		case err := <-done:
			if err != nil {
				t.Errorf("run after the test: %v", err)
			}
		case <-time.After(15 * time.Second):
			t.Error("daemon did not stop")
		}
	})
	var exited error
	answered := testwait.Holds(within, 20*time.Millisecond, func() bool {
		select {
		case err := <-done:
			stopped = true
			if err == nil {
				t.Fatal("run returned nil before the daemon answered /healthz")
			}
			exited = err
			return true
		default:
		}
		if response, err := pollClient.Get("http://127.0.0.1:" + strconv.Itoa(cfg.Port) + "/healthz"); err == nil {
			response.Body.Close()
			if response.StatusCode == http.StatusOK {
				return true
			}
		}
		return false
	})
	if exited != nil {
		return exited
	}
	if !answered {
		t.Fatalf("the daemon neither answered /healthz nor exited within %s", within)
	}
	return nil
}

func TestABootRunsItsKeyProofAgainAfterAGitHubRequestOutlastsAnAttempt(t *testing.T) {
	t.Parallel()
	calls := quickAppMints()
	held := calls.attempt + calls.attempt/2
	tokens, standIn := appTokens(t, func(w http.ResponseWriter, r *http.Request, app string, n int) {
		if app == "1" && n == 1 {
			select {
			case <-time.After(held):
			case <-r.Context().Done():
				return
			}
		}
		installed(w)
	})
	var logged syncBuffer
	if err := bootsOn(t, workflowConfig(t, workflowNATS(t)), tokens, calls, 60*time.Second, slog.New(slog.NewJSONHandler(&logged, nil))); err != nil {
		t.Fatalf("boot = %v, want the key proof run again after the attempt GitHub's request outlasted", err)
	}
	if got := standIn.Discoveries(); !maps.Equal(got, map[string]int{"1": 1, "2": 1}) {
		t.Errorf("installation discoveries by App = %v, want one of each: the second attempt joins the implement App's read in flight", got)
	}
	retried := warnLinesNaming(logged.String(), "boot probe failed transiently", `"probe":"GitHub App key proof"`)
	if len(retried) != 1 {
		t.Fatalf("the key proof was said transient %d times, want once: the attempt its bound ended, then the one that passed", len(retried))
	}
	if !strings.Contains(retried[0], context.DeadlineExceeded.Error()) {
		t.Errorf("the transient attempt's line = %s, want it naming the attempt's deadline", retried[0])
	}
}

func TestABootRefusesADefinitiveGitHubAnswerAtOnce(t *testing.T) {
	t.Parallel()
	calls := quickAppMints()
	tokens, standIn := appTokens(t, func(w http.ResponseWriter, r *http.Request, _ string, _ int) {
		http.Error(w, `{"message":"A JSON web token could not be decoded"}`, http.StatusUnauthorized)
	})
	err := bootsOn(t, workflowConfig(t, workflowNATS(t)), tokens, calls, 60*time.Second, quietLogger())
	if err == nil || !strings.Contains(err.Error(), "prove the implement App's key by reading its installations: ") || !strings.Contains(err.Error(), "(401)") {
		t.Fatalf("boot = %v, want the refusal naming the implement App's key proof and GitHub's 401", err)
	}
	if got := standIn.Discoveries(); !maps.Equal(got, map[string]int{"1": 1}) {
		t.Errorf("installation discoveries by App = %v, want the implement App's one: a 401 is not asked again", got)
	}
}

var reviewSet = map[string]string{"actions": "write", "attestations": "read", "checks": "read", "contents": "write", "issues": "write",
	"metadata": "read", "pull_requests": "write", "security_events": "write", "statuses": "read", "workflows": "write"}

func githubAppsOf(t *testing.T, block string) config.GitHubApps {
	t.Helper()
	dir := t.TempDir()
	key, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}
	keyFile, token, path := filepath.Join(dir, "key.pem"), filepath.Join(dir, "dispatch-token"), filepath.Join(dir, "legion.yaml")
	for file, text := range map[string]string{
		keyFile: string(pem.EncodeToMemory(&pem.Block{Type: "RSA PRIVATE KEY", Bytes: x509.MarshalPKCS1PrivateKey(key)})),
		token:   "dispatch-token\n",
		path: "project: DEMO\nstate_dir: " + filepath.Join(dir, "state") + "\npostgres_dsn: postgres://legion@127.0.0.1:5432/legion\n" +
			"dispatch_url: http://127.0.0.1:8080\ndispatch_token_file: " + token + "\nprojects:\n  DEMO: {}\nnats_urls: [nats://127.0.0.1:4222]\n" +
			strings.ReplaceAll(block, "KEY", keyFile),
	} {
		if err := os.WriteFile(file, []byte(text), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	cfg, err := config.Load(path, func(string) string { return "" })
	if err != nil {
		t.Fatalf("load the github_apps block: %v", err)
	}
	return cfg.GitHubApps
}

func bootAndMintTheReviewSet(t *testing.T) {
	for name, tc := range map[string]struct {
		block       string
		oneApp      bool
		discoveries map[string]int
		reviewApp   string
	}{
		"today's file, two Apps": {
			block:       "github_apps:\n  implement:\n    app_id: \"1\"\n    private_key_command: cat KEY\n  review:\n    app_id: \"2\"\n    private_key_command: cat KEY\n",
			discoveries: map[string]int{"1": 1, "2": 1}, reviewApp: "2",
		},
		"one App, the review role left out": {
			block:  "github_apps:\n  one_app_for_both_roles: true\n  implement:\n    app_id: \"5341240\"\n    private_key_command: cat KEY\n",
			oneApp: true, discoveries: map[string]int{"5341240": 1}, reviewApp: "5341240",
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			var mu sync.Mutex
			var issuers []string
			var asked []map[string]string
			cfg := workflowConfig(t, workflowNATS(t))
			cfg.GitHubApps = githubAppsOf(t, tc.block)
			tokens, standIn := appTokensFor(t, cfg.GitHubApps, discoveredOnAcme, func(w http.ResponseWriter, r *http.Request) bool {
				switch {
				case strings.HasSuffix(r.URL.Path, "/access_tokens"):
					permissions := exchangeBody(t, r)
					mu.Lock()
					issuers, asked = append(issuers, jwtIssuer(t, r)), append(asked, permissions)
					mu.Unlock()
					mintedToken(w, "installation-token", permissions)
				case strings.HasPrefix(r.URL.Path, "/app/installations/"):
					fmt.Fprint(w, `{"id":77,"permissions":{"actions":"write","attestations":"read","checks":"write","contents":"write","issues":"write","metadata":"read","pull_requests":"write","security_events":"write","statuses":"write","workflows":"write"}}`)
				default:
					return false
				}
				return true
			})
			var logged syncBuffer
			if err := bootsOn(t, cfg, tokens, quickAppMints(), 60*time.Second, slog.New(slog.NewJSONHandler(&logged, nil))); err != nil {
				t.Fatalf("boot = %v, want the daemon up", err)
			}
			if got := standIn.Discoveries(); !maps.Equal(got, tc.discoveries) {
				t.Errorf("installation discoveries by App = %v, want %v", got, tc.discoveries)
			}
			if record := bootLine(t, logged.String()); record["project"] != cfg.Project || record["one_app_for_both_roles"] != tc.oneApp {
				t.Errorf("the boot line = %v, want project %s and one_app_for_both_roles %t", record, cfg.Project, tc.oneApp)
			}
			if _, err := tokens.Token(context.Background(), appauth.Review, "acme"); err != nil {
				t.Fatalf("mint the review role's lease on acme: %v", err)
			}
			mu.Lock()
			defer mu.Unlock()
			minted := false
			for i, issuer := range issuers {
				minted = minted || issuer == tc.reviewApp && maps.Equal(asked[i], reviewSet)
			}
			if !minted {
				t.Errorf("GitHub minted for Apps %q asking %v, want a mint by App %s asking the review role's set %v", issuers, asked, tc.reviewApp, reviewSet)
			}
		})
	}
}

func TestABootGivesBothAppsKeyProofsOneRetryBudget(t *testing.T) {
	t.Parallel()
	calls := quickAppMints()
	tokens, standIn := appTokens(t, func(w http.ResponseWriter, r *http.Request, app string, n int) {
		if app == "1" && n > 2 {
			installed(w)
			return
		}
		http.Error(w, "{}", http.StatusBadGateway)
	})
	err := bootsOn(t, workflowConfig(t, workflowNATS(t)), tokens, calls, 60*time.Second, quietLogger())
	if err == nil || !strings.Contains(err.Error(), "retry budget (3 attempts)") || !strings.Contains(err.Error(), "review App") {
		t.Fatalf("boot = %v, want the refusal after the one budget's three attempts, naming the review App's key proof", err)
	}
	if got := standIn.Discoveries(); !maps.Equal(got, map[string]int{"1": 3, "2": 1}) {
		t.Errorf("installation discoveries by App = %v, want the implement App's three and the review App's one", got)
	}
}

type refusingMints struct {
	*appauth.Manager
	log io.Writer
}

const leaseAskedLine = "test: the token source was asked for a lease"

func (m *refusingMints) Token(_ context.Context, role appauth.AppRole, owner string) (appauth.Lease, error) {
	return m.refuse(role, owner)
}

func (m *refusingMints) ReadToken(_ context.Context, role appauth.AppRole, owner string) (appauth.Lease, error) {
	return m.refuse(role, owner)
}

func (m *refusingMints) refuse(role appauth.AppRole, owner string) (appauth.Lease, error) {
	if m.log != nil {
		fmt.Fprintf(m.log, "{\"msg\":%q,\"app\":%q,\"owner\":%q}\n", leaseAskedLine, role, owner)
	}
	return appauth.Lease{}, errors.New("this token source mints no lease")
}

func linesBeforeServing(logged, msg string) []string {
	var lines []string
	for line := range strings.SplitSeq(logged, "\n") {
		if strings.Contains(line, `"msg":"legion workflow boot stage"`) && strings.Contains(line, `"stage":"api"`) {
			return lines
		}
		if strings.Contains(line, `"msg":"`+msg+`"`) {
			lines = append(lines, line)
		}
	}
	return lines
}

func TestTheBootProvesEachAppKeyWithItsInstallations(t *testing.T) {
	t.Parallel()
	t.Run("each App's key is proved and nothing is minted", func(t *testing.T) {
		calls := quickAppMints()
		manager, standIn := appTokens(t, func(w http.ResponseWriter, _ *http.Request, _ string, _ int) { installed(w) })
		var logged syncBuffer
		tokens := &refusingMints{Manager: manager, log: &logged}
		cfg := workflowConfigOn(t, workflowNATS(t), liveTreeBoard)
		seedLiveTreeOn(t, cfg, "acme/widgets")
		if err := bootsOn(t, cfg, tokens, calls, 60*time.Second, slog.New(slog.NewJSONHandler(&logged, nil))); err != nil {
			t.Fatalf("boot = %v, want the daemon up: the boot mints no token, so a source that refuses every mint stops nothing", err)
		}
		if got := standIn.Discoveries(); !maps.Equal(got, map[string]int{"1": 1, "2": 1}) {
			t.Errorf("installation discoveries by App = %v, want one each: the key proof of the implement App (1) and the review App (2)", got)
		}
		if asked := linesBeforeServing(logged.String(), leaseAskedLine); len(asked) != 0 {
			t.Errorf("the boot asked the token source for %d leases before it served, want none: %q", len(asked), asked)
		}
		if exchanged := standIn.Exchanges(); exchanged != 0 {
			t.Errorf("GitHub was asked for %d installation tokens, want none", exchanged)
		}
		if warned := warnLinesNaming(logged.String(), "a GitHub App is installed on no account"); len(warned) != 0 {
			t.Errorf("the boot warned %q, want nothing: both Apps are installed on acme", warned)
		}
	})

	t.Run("a refused key stops the boot, naming the App", func(t *testing.T) {
		calls := quickAppMints()
		manager, standIn := appTokens(t, func(w http.ResponseWriter, _ *http.Request, app string, _ int) {
			if app == "2" {
				http.Error(w, `{"message":"A JSON web token could not be decoded"}`, http.StatusUnauthorized)
				return
			}
			installed(w)
		})
		err := bootsOn(t, workflowConfig(t, workflowNATS(t)), &refusingMints{Manager: manager}, calls, 60*time.Second, quietLogger())
		if err == nil || !strings.Contains(err.Error(), "prove the review App's key by reading its installations: ") || !strings.Contains(err.Error(), "(401)") {
			t.Fatalf("boot = %v, want the refusal naming the review App's key proof and GitHub's 401", err)
		}
		if got := standIn.Discoveries(); !maps.Equal(got, map[string]int{"1": 1, "2": 1}) {
			t.Errorf("installation discoveries by App = %v, want one each: a 401 is not asked again", got)
		}
	})

	t.Run("an App with no installation boots, with one WARN line naming it", func(t *testing.T) {
		calls := quickAppMints()
		manager, _ := appTokens(t, func(w http.ResponseWriter, _ *http.Request, app string, _ int) {
			if app == "1" {
				fmt.Fprint(w, `[]`)
				return
			}
			installed(w)
		})
		var logged syncBuffer
		if err := bootsOn(t, workflowConfig(t, workflowNATS(t)), &refusingMints{Manager: manager}, calls, 60*time.Second, slog.New(slog.NewJSONHandler(&logged, nil))); err != nil {
			t.Fatalf("boot = %v, want the daemon up: an App installed on no account boots", err)
		}
		if warned := warnLinesNaming(logged.String(), "a GitHub App is installed on no account"); len(warned) != 1 || !strings.Contains(warned[0], `"app":"implement"`) {
			t.Fatalf("the boot's WARN lines of an App installed on no account = %q, want one naming the implement App", warned)
		}
	})
}

func discoveredOnAcme(w http.ResponseWriter, _ *http.Request, _ string, _ int) { installed(w) }

func commandTokens(t *testing.T, answer func(w http.ResponseWriter, r *http.Request) bool) *appauth.Manager {
	t.Helper()
	return commandTokensWith(t, answer, func(appauth.AppRole) string { return "" })
}

func commandTokensWith(t *testing.T, answer func(w http.ResponseWriter, r *http.Request) bool, before func(role appauth.AppRole) string) *appauth.Manager {
	t.Helper()
	ids := map[string]string{string(appauth.Implement): "1", string(appauth.Review): "2"}
	server := githubtest.Serve(t, githubtest.Spec{Handle: func(w http.ResponseWriter, r *http.Request) {
		if answer(w, r) {
			return
		}
		role, _, _ := strings.Cut(strings.TrimPrefix(r.Header.Get("Authorization"), "token ghs_"), "_")
		switch {
		case r.Method == http.MethodPost && r.URL.Path == "/graphql":
			fmt.Fprintf(w, `{"data":{"viewer":{"login":"legion-%s[bot]"}}}`, role)
		case strings.HasPrefix(r.URL.Path, "/apps/legion-"):
			slug := strings.TrimPrefix(r.URL.Path, "/apps/")
			fmt.Fprintf(w, `{"id":%s,"slug":%q}`, ids[strings.TrimPrefix(slug, "legion-")], slug)
		case strings.HasPrefix(r.URL.Path, "/users/"):
			fmt.Fprint(w, `{"id":42}`)
		case r.URL.Path == "/installation/repositories":
			fmt.Fprint(w, `{"total_count":1,"repositories":[{"full_name":"acme/widgets"}]}`)
		default:
			githubtest.Unexpected(t, w, r)
		}
	}})
	command := func(role appauth.AppRole) string {
		return before(role) + fmt.Sprintf(`printf '{"installations":{"acme":{"installation_id":77,"token":"ghs_%s_%%s_%%s","expires_at":"%s"}}}' "${%s:-any}" "${%s:-write}"`,
			role, time.Now().Add(time.Hour).UTC().Format(time.RFC3339), appauth.TokenCommandOwner, appauth.TokenCommandReadOnly)
	}
	return appauth.New(config.GitHubApps{
		Implement: config.GitHubApp{AppID: ids[string(appauth.Implement)], TokenCommand: command(appauth.Implement)},
		Review:    config.GitHubApp{AppID: ids[string(appauth.Review)], TokenCommand: command(appauth.Review)},
	}, appauth.Options{BaseURL: server.URL, HTTPClient: server.Client(), Stderr: io.Discard})
}

type keyProofHolds struct {
	*appauth.Manager
	begun  string
	mu     sync.Mutex
	forgot map[appauth.AppRole]bool
}

func (k *keyProofHolds) InstalledOwners(ctx context.Context, role appauth.AppRole) ([]string, error) {
	if err := os.WriteFile(k.begun, nil, 0o644); err != nil {
		return nil, err
	}
	k.mu.Lock()
	if !k.forgot[role] {
		k.forgot[role] = true
		k.Manager.Forget(role, "acme")
	}
	k.mu.Unlock()
	return k.Manager.InstalledOwners(ctx, role)
}

func TestABootWaitsForATokenCommandThatOutlastsEveryAttemptOfTheKeyProof(t *testing.T) {
	t.Parallel()
	calls := quickAppMints()
	hold := 2 * time.Duration(calls.retry.Attempts) * calls.attempt
	dir := t.TempDir()
	begun := filepath.Join(dir, "key-proof-begun")
	held := func(role appauth.AppRole) string { return filepath.Join(dir, string(role)+".held") }
	manager := commandTokensWith(t, func(http.ResponseWriter, *http.Request) bool { return false }, func(role appauth.AppRole) string {
		return fmt.Sprintf(`if [ -z "${%s}" ] && [ -e %q ]; then echo held >>%q; sleep %.3f; fi; `,
			appauth.TokenCommandOwner, begun, held(role), hold.Seconds())
	})
	logs := &syncBuffer{}
	started := time.Now()
	if err := bootsOn(t, workflowConfig(t, workflowNATS(t)), &keyProofHolds{Manager: manager, begun: begun, forgot: map[appauth.AppRole]bool{}}, calls, 60*time.Second, slog.New(slog.NewJSONHandler(logs, nil))); err != nil {
		t.Fatalf("boot = %v, want it to wait for the token_command past every attempt of the key proof and serve", err)
	}
	if took := time.Since(started); took < hold {
		t.Errorf("the daemon served %s after it started, want after the key proof's command held %s", took, hold)
	}
	for _, role := range appauth.Roles {
		runs, err := os.ReadFile(held(role))
		if err != nil && !errors.Is(err, os.ErrNotExist) {
			t.Fatalf("read the %s App's held runs: %v", role, err)
		}
		if n := strings.Count(string(runs), "held\n"); n != 1 {
			t.Errorf("the %s App's token_command held %d runs for the key proof, want one: each attempt after the first joins the run still going", role, n)
		}
	}
	byProbe := func(lines []map[string]any, probe string) []map[string]any {
		return slices.DeleteFunc(lines, func(line map[string]any) bool { return line["probe"] != probe })
	}
	proof := byProbe(loggedMessages(t, logs.String(), "boot probe's work is still running"), "GitHub App key proof")
	if len(proof) <= calls.retry.Attempts {
		t.Fatalf("the key proof was pending %d times, want more than the retry's %d attempts", len(proof), calls.retry.Attempts)
	}
	for _, line := range proof {
		if detail, _ := line["detail"].(string); !strings.Contains(detail, `.token_command for every installation is still running after context deadline exceeded (a grant may wait on a person's approval)`) {
			t.Errorf("a pending line's detail = %q, want runTokenCommand's answer that the token_command's release of every installation is still running", detail)
		}
	}
	if transient := byProbe(loggedMessages(t, logs.String(), "boot probe failed transiently"), "GitHub App key proof"); len(transient) != 0 {
		t.Errorf("the key proof failed transiently %d times, want never: each attempt the command outlasted is pending", len(transient))
	}
}

func TestABootRunsEachAppsTokenCommandOnceForTheLoginsReadAcrossItsAttempts(t *testing.T) {
	t.Parallel()
	calls := quickAppMints()
	dir := t.TempDir()
	runs := func(role appauth.AppRole) string { return filepath.Join(dir, string(role)+".runs") }
	var refused atomic.Bool
	tokens := commandTokensWith(t, func(w http.ResponseWriter, r *http.Request) bool {
		review := strings.HasPrefix(r.Header.Get("Authorization"), "token ghs_"+string(appauth.Review)+"_")
		if r.Method == http.MethodPost && r.URL.Path == "/graphql" && review && refused.CompareAndSwap(false, true) {
			http.Error(w, "{}", http.StatusBadGateway)
			return true
		}
		return false
	}, func(role appauth.AppRole) string {
		return fmt.Sprintf(`[ -n "${%s}" ] || echo run >>%q; `, appauth.TokenCommandOwner, runs(role))
	})
	if err := bootsOn(t, workflowConfig(t, workflowNATS(t)), tokens, calls, 60*time.Second, quietLogger()); err != nil {
		t.Fatalf("boot = %v, want it to read the review App's login again after GitHub's 502 and serve", err)
	}
	if !refused.Load() {
		t.Fatal("GitHub answered no viewer read of the review App 502: the attempt this test is about never failed")
	}
	for _, role := range appauth.Roles {
		ran, err := os.ReadFile(runs(role))
		if err != nil && !errors.Is(err, os.ErrNotExist) {
			t.Fatalf("read the %s App's runs: %v", role, err)
		}
		if n := strings.Count(string(ran), "run\n"); n != 1 {
			t.Errorf("the %s App's token_command ran %d times for its release of every installation, want once: the logins read's release serves its attempts and the key proof", role, n)
		}
	}
}

func TestABootStopsAtOnceWhenGitHubRefusesAnAppsTokenOnTheLoginsRead(t *testing.T) {
	t.Parallel()
	calls := quickAppMints()
	dir := t.TempDir()
	runs := func(role appauth.AppRole) string { return filepath.Join(dir, string(role)+".runs") }
	tokens := commandTokensWith(t, func(w http.ResponseWriter, r *http.Request) bool {
		review := strings.HasPrefix(r.Header.Get("Authorization"), "token ghs_"+string(appauth.Review)+"_")
		if r.Method == http.MethodPost && r.URL.Path == "/graphql" && review {
			http.Error(w, `{"message":"Bad credentials"}`, http.StatusUnauthorized)
			return true
		}
		return false
	}, func(role appauth.AppRole) string {
		return fmt.Sprintf(`[ -n "${%s}" ] || echo run >>%q; `, appauth.TokenCommandOwner, runs(role))
	})
	logs := &syncBuffer{}
	err := bootsOn(t, workflowConfig(t, workflowNATS(t)), tokens, calls, 60*time.Second, slog.New(slog.NewJSONHandler(logs, nil)))
	if err == nil || !strings.Contains(err.Error(), "read the review App's login") || !strings.Contains(err.Error(), "(401)") {
		t.Fatalf("boot = %v, want it refused, naming the review App's login read and GitHub's 401", err)
	}
	for _, line := range loggedMessages(t, logs.String(), "boot probe failed transiently") {
		if detail, _ := line["detail"].(string); line["probe"] == "GitHub App logins read" && strings.Contains(detail, "(401)") {
			t.Errorf("the boot waited out the review App's 401 to read its login again: %q", detail)
		}
	}
	for _, role := range appauth.Roles {
		ran, err := os.ReadFile(runs(role))
		if err != nil && !errors.Is(err, os.ErrNotExist) {
			t.Fatalf("read the %s App's runs: %v", role, err)
		}
		if n := strings.Count(string(ran), "run\n"); n != 1 {
			t.Errorf("the %s App's token_command ran %d times, want once: the boot stops at the logins read", role, n)
		}
	}
}

func TestABootStopsAtOnceWhenGitHubRefusesTheTokenTheLoginsReadKept(t *testing.T) {
	t.Parallel()
	calls := quickAppMints()
	dir := t.TempDir()
	runs := func(role appauth.AppRole) string { return filepath.Join(dir, string(role)+".runs") }
	var reads atomic.Int32
	tokens := commandTokensWith(t, func(w http.ResponseWriter, r *http.Request) bool {
		review := strings.HasPrefix(r.Header.Get("Authorization"), "token ghs_"+string(appauth.Review)+"_")
		if r.Method == http.MethodPost && r.URL.Path == "/graphql" && review {
			if reads.Add(1) == 1 {
				http.Error(w, "{}", http.StatusBadGateway)
				return true
			}
			http.Error(w, `{"message":"Bad credentials"}`, http.StatusUnauthorized)
			return true
		}
		return false
	}, func(role appauth.AppRole) string {
		return fmt.Sprintf(`[ -n "${%s}" ] || echo run >>%q; `, appauth.TokenCommandOwner, runs(role))
	})
	logs := &syncBuffer{}
	err := bootsOn(t, workflowConfig(t, workflowNATS(t)), tokens, calls, 60*time.Second, slog.New(slog.NewJSONHandler(logs, nil)))
	if n := reads.Load(); n < 2 {
		t.Fatalf("GitHub was asked the review App's login %d times: the read under the kept release never came (boot = %v)", n, err)
	}
	if err == nil || !strings.Contains(err.Error(), "read the review App's login") || !strings.Contains(err.Error(), "(401)") {
		t.Fatalf("boot = %v, want it refused, naming the review App's login read and GitHub's 401", err)
	}
	for _, line := range loggedMessages(t, logs.String(), "boot probe failed transiently") {
		if detail, _ := line["detail"].(string); line["probe"] == "GitHub App logins read" && strings.Contains(detail, "(401)") {
			t.Errorf("the boot waited out the review App's 401 under the release it kept to read its login again: %q", detail)
		}
	}
	for _, role := range appauth.Roles {
		ran, err := os.ReadFile(runs(role))
		if err != nil && !errors.Is(err, os.ErrNotExist) {
			t.Fatalf("read the %s App's runs: %v", role, err)
		}
		if n := strings.Count(string(ran), "run\n"); n != 1 {
			t.Errorf("the %s App's token_command ran %d times, want once: the read after the 502 uses the release it kept", role, n)
		}
	}
}
