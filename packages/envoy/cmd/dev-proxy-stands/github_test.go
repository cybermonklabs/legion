// packages/envoy/cmd/dev-proxy-stands/github_test.go
//
// The GitHub stand as this command serves it: --installation-permissions, what each installation
// of the App holds; --repository, a repository's id; --personal-token, a token no installation
// minted and the repository it reads; and the wiring of the stand-in package's one GitHub
// (proxyrulestest.GitHubStand, whose own tests hold its routes) at the plain github stand and the
// github-tls stand. Each row runs the real compiled binary, as the local stack's check scripts do,
// but the expiry row serves the stands in this process on a fake clock, which a binary cannot use.
package main

import (
	"context"
	"crypto/sha256"
	"crypto/tls"
	"crypto/x509"
	"encoding/hex"
	"encoding/json"
	"encoding/pem"
	"errors"
	"io"
	"maps"
	"net/http"
	"os"
	"os/exec"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/cipher/proxyrules/proxyrulestest"
	"github.com/sjawhar/envoy/internal/clock/clocktest"
	"github.com/sjawhar/envoy/internal/testwait"
)

// TestTheInstallationPermissionsFlagSetsWhatAnInstallationHolds: --installation-permissions
// gives one owner's installation the permissions it names, which the installations listing
// names and the token route holds a request to, and an owner it names nothing for holds nothing;
// an owner it does not name keeps the stand's own map.
func TestTheInstallationPermissionsFlagSetsWhatAnInstallationHolds(t *testing.T) {
	t.Parallel()
	out := startStands(t, "--dir", t.TempDir(),
		"--installation", "acme-org=7", "--installation", "ada=8", "--installation", "Ada=9",
		"--installation-permissions", "acme-org=contents:read,administration:read",
		"--installation-permissions", "ada=")
	github := out.Stands[standGitHub].URL

	held := installationsHeld(t, github)
	if want := map[string]string{"contents": "read", "administration": "read"}; !maps.Equal(held["acme-org"], want) {
		t.Errorf("acme-org's installation holds %v; want %v, what the flag named", held["acme-org"], want)
	}
	if len(held["ada"]) != 0 {
		t.Errorf("ada's installation holds %v; want nothing, since the flag named nothing for it", held["ada"])
	}
	if held["Ada"]["contents"] != "write" {
		t.Errorf("Ada's installation holds %v; want the stand's own map, contents at write among it, since the flag names nothing of Ada's", held["Ada"])
	}

	for _, c := range []struct {
		name         string
		installation int
		asked        string
		want         int
	}{
		{"a permission the installation holds", 7, `{"permissions":{"contents":"read"}}`, http.StatusCreated},
		{"a level past the one it holds", 7, `{"permissions":{"contents":"write"}}`, http.StatusUnprocessableEntity},
		{"a permission it does not hold", 7, `{"permissions":{"issues":"read"}}`, http.StatusUnprocessableEntity},
		{"anything of an installation that holds nothing", 8, `{"permissions":{"metadata":"read"}}`, http.StatusUnprocessableEntity},
		{"the stand's own map, where the flag names nothing", 9, `{"permissions":{"contents":"write"}}`, http.StatusCreated},
	} {
		if status, body := mintAt(t, github, c.installation, c.asked); status != c.want {
			t.Errorf("%s: the token request answered %d %s; want %d", c.name, status, body, c.want)
		}
	}
}

// TestTheInstallationPermissionsFlagRefusesWhatItCannotRead: each malformed value, an owner
// named twice, and an owner no --installation installs the App on are usage errors, exit 2, each
// naming what it refuses, before any stand is served.
func TestTheInstallationPermissionsFlagRefusesWhatItCannotRead(t *testing.T) {
	t.Parallel()
	binary := buildStands(t)
	for _, c := range []struct {
		name string
		args []string
		want string
	}{
		{"no owner", []string{"--installation-permissions", "=contents:read"}, "names no owner"},
		{"no level", []string{"--installation-permissions", "acme-org=contents"}, `"contents" names no level`},
		{"a level GitHub gives no permission", []string{"--installation-permissions", "acme-org=contents:owner"}, `the level "owner" is none of read, write and admin`},
		{"a permission no App permission is named", []string{"--installation-permissions", "acme-org=Contents:read"}, `"Contents" is no permission's name`},
		{"a permission named twice", []string{"--installation-permissions", "acme-org=contents:read,contents:write"}, "names contents twice"},
		{"an owner named twice", []string{"--installation-permissions", "acme-org=contents:read", "--installation-permissions", "acme-org=issues:read"}, "names acme-org twice"},
		{"an owner the App is not installed on", []string{"--installation-permissions", "other-org=contents:read"}, "other-org, on which no --installation installs the App"},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			cmd := exec.CommandContext(testwait.Context(t), binary, append([]string{"--dir", t.TempDir()}, c.args...)...)
			output, err := cmd.CombinedOutput()
			var exit *exec.ExitError
			if !errors.As(err, &exit) || exit.ExitCode() != exitUsageError {
				t.Fatalf("the command exited %v; want exit %d\n%s", err, exitUsageError, output)
			}
			if !strings.Contains(string(output), c.want) {
				t.Errorf("the command said %q; want it to name %q", output, c.want)
			}
		})
	}
}

