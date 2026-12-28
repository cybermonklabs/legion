package main

import (
	"bytes"
	"context"
	"crypto/tls"
	"crypto/x509"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"golang.org/x/oauth2/google"

	"github.com/sjawhar/envoy/internal/cipher/groups"
	"github.com/sjawhar/envoy/internal/testwait"
)

const (
	standOwnersGroup = "owners@example.com"
	standPeopleGroup = "people@example.com"
	standMember      = "pat@example.com"
	standOther       = "ada@example.com"
	standOutsider    = "quinn@example.com"
	standReader      = "group-reader@fixture-project.iam.gserviceaccount.com"
)

// directorySettings starts the stand and answers the settings it gives a broker, by name.
func directorySettings(t *testing.T) (*googleDirectoryStand, map[string]string) {
	t.Helper()
	stand := &googleDirectoryStand{account: standReader, groups: map[string][]string{
		standOwnersGroup: {standMember},
		standPeopleGroup: {standOther, standMember},
	}}
	lines, stop, err := stand.serve(t.TempDir())
	if err != nil {
		t.Fatalf("serve the stand: %v", err)
	}
	t.Cleanup(stop)
	settings := map[string]string{}
	for _, line := range lines {
		name, value, ok := strings.Cut(line, "=")
		if !ok {
			t.Fatalf("the stand gave the setting %q, which is no NAME=VALUE", line)
		}
		settings[name] = value
	}
	return stand, settings
}

// clientOf is the HTTP client a broker has under these settings: HTTPS through HTTPS_PROXY, trusting
// SSL_CERT_FILE alone. A test builds it from the settings rather than from its own environment,
// since net/http reads a process's proxy settings once.
func clientOf(t *testing.T, settings map[string]string) *http.Client {
	t.Helper()
	proxy, err := url.Parse(settings["HTTPS_PROXY"])
	if err != nil || proxy.Host == "" {
		t.Fatalf("HTTPS_PROXY %q is no proxy URL: %v", settings["HTTPS_PROXY"], err)
	}
	authority, err := os.ReadFile(settings["SSL_CERT_FILE"])
	if err != nil {
		t.Fatalf("read SSL_CERT_FILE: %v", err)
	}
	roots := x509.NewCertPool()
	if !roots.AppendCertsFromPEM(authority) {
		t.Fatalf("SSL_CERT_FILE %s holds no certificate", settings["SSL_CERT_FILE"])
	}
	return &http.Client{Transport: &http.Transport{
		// HTTPS_PROXY is for https alone, so the plain Directory and token endpoint are asked directly.
		Proxy: func(r *http.Request) (*url.URL, error) {
			if r.URL.Scheme != "https" {
				return nil, nil
			}
			return proxy, nil
		},
		TLSClientConfig: &tls.Config{RootCAs: roots, MinVersion: tls.VersionTLS12},
	}}
}

