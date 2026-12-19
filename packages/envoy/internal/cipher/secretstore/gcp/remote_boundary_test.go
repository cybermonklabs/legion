package gcp

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"golang.org/x/oauth2"
	"golang.org/x/oauth2/google"

	"github.com/sjawhar/envoy/internal/cipherclient"
	"github.com/sjawhar/envoy/internal/redact/redacttest"
	"github.com/sjawhar/envoy/internal/shellword"
)

// TestAGcloudRefusalPrintsNoneOfItsWords: gcloud that cannot print an access token writes Google's
// answer to the refresh it failed on its standard error, a URL carrying a credential among it; the
// gcloud sign-in's error, which quotes none of that standard error (runGcloud discards it), prints
// none of the credential.
func TestAGcloudRefusalPrintsNoneOfItsWords(t *testing.T) {
	// Not parallel: it sets PATH for the whole process (t.Setenv).
	dir := t.TempDir()
	script := strings.Join([]string{
		"#!/bin/sh",
		`case "$1 $2" in`,
		`"auth list") printf '[{"account":"ada@example.com","status":"ACTIVE"}]\n' ;;`,
		`"auth print-access-token") printf '%s\n' ` + shellword.Word("ERROR: (gcloud.auth.print-access-token) "+redacttest.Words) + ` >&2; exit 1 ;;`,
		"esac",
		"",
	}, "\n")
	if err := os.WriteFile(filepath.Join(dir, "gcloud"), []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", dir)
	opts := Options{}.WithDefaults()
	run := func(cmd *exec.Cmd) error { return cmd.Run() }
	gcloud, err := findGcloud(opts, run, 0)
	if err != nil {
		t.Fatalf("findGcloud: %v", err)
	}
	err = (&writer{opts: opts, run: run}).signInWithGcloud(context.Background(), sourceActiveGcloud, "the active gcloud account", gcloud, "", nil)
	if err == nil {
		t.Fatal("the gcloud sign-in answered no error for a gcloud that prints no token")
	}
	redacttest.RequireNone(t, "agent-secrets.gcloud-sign-in", err.Error())
}

// answering is an http.RoundTripper that answers every request with answer.
type answering func(*http.Request) *http.Response

func (a answering) RoundTrip(r *http.Request) (*http.Response, error) { return a(r), nil }

// refusingSource is a token source whose every Token is an OAuth error answer whose description
// quotes a URL that carries a credential, as Google's token endpoint can answer a refresh.
type refusingSource struct{}

func (refusingSource) Token() (*oauth2.Token, error) {
	return nil, &oauth2.RetrieveError{Response: &http.Response{StatusCode: http.StatusBadRequest, Status: "400 Bad Request"},
		ErrorCode: "invalid_grant", ErrorDescription: redacttest.Words}
}

// TestTheUserinfoReadPrintsNoneOfGooglesWords: the userinfo read --owner me makes
// (writer.PersonEmail) prints none of a credential's URL Google's words quote: neither the body of
// a refusal it answers (userinfo's status line and body, including the bearer it echoes), nor the
// refusal of the token source the read asks for a token through its oauth2.Transport, which comes
// back inside that client's *url.Error. The bearer comes before the URL, which the rule reads as
// clean and prints, so only the answer's own request record (redact.Carried) keeps the bearer out:
// words after the URL's query would make the whole body not readable, which hides the echo whether
// or not the record is read. The read sends over cipherclient's transport, which the test sets.
func TestTheUserinfoReadPrintsNoneOfGooglesWords(t *testing.T) {
	// Not parallel: it sets the transport of every client internal/cipherclient makes in the process (cipherclient.SetTransport).
	t.Cleanup(func() { cipherclient.SetTransport(nil) })
	cipherclient.SetTransport(answering(func(r *http.Request) *http.Response {
		body := "the request carried " + r.Header.Get("Authorization") + " to " + redacttest.Words
		return &http.Response{StatusCode: http.StatusForbidden, Status: "403 Forbidden", Header: http.Header{},
			Body: io.NopCloser(strings.NewReader(body)), Request: r}
	}))
	for name, source := range map[string]oauth2.TokenSource{
		"a refused userinfo read":  oauth2.StaticTokenSource(&oauth2.Token{AccessToken: redacttest.Token, TokenType: "Bearer"}),
		"a token source's refusal": refusingSource{},
	} {
		t.Run(name, func(t *testing.T) {
			_, err := userinfo(context.Background(), &google.Credentials{TokenSource: source})
			if err == nil {
				t.Fatal("userinfo answered no error")
			}
			redacttest.RequireNone(t, "agent-secrets.userinfo", err.Error())
		})
	}
}

// TestTheUserinfoEmailPrintsNoTokenItsReadCarried: --owner me reads the person's email from Google's
// userinfo endpoint with the sign-in's bearer (userinfo), and whatever answers in Google's place
// echoes that bearer as the email, shaped as a service account's. PersonEmail's refusal prints none
// of it: the email is held as redact.RemoteText, decoded with the read's record, and taken as an
// email only where the rule prints it as it came (RemoteText.SendBack). Control: a person's email
// is still answered, lowercased. The read sends over cipherclient's transport, which the test
// sets. Captures agent-secrets.answer-words/userinfo-email.
func TestTheUserinfoEmailPrintsNoTokenItsReadCarried(t *testing.T) {
	// Not parallel: it sets the transport of every client internal/cipherclient makes in the process (cipherclient.SetTransport).
	for _, row := range []struct {
		name  string
		email func(bearer string) string
		want  string
	}{
		{"an email that echoes the bearer", func(bearer string) string { return bearer + "@demo.iam.gserviceaccount.com" }, ""},
		{"control: a person's email", func(string) string { return "Ada@Example.com" }, "ada@example.com"},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Cleanup(func() { cipherclient.SetTransport(nil) })
			cipherclient.SetTransport(answering(func(r *http.Request) *http.Response {
				bearer := strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer ")
				body, _ := json.Marshal(map[string]string{"email": row.email(bearer)})
				return &http.Response{StatusCode: http.StatusOK, Status: "200 OK", Header: http.Header{"Content-Type": {"application/json"}},
					Body: io.NopCloser(bytes.NewReader(body)), Request: r}
			}))
			b := &writer{
				opts:         Options{}.WithDefaults(),
				creds:        &google.Credentials{TokenSource: oauth2.StaticTokenSource(&oauth2.Token{AccessToken: redacttest.Token, TokenType: "Bearer"})},
				sourcePhrase: "the sign-in under test",
			}
			email, err := b.PersonEmail(context.Background())
			if row.want != "" {
				if err != nil || email != row.want {
					t.Fatalf("PersonEmail = %q, %v; want %q", email, err, row.want)
				}
				return
			}
			if err == nil {
				t.Fatalf("PersonEmail took %q, an email that echoes the bearer its read carried", email)
			}
			redacttest.RequireNoPiece(t, "agent-secrets.answer-words/userinfo-email", err.Error(), redacttest.Token)
			if !strings.Contains(err.Error(), "not printed") {
				t.Errorf("the refusal %q does not say the email is not printed", err)
			}
		})
	}
}