// TestStandTokenLifetimeIsTheFlag: --github-token-lifetime is how long each installation token
// the GitHub stand mints lasts, which a check shortens to make the broker mint a scope's token
// again within a run; with no flag a token lasts an hour, GitHub's own; and a lifetime that is
// none is a usage error, exit 2, before any stand is served. The report names where the stand's
// git repositories go and where its calls are read back.
func TestStandTokenLifetimeIsTheFlag(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		name string
		args []string
		want time.Duration
	}{
		{"the flag", []string{"--github-token-lifetime", "5m30s"}, 5*time.Minute + 30*time.Second},
		{"no flag", nil, time.Hour},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			out := startStands(t, append([]string{"--dir", t.TempDir(), "--installation", "acme=7"}, c.args...)...)
			asked := time.Now()
			status, body := mintAt(t, out.Stands[standGitHub].URL, 7, `{"repositories":["widget"],"permissions":{"contents":"read"}}`)
			var minted struct {
				ExpiresAt time.Time `json:"expires_at"`
			}
			if err := json.Unmarshal([]byte(body), &minted); err != nil || status != http.StatusCreated {
				t.Fatalf("the token request answered %d %s (%v); want 201 and an expiry", status, body, err)
			}
			if lasts := minted.ExpiresAt.Sub(asked); lasts < c.want-30*time.Second || lasts > c.want+30*time.Second {
				t.Errorf("the token lasts %s; want %s", lasts, c.want)
			}
			if info, err := os.Stat(out.GitHubGitRoot); err != nil || !info.IsDir() || out.GitHubCallsURL == "" {
				t.Errorf("the report names git root %q (%v) and calls %q; want a directory and a route", out.GitHubGitRoot, err, out.GitHubCallsURL)
			}
		})
	}
	cmd := exec.CommandContext(testwait.Context(t), buildStands(t), "--dir", t.TempDir(), "--github-token-lifetime", "0s")
	output, err := cmd.CombinedOutput()
	var exit *exec.ExitError
	if !errors.As(err, &exit) || exit.ExitCode() != exitUsageError || !strings.Contains(string(output), "--github-token-lifetime 0s is no lifetime") {
		t.Errorf("--github-token-lifetime 0s exited %v and said %q; want exit %d naming the lifetime", err, output, exitUsageError)
	}
}