// TestGoogleDirectoryServesTheBrokersGroupRead reads two groups with the broker's own group reader,
// under the settings the stand gives: its own token from the credentials file, the reader
// account's token minted at IAM by name through the proxy, and each group's members from the
// Directory. A member is listed, a person outside the group is not, and a group the stand does not
// serve is read as no fresh answer.
func TestGoogleDirectoryServesTheBrokersGroupRead(t *testing.T) {
	t.Parallel()
	stand, settings := directorySettings(t)
	for _, name := range []string{"BROKER_DIRECTORY_ACCOUNT", "BROKER_DIRECTORY_URL", "GOOGLE_APPLICATION_CREDENTIALS", "HTTPS_PROXY", "SSL_CERT_FILE"} {
		if settings[name] == "" {
			t.Fatalf("the stand gave no %s: %v", name, settings)
		}
	}
	if settings["BROKER_DIRECTORY_ACCOUNT"] != standReader {
		t.Fatalf("BROKER_DIRECTORY_ACCOUNT = %q, want the reader account %s", settings["BROKER_DIRECTORY_ACCOUNT"], standReader)
	}
	credentials, err := os.ReadFile(settings["GOOGLE_APPLICATION_CREDENTIALS"])
	if err != nil {
		t.Fatalf("read GOOGLE_APPLICATION_CREDENTIALS: %v", err)
	}
	own, err := google.CredentialsFromJSONWithType(testwait.Context(t), credentials, google.CredentialsType("authorized_user"),
		"https://www.googleapis.com/auth/cloud-platform")
	if err != nil {
		t.Fatalf("Google's own library does not read the stand's credentials file: %v", err)
	}
	reader := &groups.Reader{
		BaseURL: settings["BROKER_DIRECTORY_URL"],
		Source: groups.NewTokenSource(groups.TokenOptions{
			Account: settings["BROKER_DIRECTORY_ACCOUNT"], HTTP: clientOf(t, settings), Default: own.TokenSource,
		}),
	}
	const unserved = "nobody@example.com"
	reader.Want([]string{standOwnersGroup, standPeopleGroup, unserved})
	reader.WaitReads(testwait.Context(t))

	if listed, fresh := reader.Membership(standOwnersGroup, standMember); !listed || !fresh {
		t.Fatalf("%s in %s: listed %t, fresh %t; want a fresh read that lists the member (calls %+v)",
			standMember, standOwnersGroup, listed, fresh, stand.Calls())
	}
	if listed, fresh := reader.Membership(standOwnersGroup, standOutsider); listed || !fresh {
		t.Fatalf("%s in %s: listed %t, fresh %t; want a fresh read that does not list them", standOutsider, standOwnersGroup, listed, fresh)
	}
	if members, fresh := reader.Members(standPeopleGroup); !fresh || !slices.Equal(members, []string{standOther, standMember}) {
		t.Fatalf("%s's members = %v (fresh %t), want [%s %s]", standPeopleGroup, members, fresh, standOther, standMember)
	}
	if members, fresh := reader.Members(unserved); fresh {
		t.Fatalf("%s, which the stand does not serve, reads as %v; want no fresh answer", unserved, members)
	}

	calls := stand.Calls()
	for _, want := range []directoryCall{
		{What: "own-token", Status: http.StatusOK},
		{What: "tunnel", Detail: googleIAMHostname + ":443", Status: http.StatusOK},
		{What: "mint", Detail: standReader, Status: http.StatusOK},
		{What: "members", Detail: standOwnersGroup, Status: http.StatusOK},
		{What: "members", Detail: unserved, Status: http.StatusNotFound},
	} {
		if !slices.Contains(calls, want) {
			t.Fatalf("the stand recorded %+v; want %+v among them", calls, want)
		}
	}
	logged, err := os.ReadFile(filepath.Join(filepath.Dir(settings["GOOGLE_APPLICATION_CREDENTIALS"]), "calls.log"))
	if err != nil {
		t.Fatalf("read the stand's call log: %v", err)
	}
	if want := `{"what":"members","detail":"` + standOwnersGroup + `","status":200}`; !slices.Contains(strings.Split(string(logged), "\n"), want) {
		t.Fatalf("the call log holds %q; want the line %s, which a driver reads to say whether a broker asked for the group", logged, want)
	}
}

