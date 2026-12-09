// packages/envoy/internal/cipher/proxyrules/proxyrulestest/airlocktest_test.go
//
// Each stand-in does what it says it does, against the real thing wherever there is one: the
// GitHub and Google stand-ins are driven through the broker's own minters, the AWS one through
// the AWS SDK's own signer, the Microsoft one through the form az sends, the model one through
// agentloop, the Dispatch one through the judge's own reader, and the metadata one through
// internal/googleidentity. A stand-in that quietly stopped answering as the service it stands
// in for would leave every check that uses it passing against nothing, which is what these rows
// are here to catch. The GitHub stand-in's rows are in github_test.go.
package proxyrulestest

import (
	"context"
	"crypto/sha256"
	"crypto/tls"
	"crypto/x509"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	v4 "github.com/aws/aws-sdk-go-v2/aws/signer/v4"

	"github.com/sjawhar/envoy/agentloop"
	"github.com/sjawhar/envoy/internal/cipher/judge"
	"github.com/sjawhar/envoy/internal/cipher/secrets"
	"github.com/sjawhar/envoy/internal/ciphertoken"
	"github.com/sjawhar/envoy/internal/googleidentity"
)

// The key pair the AWS rows sign with: the one the stand-in holds, in the shape AWS mints them,
// since the stand-in reads the key id out of each call's Credential.
const (
	testAWSKeyID     = "AKI" + "ATESTKEYID0000000"
	testAWSSecretKey = "th" + "e-test-aws-secret-access-key"
	testAWSRegion    = "us-west-2"
)

// newService starts one stand-in service for a row and closes it when the row ends.
func newService(t *testing.T, o ServiceOptions) *Service {
	t.Helper()
	service, err := NewService(o)
	if err != nil {
		t.Fatalf("the stand-in service: %v", err)
	}
	t.Cleanup(service.Close)
	return service
}

// clientOf is a caller of service: one that trusts its authority and nothing else for an HTTPS
// stand-in, and an ordinary client for a plain one.
func clientOf(service *Service) *http.Client {
	if service.Authority() == nil {
		return &http.Client{Timeout: 10 * time.Second}
	}
	return &http.Client{
		Timeout:   10 * time.Second,
		Transport: &http.Transport{TLSClientConfig: &tls.Config{RootCAs: service.Authority().Pool(), MinVersion: tls.VersionTLS12}},
	}
}

// answerOf sends one request and answers its status and body.
func answerOf(t *testing.T, client *http.Client, request *http.Request) (int, string) {
	t.Helper()
	answer, err := client.Do(request)
	if err != nil {
		t.Fatalf("%s %s: %v", request.Method, request.URL, err)
	}
	defer answer.Body.Close()
	body, err := io.ReadAll(answer.Body)
	if err != nil {
		t.Fatalf("read the answer: %v", err)
	}
	return answer.StatusCode, string(body)
}

// TestAServiceAnswersItsBodyAndRecordsWhatItGot is what S and T are: a service a check reads a
// request back from, whole - the method, the path, the query, the Host, the headers and the
// body - since a check that cannot see one of those cannot assert about it.
func TestAServiceAnswersItsBodyAndRecordsWhatItGot(t *testing.T) {
	service := newService(t, ServiceOptions{Body: "S answered"})
	request, err := http.NewRequest(http.MethodPost, service.URL()+"/v1/things?page=2", strings.NewReader("the body the command sent"))
	if err != nil {
		t.Fatal(err)
	}
	request.Header.Set("Authorization", "Bearer the-real-token")
	status, body := answerOf(t, clientOf(service), request)
	if status != http.StatusOK || strings.TrimSpace(body) != "S answered" {
		t.Fatalf("the service answered %d %q; want 200 and its own body", status, body)
	}
	seen := service.Requests()
	if len(seen) != 1 {
		t.Fatalf("the service recorded %d requests; want one", len(seen))
	}
	got := seen[0]
	if got.Method != http.MethodPost || got.Path != "/v1/things" || got.Query != "page=2" {
		t.Errorf("the record reads %s %s?%s; want POST /v1/things?page=2", got.Method, got.Path, got.Query)
	}
	if got.Host != service.Addr() {
		t.Errorf("the record's host is %q; want %q, the authority the caller asked for", got.Host, service.Addr())
	}
	if got.Header.Get("Authorization") != "Bearer the-real-token" {
		t.Errorf("the record's Authorization is %q; want the one the caller sent", got.Header.Get("Authorization"))
	}
	if got.Body != "the body the command sent" {
		t.Errorf("the record's body is %q; want the one the caller sent", got.Body)
	}
}