// TestAStandTokenIsRefusedPastItsLifetime: --github-token-lifetime is how long each installation
// token the GitHub stand mints lasts (its usage text and packages/envoy/scripts/README.md), so a
// token is answered while its expires_at is ahead and refused 401 once it has passed, as GitHub
// refuses an installation token past its hour with "Bad credentials". A stand that honors a token
// past its expiry cannot show a proof that a broker kept serving a token GitHub would refuse. The
// stands run on a fake clock the row moves to a second before the token's expires_at and a second
// past it, so no row waits a lifetime out.
func TestAStandTokenIsRefusedPastItsLifetime(t *testing.T) {
	t.Parallel()
	const lifetime = 3 * time.Second
	start := time.Date(2026, time.May, 1, 12, 0, 0, 0, time.UTC)
	clk := clocktest.New(start)
	out := serveStands(t, options{
		dir: t.TempDir(), addresses: standFlags{flagName: "--address"}, hosts: hostFlags{},
		installations: map[string]int64{"acme": 7}, permissions: map[string]map[string]string{},
		googleLifetime: time.Hour, githubLifetime: lifetime, githubNow: clk.Now,
		awsKeyID: defaultAWSKeyID, awsSecretKey: defaultAWSSecretKey,
		recordsAddress: "127.0.0.1:0", askAnsweredBy: defaultAskAnsweredBy,
	})
	plain := out.Stands[standGitHub].URL
	status, body := mintAt(t, plain, 7, `{"repositories":["widget"],"permissions":{"contents":"read"}}`)
	var minted struct {
		Token     string    `json:"token"`
		ExpiresAt time.Time `json:"expires_at"`
	}
	if err := json.Unmarshal([]byte(body), &minted); err != nil || status != http.StatusCreated || minted.Token == "" {
		t.Fatalf("the token request answered %d %s (%v); want 201, a token and an expiry", status, body, err)
	}
	if want := start.Add(lifetime); !minted.ExpiresAt.Equal(want) {
		t.Fatalf("the token minted at %s expires at %s; want %s, the lifetime on from the stand's clock",
			start.Format(time.RFC3339), minted.ExpiresAt.Format(time.RFC3339), want.Format(time.RFC3339))
	}
	clk.Set(minted.ExpiresAt.Add(-time.Second))
	if status, body := callGitHub(t, http.DefaultClient, plain, http.MethodGet, "/repos/acme/widget", minted.Token); status != http.StatusOK {
		t.Fatalf("the read at %s, before the token's expires_at %s, answered %d %s; want 200",
			clk.Now().Format(time.RFC3339), minted.ExpiresAt.Format(time.RFC3339), status, body)
	}
	clk.Set(minted.ExpiresAt.Add(time.Second))
	status, body = callGitHub(t, http.DefaultClient, plain, http.MethodGet, "/repos/acme/widget", minted.Token)
	if status != http.StatusUnauthorized {
		t.Errorf("the read at %s, after the token's expires_at %s, answered %d %s; want 401, as GitHub refuses an installation token past its lifetime",
			clk.Now().Format(time.RFC3339), minted.ExpiresAt.Format(time.RFC3339), status, body)
	}
}

// serveStands serves the stands o names in this process, as the command does once it has read its
// flags, answers the report serve printed, and stops them when the row ends. It is for a row whose
// stands run on a clock the row moves, which the compiled binary cannot be given.
func serveStands(t *testing.T, o options) report {
	t.Helper()
	r, w, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	ctx, stop := context.WithCancel(context.Background())
	stderr := &strings.Builder{}
	done := make(chan int, 1)
	go func() {
		code := serve(ctx, o, w, stderr)
		_ = w.Close()
		done <- code
	}()
	var out report
	var decodeErr error
	testwait.Returns(t, "serve's JSON report", func() {
		decodeErr = json.NewDecoder(r).Decode(&out)
	})
	if decodeErr != nil {
		stop()
		code := testwait.Receive(t, "serve to end once stopped", done)
		_ = r.Close()
		t.Fatalf("read serve's JSON: %v (serve ended %d)\n%s", decodeErr, code, stderr.String())
	}
	t.Cleanup(func() {
		stop()
		testwait.Receive(t, "serve to end once its context is cancelled", done)
		_ = r.Close()
	})
	return out
}

// TestAStandBoundToAnAddressNamesItInItsCertificate: a stand --address binds to an address of
// its own is reached there by IP literal, as S is by the GitHub stand's redirect of a job's log,
// so its certificate names that address beside the names --host gives it; a stand bound nowhere
// in particular names none.
func TestAStandBoundToAnAddressNamesItInItsCertificate(t *testing.T) {
	t.Parallel()
	out := startStands(t, "--dir", t.TempDir(), "--address", "s=127.0.0.42:0", "--host", "s=s.airlock.test")
	read := func(name string) *x509.Certificate {
		t.Helper()
		data, err := os.ReadFile(out.Stands[name].CertFile)
		if err != nil {
			t.Fatal(err)
		}
		block, _ := pem.Decode(data)
		if block == nil {
			t.Fatalf("the %s stand's certificate file holds no PEM block", name)
		}
		certificate, err := x509.ParseCertificate(block.Bytes)
		if err != nil {
			t.Fatal(err)
		}
		return certificate
	}
	addresses := func(certificate *x509.Certificate) []string {
		var named []string
		for _, ip := range certificate.IPAddresses {
			named = append(named, ip.String())
		}
		return named
	}
	if s := read(standS); !slices.Contains(addresses(s), "127.0.0.42") || !slices.Contains(s.DNSNames, "s.airlock.test") {
		t.Errorf("S's certificate names %v and %v; want 127.0.0.42 among the addresses and s.airlock.test among the names", addresses(s), s.DNSNames)
	}
	if t2 := read(standT); slices.Contains(addresses(t2), "127.0.0.42") {
		t.Errorf("T's certificate names %v; want no address --address gave another stand", addresses(t2))
	}
}