// TestGoogleDirectoryRefusesWhatGoogleRefuses holds the stand to the three refusals that make the
// read above mean something: the Directory refuses any token but the minted reader token, IAM
// refuses a mint of another account or with no credential, and the proxy tunnels IAM's hostname
// alone.
func TestGoogleDirectoryRefusesWhatGoogleRefuses(t *testing.T) {
	t.Parallel()
	stand, settings := directorySettings(t)
	client := clientOf(t, settings)
	send := func(method, target, bearer, body string) (int, error) {
		t.Helper()
		request, err := http.NewRequestWithContext(testwait.Context(t), method, target, strings.NewReader(body))
		if err != nil {
			t.Fatal(err)
		}
		if bearer != "" {
			request.Header.Set("Authorization", "Bearer "+bearer)
		}
		answer, err := client.Do(request)
		if err != nil {
			return 0, err
		}
		defer func() { _ = answer.Body.Close() }()
		_, _ = io.Copy(io.Discard, answer.Body)
		return answer.StatusCode, nil
	}
	members := settings["BROKER_DIRECTORY_URL"] + "/admin/directory/v1/groups/" + standOwnersGroup + "/members"
	mint := func(account string) string {
		return "https://" + googleIAMHostname + directoryMintPrefix + account + directoryMintSuffix
	}
	scoped := `{"scope": ["` + directoryMembersScope + `"]}`

	if status, err := send(http.MethodGet, members, directoryReaderToken, ""); err != nil || status != http.StatusOK {
		t.Fatalf("the members read with the reader token = %d, %v; want 200, so the refusals below are of the token", status, err)
	}
	if status, err := send(http.MethodGet, members, directoryOwnToken, ""); err != nil || status != http.StatusUnauthorized {
		t.Fatalf("the members read with the broker's own token = %d, %v; want 401", status, err)
	}
	if status, err := send(http.MethodPost, mint(standReader), directoryOwnToken, scoped); err != nil || status != http.StatusOK {
		t.Fatalf("the reader account's mint = %d, %v; want 200, so the refusals below are of the account and the credential", status, err)
	}
	if status, err := send(http.MethodPost, mint("someone-else@fixture-project.iam.gserviceaccount.com"), directoryOwnToken, scoped); err != nil || status != http.StatusForbidden {
		t.Fatalf("a mint of another account = %d, %v; want 403", status, err)
	}
	if status, err := send(http.MethodPost, mint(standReader), "", scoped); err != nil || status != http.StatusUnauthorized {
		t.Fatalf("a mint with no credential = %d, %v; want 401", status, err)
	}
	if status, err := send(http.MethodGet, "https://admin.googleapis.com/", directoryReaderToken, ""); err == nil {
		t.Fatalf("a request to admin.googleapis.com through the proxy answered %d; the proxy tunnels IAM's hostname alone", status)
	}
	if want := (directoryCall{What: "tunnel", Detail: "admin.googleapis.com:443", Status: http.StatusForbidden}); !slices.Contains(stand.Calls(), want) {
		t.Fatalf("the stand recorded %+v; want %+v among them", stand.Calls(), want)
	}
}

// TestGoogleDirectoryWritesItsSettings runs the subcommand and reads the settings file it writes,
// which names the persons group as BROKER_POLICY_GATE_PERSONS; a persons group the stand does not
// serve is a usage error.
func TestGoogleDirectoryWritesItsSettings(t *testing.T) {
	t.Parallel()
	var stdout, stderr bytes.Buffer
	if code := runGoogleDirectory(context.Background(), []string{"--group", standOwnersGroup + "=" + standMember, "--persons-group", standPeopleGroup},
		&stdout, &stderr); code != exitUsageError {
		t.Fatalf("a persons group the stand does not serve exited %d, want %d: %s", code, exitUsageError, stderr.String())
	}

	dir := t.TempDir()
	ctx, cancel := context.WithCancel(context.Background())
	exited := make(chan int, 1)
	stdout.Reset()
	stderr.Reset()
	go func() {
		exited <- runGoogleDirectory(ctx, []string{"--dir", dir,
			"--group", standOwnersGroup + "=" + standMember,
			"--group", standPeopleGroup + "=" + standOther + "," + standMember,
			"--persons-group", standPeopleGroup}, &stdout, &stderr)
	}()
	envFile := filepath.Join(dir, "env")
	content := testwait.Until(t, "the stand's settings file", func() (string, bool) {
		read, err := os.ReadFile(envFile)
		if err != nil {
			return fmt.Sprint(err), false
		}
		return string(read), true
	})
	cancel()
	if code := testwait.Receive(t, "the subcommand to stop", exited); code != 0 {
		t.Fatalf("the subcommand exited %d: %s", code, stderr.String())
	}
	lines := strings.Split(strings.TrimSpace(content), "\n")
	if !slices.Contains(lines, "BROKER_POLICY_GATE_PERSONS=group:"+standPeopleGroup) {
		t.Fatalf("the settings file holds %q; want BROKER_POLICY_GATE_PERSONS=group:%s", lines, standPeopleGroup)
	}
	if !slices.IsSorted(lines) {
		t.Fatalf("the settings file's lines are not sorted: %q", lines)
	}
	for _, line := range lines {
		if strings.Contains(line, directoryOwnToken) || strings.Contains(line, directoryReaderToken) {
			t.Fatalf("the settings file holds a token: %q", line)
		}
	}
}