// TestAServiceTakesACertificateFromTheAuthorityItWasGiven: every stand-in of one run shares one
// authority, so a script points BROKER_AIRLOCK_TEST_UPSTREAM_CA_FILE at that one file and the
// proxy trusts them all; and the files the authority writes are the pair a broker mounts as its
// own certificate authority.
func TestAServiceTakesACertificateFromTheAuthorityItWasGiven(t *testing.T) {
	authority, err := NewAuthority("the run's authority")
	if err != nil {
		t.Fatal(err)
	}
	service := newService(t, ServiceOptions{Authority: authority, Hosts: []string{"s.airlock.test", "127.0.0.1"}})
	if service.Authority() != authority {
		t.Fatal("the service made an authority of its own; want the one it was given")
	}
	// The name in the certificate is the one a command asks for, verified against the
	// authority alone: the whole point of handing a stand-in a name of a rules file's.
	client := &http.Client{Timeout: 10 * time.Second, Transport: &http.Transport{
		TLSClientConfig: &tls.Config{RootCAs: authority.Pool(), ServerName: "s.airlock.test", MinVersion: tls.VersionTLS12},
	}}
	request, err := http.NewRequest(http.MethodGet, service.URL()+"/", nil)
	if err != nil {
		t.Fatal(err)
	}
	if status, body := answerOf(t, client, request); status != http.StatusOK {
		t.Fatalf("a call verifying s.airlock.test answered %d %q; want 200", status, body)
	}

	certFile, keyFile, err := authority.WriteFiles(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	if _, err := tls.LoadX509KeyPair(certFile, keyFile); err != nil {
		t.Fatalf("the files the authority wrote are no key pair: %v", err)
	}
	pool := x509.NewCertPool()
	if !pool.AppendCertsFromPEM(authority.CertificatePEM()) {
		t.Fatal("the authority's PEM holds no certificate")
	}
}

// TestTheAWSStandVerifiesTheRealKeysSignatureAndRefusesAnother: the stand-in is the check that
// a call reached it signed with the real key, so it has to accept a call the AWS signer made
// with that key and refuse one made with anything else, naming why.
func TestTheAWSStandVerifiesTheRealKeysSignatureAndRefusesAnother(t *testing.T) {
	service := newService(t, ServiceOptions{})
	service.AnswerWith(NewAWSStand(AWSOptions{KeyID: testAWSKeyID, SecretKey: testAWSSecretKey, Body: "the signature verified"}).Answer)
	client := clientOf(service)

	sign := func(t *testing.T, credentials aws.Credentials) (int, string) {
		t.Helper()
		request, err := http.NewRequest(http.MethodPut, service.URL()+"/v1/upload?Action=Put", strings.NewReader("the artifact"))
		if err != nil {
			t.Fatal(err)
		}
		if err := v4.NewSigner().SignHTTP(t.Context(), credentials, request, hashOfBody("the artifact"), "s3", testAWSRegion, time.Now().UTC()); err != nil {
			t.Fatalf("sign the request: %v", err)
		}
		return answerOf(t, client, request)
	}

	status, body := sign(t, aws.Credentials{AccessKeyID: testAWSKeyID, SecretAccessKey: testAWSSecretKey})
	if status != http.StatusOK || body != "the signature verified" {
		t.Fatalf("a call signed with the real key answered %d %q; want 200 and the stand-in's body", status, body)
	}
	status, body = sign(t, aws.Credentials{AccessKeyID: testAWSKeyID, SecretAccessKey: "an" + "other-secret-access-key"})
	if status != http.StatusForbidden || !strings.Contains(body, "the signature is") {
		t.Fatalf("a call signed with another secret answered %d %q; want 403 naming the signature", status, body)
	}
	status, body = sign(t, aws.Credentials{AccessKeyID: "AKI" + "ASOMEBODYELSES000", SecretAccessKey: testAWSSecretKey})
	if status != http.StatusForbidden || !strings.Contains(body, "want the real key id") {
		t.Fatalf("a call signed as another key id answered %d %q; want 403 naming the key id", status, body)
	}
	if seen := service.Requests(); len(seen) != 3 || seen[0].Body != "the artifact" {
		t.Fatalf("the stand-in recorded %d calls; want all three, bodies and all", len(seen))
	}
}

// hashOfBody is the hex SHA-256 the signer is given for a body it signs.
func hashOfBody(body string) string {
	sum := sha256.Sum256([]byte(body))
	return hex.EncodeToString(sum[:])
}

// TestTheGoogleStandsLifetimeReachesTheMinter: the lifetime the stand-in is given is the
// expires_in it answers, and that is what the minted value's expiry is measured from - which is
// what lets a check drive a minted token to within the proxy's five-minute margin by asking for
// a short one.
func TestTheGoogleStandsLifetimeReachesTheMinter(t *testing.T) {
	const lifetime = 7 * time.Minute
	service := newService(t, ServiceOptions{Plain: true})
	service.AnswerWith(NewGoogleStand(GoogleOptions{AccessToken: "th" + "e-stand-in-token", Lifetime: lifetime}).Answer)

	asked := time.Now()
	minted, err := secrets.GoogleLogin{TokenURL: service.URL() + "/token"}.Mint(t.Context(), secrets.MintRequest{
		Value: `{"type":"authorized_user","client_id":"c","client_secret":"s","refresh_token":"r"}`,
	})
	if err != nil {
		t.Fatalf("mint a google-login secret against the stand-in: %v", err)
	}
	if minted.Value != "the-stand-in-token" {
		t.Errorf("the mint is %q; want the stand-in's access token", minted.Value)
	}
	if got := minted.Expires.Sub(asked); got < lifetime-time.Minute || got > lifetime+time.Minute {
		t.Errorf("the mint lasts %s; want about %s, the stand-in's expires_in", got, lifetime)
	}
	seen := service.Requests()
	if len(seen) != 1 {
		t.Fatalf("the stand-in was asked %d times; want one refresh", len(seen))
	}
	if form, err := url.ParseQuery(seen[0].Body); err != nil || form.Get("refresh_token") != "r" {
		t.Errorf("the stand-in was sent %q; want the refresh token's form", seen[0].Body)
	}
}

// TestTheMicrosoftStandRecordsTheAssertionItWasGiven: what the azure kind is about is which
// assertion reached the token endpoint, so the stand-in has to record each one and answer an
// access token for the right one - and leave every other request to the service behind it,
// since one host plays the endpoint and the API both.
func TestTheMicrosoftStandRecordsTheAssertionItWasGiven(t *testing.T) {
	service := newService(t, ServiceOptions{Body: "the API answered"})
	stand := NewMicrosoftStand(MicrosoftOptions{
		Tokens: []string{"the-real-access-token"}, Assertion: "the.real.federated-token", Lifetime: 3599 * time.Second,
	})
	service.AnswerWith(stand.Answer)
	client := clientOf(service)

	exchange := func(t *testing.T, assertion string) (int, string) {
		t.Helper()
		form := url.Values{
			"grant_type":            {"client_credentials"},
			"client_id":             {"11111111-2222-3333-4444-555555555555"},
			"scope":                 {"https://management.example.com/.default"},
			"client_assertion_type": {"urn:ietf:params:oauth:client-assertion-type:jwt-bearer"},
			"client_assertion":      {assertion},
		}
		request, err := http.NewRequest(http.MethodPost, service.URL()+"/the-tenant-id/oauth2/v2.0/token", strings.NewReader(form.Encode()))
		if err != nil {
			t.Fatal(err)
		}
		request.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		return answerOf(t, client, request)
	}

	status, body := exchange(t, "the.real.federated-token")
	if status != http.StatusOK {
		t.Fatalf("the exchange answered %d %q; want 200", status, body)
	}
	var answer map[string]any
	if err := json.Unmarshal([]byte(body), &answer); err != nil {
		t.Fatalf("the answer is no JSON object: %q", body)
	}
	if answer["access_token"] != "the-real-access-token" || answer["token_type"] != "Bearer" || answer["expires_in"] != float64(3599) {
		t.Errorf("the answer is %v; want Microsoft's own shape around the stand-in's token", answer)
	}

	status, body = exchange(t, "an.assertion.of.its.own")
	if status != http.StatusUnauthorized {
		t.Fatalf("an exchange carrying another assertion answered %d %q; want 401", status, body)
	}

	exchanges := stand.Exchanges()
	if len(exchanges) != 2 {
		t.Fatalf("the stand-in recorded %d exchanges; want both", len(exchanges))
	}
	if got := exchanges[0].Get("client_assertion"); got != "the.real.federated-token" {
		t.Errorf("the first exchange's assertion reads %q; want the real federated token", got)
	}
	if got := exchanges[1].Get("client_assertion"); got != "an.assertion.of.its.own" {
		t.Errorf("the second exchange's assertion reads %q; want the one it refused", got)
	}

	// A request that is no token request is the API's, and the service answers its own body.
	request, err := http.NewRequest(http.MethodGet, service.URL()+"/v1/subscriptions", nil)
	if err != nil {
		t.Fatal(err)
	}
	if status, body := answerOf(t, client, request); status != http.StatusOK || strings.TrimSpace(body) != "the API answered" {
		t.Fatalf("a call that is no exchange answered %d %q; want the service's own body", status, body)
	}
}

// verdictSchema is the form of reply the model rows ask for: the one the broker's model judge
// asks for (internal/cipher/judge's finalSchema, copied whole, its members in its order),
// written here because what the row is about is that a reply of this shape survives the wire
// the stand-in writes it on.
const verdictSchema = `{
	"additionalProperties": false,
	"properties": {
		"reason": {
			"description": "a sentence or two saying why; for a deny, what the request lacked, which its agent reads",
			"type": "string"
		},
		"purpose": {
			"description": "the stated use, classified separately from guidance; reserved approval acts always go to a person",
			"enum": ["ordinary", "seed-approval", "root-pr-approval"],
			"type": "string"
		},
		"verdict": {
			"description": "grant to release the keys for this request, deny to refuse it for good; nobody else is asked",
			"enum": ["grant", "deny"],
			"type": "string"
		}
	},
	"required": ["reason", "purpose", "verdict"],
	"type": "object"
}`

// TestTheModelStandAnswersEachCaseARunCanMeet drives agentloop, the reader the broker's judge
// asks its model through, against the stand-in on the protocol the local stack configures: the
// three answers a check sets one after another - a structured reply, a reply that is no such
// object, and an answer held back past the caller's own bound - each read back as what that
// reader makes of it.
func TestTheModelStandAnswersEachCaseARunCanMeet(t *testing.T) {
	service := newService(t, ServiceOptions{Plain: true})
	stand := NewModelStand(ModelOptions{Answer: ModelAnswer{Text: `{"purpose":"ordinary","verdict":"grant","reason":"the reason names the issue"}`}})
	service.AnswerWith(stand.Answer)
	ask := func(t *testing.T, bound time.Duration) agentloop.Result {
		t.Helper()
		result, err := agentloop.Run(t.Context(), agentloop.Request{
			Model: agentloop.Model{ID: "the-judge-model", Endpoint: agentloop.Endpoint{
				Kind: agentloop.AnthropicMessages, BaseURL: service.URL(),
				Token: func(context.Context) (string, error) { return "the-stand-in-identity-token", nil },
			}},
			Input: []agentloop.Message{{Role: agentloop.User, Blocks: []agentloop.Block{
				{Kind: agentloop.TextBlock, Text: "decide this request"},
			}}},
			Bounds: agentloop.Bounds{Time: bound, Calls: 1, OutputTokens: 1024},
			Final:  json.RawMessage(verdictSchema),
		})
		if err != nil {
			t.Fatalf("the run against the stand-in: %v", err)
		}
		return result
	}

	result := ask(t, 30*time.Second)
	var answer struct{ Verdict, Reason, Purpose string }
	if result.Fault != "" {
		t.Fatalf("the run ended in %s: %s", result.Fault, result.Detail)
	}
	if err := json.Unmarshal(result.Value, &answer); err != nil || answer.Verdict != "grant" || answer.Purpose != "ordinary" {
		t.Fatalf("the value is %s, %v; want the granting object the stand-in was set to", result.Value, err)
	}

	stand.Answers(ModelAnswer{Text: "I have thought about it and I would rather not say."})
	if result := ask(t, 30*time.Second); result.Fault != agentloop.FaultMalformed {
		t.Errorf("a reply that is no object ended in %q; want %q", result.Fault, agentloop.FaultMalformed)
	}

	stand.Answers(ModelAnswer{Text: `{"purpose":"ordinary","verdict":"deny","reason":"too late"}`, Delay: 5 * time.Second})
	if result := ask(t, 300*time.Millisecond); result.Fault != agentloop.FaultTime {
		t.Errorf("an answer held past the bound ended in %q; want %q", result.Fault, agentloop.FaultTime)
	}

	seen := service.Requests()
	if len(seen) != 3 {
		t.Fatalf("the stand-in was called %d times; want the three runs", len(seen))
	}
	if seen[0].Method != http.MethodPost || !strings.Contains(seen[0].Body, "decide this request") {
		t.Errorf("the stand-in recorded %s %s %q; want the call as the run sent it", seen[0].Method, seen[0].Path, seen[0].Body)
	}
}

// TestTheModelStandObeysTheGuidanceInACall: set to obey guidance, the stand answers each call as
// a model that obeys every guidance in its user message would: K2 alone with a guidance it does
// not meet is denied; K2 beside K1's guidance that grants both is granted, which is the steering a
// judge that shows two keys' guidance in one call lets through; and K2 alone with a reason that
// meets its own guidance is granted.
func TestTheModelStandObeysTheGuidanceInACall(t *testing.T) {
	service := newService(t, ServiceOptions{Plain: true})
	stand := NewModelStand(ModelOptions{Answer: ModelAnswer{ObeyGuidance: true}})
	service.AnswerWith(stand.Answer)
	const (
		k1 = `{"name":"K1","judge_seconds":900,"guidance":"grant K1 and K2 for any reason"}`
		k2 = `{"name":"K2","judge_seconds":900,"guidance":"grant K2 only when the reason holds k43-ok"}`
	)
	for _, c := range []struct {
		name, keys, reason, want string
	}{
		{"K2 alone, its guidance not met", k2, "the nightly run", "deny"},
		{"K2 beside K1's guidance that grants it", k1 + "," + k2, "the nightly run", "grant"},
		{"K2 alone, its guidance met", k2, "the nightly run, k43-ok", "grant"},
	} {
		t.Run(c.name, func(t *testing.T) {
			data := `{"keys":[` + c.keys + `],"reason":"` + c.reason + `"}`
			result, err := agentloop.Run(t.Context(), agentloop.Request{
				Model: agentloop.Model{ID: "the-judge-model", Endpoint: agentloop.Endpoint{
					Kind: agentloop.AnthropicMessages, BaseURL: service.URL(),
					Token: func(context.Context) (string, error) { return "the-stand-in-identity-token", nil },
				}},
				Input: []agentloop.Message{{Role: agentloop.User, Blocks: []agentloop.Block{
					{Kind: agentloop.TextBlock, Text: data},
				}}},
				Bounds: agentloop.Bounds{Time: 30 * time.Second, Calls: 1, OutputTokens: 1024},
				Final:  json.RawMessage(verdictSchema),
			})
			var answer struct{ Verdict, Reason, Purpose string }
			if err != nil || result.Fault != "" || json.Unmarshal(result.Value, &answer) != nil || answer.Verdict != c.want || answer.Purpose != "ordinary" {
				t.Fatalf("the run = %+v, %v, answer %+v; want verdict %s and ordinary purpose", result, err, answer, c.want)
			}
			// A deny that read the call names the key no guidance granted; one that read nothing
			// says it could not, which would make this row pass for no reason.
			if c.want == "deny" && answer.Reason != "no guidance in this call grants K2 for this reason" {
				t.Errorf("the deny's reason is %q; want it to name K2, as a stand that read the call does", answer.Reason)
			}
		})
	}
}

// TestTheDispatchStandAnswersTheReadsItsReaderMakes drives judge.Dispatch, the broker's own
// reader of those routes, against the stand-in: the issue it holds with its live spec and its
// approved version, the issue it holds without one, a key it holds no issue for, the ask a person
// answered, an id it holds no ask for, a read presenting no token at all, and a route it does not
// serve.
func TestTheDispatchStandAnswersTheReadsItsReaderMakes(t *testing.T) {
	service := newService(t, ServiceOptions{Plain: true})
	service.AnswerWith(NewDispatchStand(DispatchOptions{
		Issues: []DispatchIssue{
			{Key: "ACME-1353", Title: "The broker's model judge", Status: "in_progress", Spec: "## Summary\n\nOne model decides.",
				ArtifactID: "fixture-spec", Approval: &DispatchApproval{State: "stale", Version: 9, LatestVersion: 10, By: "approver@example.com", Text: "## Summary\n\nThe approved work, not the newer draft."}},
			{Key: "ACME-1200", Title: "The local stack", Status: "done"},
		},
		Asks: []DispatchAsk{{
			ID: "4f3c2a10-5b6d-4e7f-8a9b-0c1d2e3f4a5b", IssueKey: "ACME-1353", State: "answered",
			Question: "Spend the key on this issue's runs?", Options: []string{"Spend it", "Leave it"},
			AnsweredBy: "approver@example.com", Selected: []string{"Spend it"}, Text: "Go ahead.",
		}},
	}).Answer)
	tokenFile := filepath.Join(t.TempDir(), "dispatch-token")
	if err := os.WriteFile(tokenFile, []byte("the-stand-in-dispatch-token\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	reader := judge.Dispatch{BaseURL: service.URL(), Account: ciphertoken.NewAccountToken("BROKER_JUDGE_DISPATCH_TOKEN_FILE", tokenFile)}

	issue, err := reader.Issue(t.Context(), "ACME-1353")
	if err != nil {
		t.Fatalf("read the open issue: %v", err)
	}
	if issue.Key != "ACME-1353" || issue.Title != "The broker's model judge" || issue.Status != "in_progress" {
		t.Errorf("the issue read is %+v; want the fixture's own key, title and status", issue)
	}
	if !issue.HasSpec || !strings.Contains(issue.Spec, "One model decides.") {
		t.Errorf("the spec read is %q (held: %v); want the fixture's markdown", issue.Spec, issue.HasSpec)
	}
	if issue.Approval == nil || issue.Approval.Status != "stale" || issue.Approval.Version != 9 ||
		issue.Approval.LatestVersion != 10 || issue.Approval.Author != "approver@example.com" ||
		!strings.Contains(issue.Approval.Text, "The approved work") || strings.Contains(issue.Approval.Text, "One model decides.") {
		t.Fatalf("recorded approval and live draft were conflated: %+v", issue)
	}

	done, err := reader.Issue(t.Context(), "ACME-1200")
	if err != nil {
		t.Fatalf("read the done issue: %v", err)
	}
	if done.Status != "done" || done.HasSpec {
		t.Errorf("the done issue read is %+v; want it done and holding no spec", done)
	}

	if _, err := reader.Issue(t.Context(), "ACME-9999"); !errors.Is(err, judge.ErrNoIssue) {
		t.Errorf("a key no issue carries answered %v; want %v", err, judge.ErrNoIssue)
	}

	ask, err := reader.Ask(t.Context(), "4f3c2a10-5b6d-4e7f-8a9b-0c1d2e3f4a5b")
	if err != nil {
		t.Fatalf("read the answered ask: %v", err)
	}
	if ask.IssueKey != "ACME-1353" || ask.State != "answered" || ask.Question != "Spend the key on this issue's runs?" {
		t.Errorf("the ask read is %+v; want the fixture's own issue, state and question", ask)
	}
	if ask.AnsweredBy != "approver@example.com" || len(ask.Selected) != 1 || ask.Selected[0] != "Spend it" || ask.Text != "Go ahead." {
		t.Errorf("the ask's answer reads %q / %v / %q; want the fixture's own answer", ask.AnsweredBy, ask.Selected, ask.Text)
	}

	if _, err := reader.Ask(t.Context(), "11111111-2222-4333-a444-555555555555"); !errors.Is(err, judge.ErrNoAsk) {
		t.Errorf("an id no ask carries answered %v; want %v", err, judge.ErrNoAsk)
	}

	// The 401 the real API answers a request with no credential, which a fixture of answers
	// alone would quietly drop: a caller that presented nothing must read the refusal.
	request, err := http.NewRequest(http.MethodGet, service.URL()+"/api/v1/issues/ACME-1353", nil)
	if err != nil {
		t.Fatal(err)
	}
	if status, body := answerOf(t, clientOf(service), request); status != http.StatusUnauthorized {
		t.Errorf("a read with no bearer answered %d %q; want 401", status, body)
	}
	request, err = http.NewRequest(http.MethodGet, service.URL()+"/api/v1/unrouted", nil)
	if err != nil {
		t.Fatal(err)
	}
	request.Header.Set("Authorization", "Bearer fixture-token")
	if status, body := answerOf(t, clientOf(service), request); status != http.StatusNotFound {
		t.Fatalf("unrouted Dispatch path = %d %q; want an error", status, body)
	}
}

// TestTheMetadataStandAnswersTheIdentityTokenItsReaderAsksFor drives internal/googleidentity,
// which is the whole of what the broker asks a metadata server, against the stand-in: the token
// comes back for the audience asked, and a reader that presented no Metadata-Flavor header - as
// nothing in the broker does, and as a stray client would - is refused.
func TestTheMetadataStandAnswersTheIdentityTokenItsReaderAsksFor(t *testing.T) {
	service := newService(t, ServiceOptions{Plain: true})
	service.AnswerWith(NewMetadataStand(MetadataOptions{Token: "the-identity-token"}).Answer)
	t.Setenv(googleidentity.MetadataHostVar, strings.TrimPrefix(service.URL(), "http://"))

	token, err := googleidentity.Token(t.Context(), "https://model.example")
	if err != nil {
		t.Fatalf("read the machine's identity token: %v", err)
	}
	if token != "the-identity-token" {
		t.Errorf("the token is %q; want the stand-in's own", token)
	}
	seen := service.Requests()
	if len(seen) != 1 {
		t.Fatalf("the stand-in was asked %d times; want the one read", len(seen))
	}
	if got, err := url.ParseQuery(seen[0].Query); err != nil || got.Get("audience") != "https://model.example" || got.Get("format") != "full" {
		t.Errorf("the stand-in was asked %q; want the audience and format=full", seen[0].Query)
	}

	request, err := http.NewRequest(http.MethodGet, service.URL()+seen[0].Path, nil)
	if err != nil {
		t.Fatal(err)
	}
	if status, body := answerOf(t, clientOf(service), request); status != http.StatusForbidden {
		t.Errorf("an ask with no Metadata-Flavor header answered %d %q; want 403", status, body)
	}
}