// TestTheGitHubStandsServeOneStandInOverPlainAndTLS: a token minted at the plain github stand,
// where the broker's minter mints, is spent at the github-tls stand, over TLS under the stands' own
// authority, where a command behind the proxy spends it: one stand-in serves both. What the token
// holds there is what --installation-permissions let the installation hold, and the commit the
// report names is the one a status is written for.
func TestTheGitHubStandsServeOneStandInOverPlainAndTLS(t *testing.T) {
	t.Parallel()
	out := startStands(t, "--dir", t.TempDir(), "--installation", "acme-org=7",
		"--installation-permissions", "acme-org=metadata:read,statuses:write")
	plain := out.Stands[standGitHub].URL
	if out.GitHubCommitSHA != proxyrulestest.GitHubCommitSHA {
		t.Fatalf("the report names the commit %q; want the one the stand holds, %s", out.GitHubCommitSHA, proxyrulestest.GitHubCommitSHA)
	}
	mint := func(asked string) string {
		t.Helper()
		status, body := mintAt(t, plain, 7, asked)
		if status != http.StatusCreated {
			t.Fatalf("the token request %s answered %d %s; want 201", asked, status, body)
		}
		var answer struct {
			Token string `json:"token"`
		}
		if err := json.Unmarshal([]byte(body), &answer); err != nil || answer.Token == "" {
			t.Fatalf("the token request answered no token: %v %s", err, body)
		}
		return answer.Token
	}
	// statuses at write is past the stand's own map, so this mint is the flag's.
	statusWriter := mint(`{"repositories":["proofs"],"permissions":{"statuses":"write"}}`)
	reader := mint(`{"repositories":["proofs"],"permissions":{"metadata":"read"}}`)

	tlsStand := out.Stands[standGitHubTLS]
	if !strings.HasPrefix(tlsStand.URL, "https://") || tlsStand.CertFile == "" {
		t.Fatalf("the github-tls stand is %+v; want an https stand with a certificate of its own", tlsStand)
	}
	client := trustingTheStands(t, out.CACertFile)
	commit := "/repos/acme-org/proofs/statuses/" + out.GitHubCommitSHA
	for _, c := range []struct {
		name, token, method, path string
		want                      int
	}{
		{"a commit status, to the token holding statuses at write", statusWriter, http.MethodPost, commit, http.StatusCreated},
		{"a commit status, to a token without it", reader, http.MethodPost, commit, http.StatusForbidden},
		{"the repository read of the minted token", reader, http.MethodGet, "/repos/acme-org/proofs", http.StatusOK},
	} {
		if status, body := callGitHub(t, client, tlsStand.URL, c.method, c.path, c.token); status != c.want {
			t.Errorf("%s: %s %s answered %d %s; want %d", c.name, c.method, c.path, status, body, c.want)
		}
	}
	if records := recordsOf(t, tlsStand.Records); len(records) != 3 {
		t.Errorf("the github-tls stand recorded %d requests; want the 3 this row made there", len(records))
	}
}

// TestTheGitHubStandCutsACommentsAnswerOnRequest: POST github_drop_url has the next comment the
// stand makes made and its answer cut, which a check behind the proxy reads as a write whose
// answer was lost: the comment is in the issue's list, the caller read no answer, and the calls
// route names the call dropped. The comment after it is answered 201.
func TestTheGitHubStandCutsACommentsAnswerOnRequest(t *testing.T) {
	t.Parallel()
	out := startStands(t, "--dir", t.TempDir(), "--installation", "acme-org=7",
		"--installation-permissions", "acme-org=metadata:read,issues:write")
	if out.GitHubDropURL != out.RecordsURL+"/answers/github-drop" {
		t.Fatalf("the report names the drop route %q; want it on the recording server at %s", out.GitHubDropURL, out.RecordsURL)
	}
	plain := out.Stands[standGitHub].URL
	status, body := mintAt(t, plain, 7, `{"repositories":["proofs"],"permissions":{"issues":"write"}}`)
	var minted struct {
		Token string `json:"token"`
	}
	if status != http.StatusCreated || json.Unmarshal([]byte(body), &minted) != nil || minted.Token == "" {
		t.Fatalf("the token request answered %d %s; want 201 and a token", status, body)
	}
	comment := func(text string) (*http.Response, error) {
		request, err := http.NewRequestWithContext(testwait.Context(t), http.MethodPost, plain+"/repos/acme-org/proofs/issues/3/comments", strings.NewReader(`{"body":"`+text+`"}`))
		if err != nil {
			t.Fatal(err)
		}
		request.Header.Set("Authorization", "Bearer "+minted.Token)
		return http.DefaultClient.Do(request)
	}
	drop, err := http.NewRequestWithContext(testwait.Context(t), http.MethodPost, out.GitHubDropURL, nil)
	if err != nil {
		t.Fatal(err)
	}
	if status, body := send(t, http.DefaultClient, drop); status != http.StatusNoContent {
		t.Fatalf("POST %s answered %d %s; want 204", out.GitHubDropURL, status, body)
	}
	if answer, err := comment("lost"); err == nil {
		answer.Body.Close()
		t.Fatalf("the comment after the drop was answered %d; want its answer cut", answer.StatusCode)
	}
	answer, err := comment("answered")
	if err != nil {
		t.Fatalf("the comment after the dropped one: %v; want it answered", err)
	}
	answer.Body.Close()
	if answer.StatusCode != http.StatusCreated {
		t.Fatalf("the comment after the dropped one answered %d; want 201", answer.StatusCode)
	}
	if status, list := callGitHub(t, http.DefaultClient, plain, http.MethodGet, "/repos/acme-org/proofs/issues/3/comments", minted.Token); status != http.StatusOK ||
		!strings.Contains(list, `"lost"`) || !strings.Contains(list, `"answered"`) {
		t.Errorf("the issue's comments are %d %s; want the dropped comment and the answered one", status, list)
	}
	var calls []proxyrulestest.GitHubCall
	getJSON(t, out.GitHubCallsURL, &calls)
	dropped := 0
	for _, call := range calls {
		if call.Dropped {
			dropped++
		}
	}
	if dropped != 1 {
		t.Errorf("the calls route names %d dropped calls in %+v; want 1", dropped, calls)
	}
}

// TestTheGitHubStandHoldsACommentOnRequest: POST github_hold_url has the next comment the stand
// makes wait, unmade and unanswered, which keeps a write in flight while a check sends an identical
// one; GET github_hold_url answers {"held": 1} while it waits, and a second comment sent then is
// answered at once while the first still waits, so the hold is of the one write. DELETE
// github_hold_url releases it, and GET answers {"held": 0} once none waits.
func TestTheGitHubStandHoldsACommentOnRequest(t *testing.T) {
	t.Parallel()
	out := startStands(t, "--dir", t.TempDir(), "--installation", "acme-org=7",
		"--installation-permissions", "acme-org=metadata:read,issues:write")
	if out.GitHubHoldURL != out.RecordsURL+"/answers/github-hold" {
		t.Fatalf("the report names the hold route %q; want it on the recording server at %s", out.GitHubHoldURL, out.RecordsURL)
	}
	plain := out.Stands[standGitHub].URL
	status, body := mintAt(t, plain, 7, `{"repositories":["proofs"],"permissions":{"issues":"write"}}`)
	var minted struct {
		Token string `json:"token"`
	}
	if status != http.StatusCreated || json.Unmarshal([]byte(body), &minted) != nil || minted.Token == "" {
		t.Fatalf("the token request answered %d %s; want 201 and a token", status, body)
	}
	hold := func(method string) (int, string) {
		request, err := http.NewRequestWithContext(testwait.Context(t), method, out.GitHubHoldURL, nil)
		if err != nil {
			t.Fatal(err)
		}
		return send(t, http.DefaultClient, request)
	}
	comment := func(text string) *http.Request {
		request, err := http.NewRequestWithContext(testwait.Context(t), http.MethodPost, plain+"/repos/acme-org/proofs/issues/3/comments", strings.NewReader(`{"body":"`+text+`"}`))
		if err != nil {
			t.Fatal(err)
		}
		request.Header.Set("Authorization", "Bearer "+minted.Token)
		return request
	}
	if status, body := hold(http.MethodPost); status != http.StatusNoContent {
		t.Fatalf("POST %s answered %d %s; want 204", out.GitHubHoldURL, status, body)
	}
	answered := make(chan int, 1)
	go func() {
		answer, err := http.DefaultClient.Do(comment("held"))
		if err != nil {
			answered <- 0
			return
		}
		answer.Body.Close()
		answered <- answer.StatusCode
	}()
	testwait.Until(t, "GET "+out.GitHubHoldURL+" to answer that one comment waits", func() (string, bool) {
		status, body := hold(http.MethodGet)
		return body, status == http.StatusOK && strings.TrimSpace(body) == `{"held":1}`
	})
	select {
	case status := <-answered:
		t.Fatalf("the held comment was answered %d before its release", status)
	default:
	}
	if status, body := send(t, http.DefaultClient, comment("not held")); status != http.StatusCreated {
		t.Fatalf("the comment sent while the first was held answered %d %s; want 201", status, body)
	}
	select {
	case status := <-answered:
		t.Fatalf("the held comment was answered %d before its release", status)
	default:
	}
	if status, body := hold(http.MethodGet); status != http.StatusOK || strings.TrimSpace(body) != `{"held":1}` {
		t.Fatalf("GET %s answered %d %s once the second comment was made; want 200 {\"held\":1}, the first still held", out.GitHubHoldURL, status, body)
	}
	if status, body := hold(http.MethodDelete); status != http.StatusNoContent {
		t.Fatalf("DELETE %s answered %d %s; want 204", out.GitHubHoldURL, status, body)
	}
	if status := testwait.Receive(t, "the released comment's answer", answered); status != http.StatusCreated {
		t.Fatalf("the released comment answered %d; want 201", status)
	}
	if status, body := hold(http.MethodGet); status != http.StatusOK || strings.TrimSpace(body) != `{"held":0}` {
		t.Errorf("GET %s answered %d %s once none waits; want 200 {\"held\":0}", out.GitHubHoldURL, status, body)
	}
}

// TestTheRepositoryFlagGivesARepositoryItsID: --repository names a repository's id, which GET
// /repositories/{id} answers by its full_name to a token of the installation that reaches it and
// 404 to another installation's, and which a node id on /graphql is read by: an enqueue of a pull
// request of beta-org/b, named by its node id alone, is answered under beta-org's installation and
// NOT_FOUND under acme-org's. The stand records each call under the installation of the token it
// carried, which is what the local stack's routed check reads back (airlock-check.sh routed).
func TestTheRepositoryFlagGivesARepositoryItsID(t *testing.T) {
	t.Parallel()
	out := startStands(t, "--dir", t.TempDir(), "--installation", "acme-org=7", "--installation", "beta-org=9",
		"--repository", "acme-org/a=700000101", "--repository", "beta-org/b=900000202")
	plain := out.Stands[standGitHub].URL
	acme, beta := mintedToken(t, plain, 7), mintedToken(t, plain, 9)
	enqueue := `{"query":"mutation{enqueuePullRequest(input:{pullRequestId:\"` + proxyrulestest.GitHubNodeID("PR", 900000202, 1) + `\"}){clientMutationId}}"}`
	for _, c := range []struct {
		name, method, path, body, token, data string
		status                                int
		installation                          int64
	}{
		{"beta-org/b by its id, under beta-org's token", http.MethodGet, "/repositories/900000202", "", beta, `"full_name":"beta-org/b"`, http.StatusOK, 9},
		{"acme-org/a by its id, under acme-org's token", http.MethodGet, "/repositories/700000101", "", acme, `"full_name":"acme-org/a"`, http.StatusOK, 7},
		{"beta-org/b by its id, under acme-org's token", http.MethodGet, "/repositories/900000202", "", acme, `"Not Found"`, http.StatusNotFound, 7},
		{"an enqueue of a beta-org/b pull request, under beta-org's token", http.MethodPost, "/graphql", enqueue, beta, `"mergeQueueEntry":{"id":"MQE_`, http.StatusOK, 9},
		{"that enqueue under acme-org's token", http.MethodPost, "/graphql", enqueue, acme, `"type":"NOT_FOUND"`, http.StatusOK, 7},
	} {
		status, body := askStand(t, c.method, plain+c.path, map[string]string{"Authorization": "Bearer " + c.token}, c.body)
		if status != c.status || !strings.Contains(body, c.data) {
			t.Errorf("%s: %s %s answered %d %s; want %d holding %s", c.name, c.method, c.path, status, body, c.status, c.data)
		}
		calls := githubCallsOf(t, out.GitHubCallsURL)
		if last := calls[len(calls)-1]; last.Path != c.path || last.Installation != c.installation || last.Status != c.status {
			t.Errorf("%s: the stand recorded %+v; want %s answered %d under installation %d", c.name, last, c.path, c.status, c.installation)
		}
	}
}

// TestThePersonalTokenFlagReadsItsRepositoryAlone: --personal-token names a token GitHub knows that
// no installation minted, as the personal access token a stored GitHub secret holds, and the
// repository it reads. The github-tls stand, where a command behind the proxy reaches GitHub,
// answers it GET /repos/{owner}/{repo} there and 404 at another repository of that owner and at a
// repository of an installation's owner, and the stand records each call under the token's SHA-256,
// minted by nobody and of no installation: what the local stack's routed check reads to see the
// proxy send a stored token (airlock-check.sh routed).
func TestThePersonalTokenFlagReadsItsRepositoryAlone(t *testing.T) {
	t.Parallel()
	const token = "the-stand-in-personal-token"
	out := startStands(t, "--dir", t.TempDir(), "--installation", "acme-org=7", "--personal-token", "upstream/u="+token)
	tlsStand := out.Stands[standGitHubTLS]
	client := trustingTheStands(t, out.CACertFile)
	sum := sha256.Sum256([]byte(token))
	for _, c := range []struct {
		name, path string
		want       int
	}{
		{"the repository named for it", "/repos/upstream/u", http.StatusOK},
		{"another repository of that owner", "/repos/upstream/x", http.StatusNotFound},
		{"a repository of an installation's owner", "/repos/acme-org/a", http.StatusNotFound},
	} {
		if status, body := callGitHub(t, client, tlsStand.URL, http.MethodGet, c.path, token); status != c.want {
			t.Errorf("%s: GET %s answered %d %s; want %d", c.name, c.path, status, body, c.want)
		}
		calls := githubCallsOf(t, out.GitHubCallsURL)
		if last := calls[len(calls)-1]; last.Path != c.path || last.TokenSHA256 != hex.EncodeToString(sum[:]) || last.Minted || last.Installation != 0 || last.Status != c.want {
			t.Errorf("%s: the stand recorded %+v; want %s answered %d under the token's SHA-256, minted by nobody and of no installation", c.name, last, c.path, c.want)
		}
	}
}

// TestTheRepositoryAndPersonalTokenFlagsRefuseWhatTheyCannotRead: a --repository or a
// --personal-token the stand could not serve as written is a usage error, exit 2, naming what it
// refuses, before any stand is served: a name that is no OWNER/REPO, an id that is no positive
// number, a repository named twice, two repositories given one id, which would answer a node id with
// whichever the map gave first, a token with no value, and one repository named twice for a token.
func TestTheRepositoryAndPersonalTokenFlagsRefuseWhatTheyCannotRead(t *testing.T) {
	t.Parallel()
	binary := buildStands(t)
	for _, c := range []struct {
		name string
		args []string
		want string
	}{
		{"a repository of no owner", []string{"--repository", "b=9"}, `"b" is no OWNER/REPO`},
		{"a repository whose owner is no login", []string{"--repository", "-beta/b=9"}, `"-beta/b" is no OWNER/REPO`},
		{"a repository id that is no number", []string{"--repository", "beta-org/b=b"}, `the repository id "b" is no positive number`},
		{"a repository id of zero", []string{"--repository", "beta-org/b=0"}, `the repository id "0" is no positive number`},
		{"a repository named twice", []string{"--repository", "beta-org/b=9", "--repository", "beta-org/b=10"}, "--repository names beta-org/b twice"},
		{"two repositories of one id", []string{"--repository", "acme-org/a=9", "--repository", "beta-org/b=9"}, "--repository gives acme-org/a and beta-org/b the one id 9"},
		{"a personal token of no repository", []string{"--personal-token", "upstream=the-row-token"}, `"upstream" is no OWNER/REPO`},
		{"a personal token with no value", []string{"--personal-token", "upstream/u="}, "names no token: want <owner>/<repo>=<token>"},
		{"one repository named twice for a token", []string{"--personal-token", "upstream/u=the-row-token", "--personal-token", "Upstream/U=the-row-token"}, "--personal-token names Upstream/U twice for one token"},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			cmd := exec.CommandContext(testwait.Context(t), binary, append([]string{"--dir", t.TempDir()}, c.args...)...)
			output, err := cmd.CombinedOutput()
			var exit *exec.ExitError
			if !errors.As(err, &exit) || exit.ExitCode() != exitUsageError {
				t.Fatalf("the command exited %v; want exit %d\n%s", err, exitUsageError, output)
			}
			if !strings.Contains(string(output), c.want) {
				t.Errorf("the command said %q; want it to name %q", output, c.want)
			}
		})
	}
}

// mintedToken mints, at the plain github stand, a token of every repository of one installation,
// the call the broker's minter makes, and answers it.
func mintedToken(t *testing.T, url string, installation int) string {
	t.Helper()
	status, body := mintAt(t, url, installation, `{}`)
	var answer struct {
		Token string `json:"token"`
	}
	if err := json.Unmarshal([]byte(body), &answer); err != nil || status != http.StatusCreated || answer.Token == "" {
		t.Fatalf("the token request of installation %d answered %d %s (%v); want 201 and a token", installation, status, body, err)
	}
	return answer.Token
}

// githubCallsOf is every call the GitHub stand answered, in order, read at the report's
// github_calls_url.
func githubCallsOf(t *testing.T, url string) []proxyrulestest.GitHubCall {
	t.Helper()
	var calls []proxyrulestest.GitHubCall
	getJSON(t, url, &calls)
	return calls
}

// installationsHeld reads the GitHub stand's installations listing as what each owner's
// installation holds, by owner.
func installationsHeld(t *testing.T, url string) map[string]map[string]string {
	t.Helper()
	status, body := callGitHub(t, http.DefaultClient, url, http.MethodGet, "/app/installations", "")
	if status != http.StatusOK {
		t.Fatalf("GET /app/installations answered %d %s; want 200", status, body)
	}
	var listing []struct {
		Account struct {
			Login string `json:"login"`
		} `json:"account"`
		Permissions map[string]string `json:"permissions"`
	}
	if err := json.Unmarshal([]byte(body), &listing); err != nil {
		t.Fatalf("GET /app/installations answered no listing: %v %s", err, body)
	}
	held := map[string]map[string]string{}
	for _, installation := range listing {
		held[installation.Account.Login] = installation.Permissions
	}
	return held
}

// mintAt makes one access_tokens request of one installation, the call the broker's minter
// makes, and answers its status and body.
func mintAt(t *testing.T, url string, installation int, asked string) (int, string) {
	t.Helper()
	request, err := http.NewRequestWithContext(testwait.Context(t), http.MethodPost,
		url+"/app/installations/"+strconv.Itoa(installation)+"/access_tokens", strings.NewReader(asked))
	if err != nil {
		t.Fatal(err)
	}
	return send(t, http.DefaultClient, request)
}

// callGitHub makes one call of the GitHub stand with token as its bearer, none for "", and
// answers its status and body.
func callGitHub(t *testing.T, client *http.Client, url, method, path, token string) (int, string) {
	t.Helper()
	var body io.Reader
	if method == http.MethodPost {
		body = strings.NewReader(`{"state":"success","context":"stand-in"}`)
	}
	request, err := http.NewRequestWithContext(testwait.Context(t), method, url+path, body)
	if err != nil {
		t.Fatal(err)
	}
	if token != "" {
		request.Header.Set("Authorization", "Bearer "+token)
	}
	return send(t, client, request)
}

// send makes one request and answers its status and its body, trimmed.
func send(t *testing.T, client *http.Client, request *http.Request) (int, string) {
	t.Helper()
	answer, err := client.Do(request)
	if err != nil {
		t.Fatalf("%s %s: %v", request.Method, request.URL, err)
	}
	defer answer.Body.Close()
	read, err := io.ReadAll(answer.Body)
	if err != nil {
		t.Fatalf("read the answer to %s %s: %v", request.Method, request.URL, err)
	}
	return answer.StatusCode, strings.TrimSpace(string(read))
}

// trustingTheStands is a client that trusts the stands' authority alone, as a command behind the
// proxy trusts the certificate the proxy presents for a bound host.
func trustingTheStands(t *testing.T, caFile string) *http.Client {
	t.Helper()
	pem, err := os.ReadFile(caFile)
	if err != nil {
		t.Fatal(err)
	}
	roots := x509.NewCertPool()
	if !roots.AppendCertsFromPEM(pem) {
		t.Fatalf("%s holds no PEM certificate", caFile)
	}
	return &http.Client{Transport: &http.Transport{TLSClientConfig: &tls.Config{RootCAs: roots, MinVersion: tls.VersionTLS12}}}
}
