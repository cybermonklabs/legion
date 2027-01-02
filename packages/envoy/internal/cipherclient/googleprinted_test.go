package cipherclient

import (
	"context"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestAGoogleRefusalPrintsItsStatusAndCodeAlone(t *testing.T) {
	t.Parallel()
	const external = "external-hunter2pwSUBJECT"
	const federated = "federated-hunter2pwACCESS"
	sts := newRawServer(t, func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/refuse/v1/token" {
			w.WriteHeader(http.StatusBadRequest)
			w.Write([]byte(`{"error":"invalid_grant","error_description":"echo of ` + external + `"}`))
			return
		}
		w.Header().Set("Content-Type", "application/json")
		w.Write([]byte(`{"access_token":"` + federated + `"}`))
	})
	iam := newRawServer(t, func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusForbidden)
		w.Write([]byte(`{"error":{"code":403,"message":"echo of ` + federated + `","status":"PERMISSION_DENIED"}}`))
	})
	file := filepath.Join(t.TempDir(), "token")
	if err := os.WriteFile(file, []byte(external+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	pool := func(stsURL string) *PoolIdentity {
		return &PoolIdentity{
			Subject: NewProjectedToken(file), Audience: "//iam.googleapis.com/example",
			ServiceAccount: "example-fleet@example-project.iam.gserviceaccount.com", TokenAudience: "example-client",
			SecurityTokenServiceURL: stsURL, IAMCredentialsURL: iam, HTTP: &http.Client{Transport: ownTransport(t)},
		}
	}
	holds := func(t *testing.T, what, text string, want ...string) {
		t.Helper()
		for _, secret := range []string{external, federated, "hunter2pw", "tokuser9f3"} {
			if strings.Contains(text, secret) {
				t.Errorf("%s = %q, which holds %q", what, text, secret)
			}
		}
		for _, w := range want {
			if !strings.Contains(text, w) {
				t.Errorf("%s = %q, want it to name %q", what, text, w)
			}
		}
	}

	_, _, err := pool(sts + "/refuse/v1/token").Token(context.Background())
	if err == nil {
		t.Fatal("the pool minted through a refusing security token service")
	}
	holds(t, "the security token service's refusal", err.Error(), sts+"/refuse/v1/token", "HTTP 400", "invalid_grant")
	exchange := err.Error()

	_, _, err = pool(sts + "/v1/token").Token(context.Background())
	if err == nil {
		t.Fatal("the pool minted through a refusing IAM Credentials")
	}
	holds(t, "IAM Credentials' refusal", err.Error(), "generateIdToken", iam, "HTTP 403", "PERMISSION_DENIED")
	if strings.Contains(exchange, "generateIdToken") || strings.Contains(exchange, iam) {
		t.Errorf("the security token service's refusal = %q, which names IAM Credentials' call", exchange)
	}

	userinfo := "tokuser9f3" + ":" + "hunter2pw"
	withCredential := strings.Replace(sts, "http://", "http://"+userinfo+"@", 1) + "/refuse/v1/token"
	_, _, err = pool(withCredential).Token(context.Background())
	if err == nil {
		t.Fatal("the pool minted through a refusing security token service")
	}
	holds(t, "the refusal beside a URL that carries a credential", err.Error(), "HTTP 400")
	before, after, _ := strings.Cut(exchange, sts+"/refuse/v1/token")
	shown, ok := strings.CutPrefix(err.Error(), before)
	if ok {
		shown, ok = strings.CutSuffix(shown, after)
	}
	if !ok || shown == "" || strings.Contains(shown, "tokuser9f3") || strings.Contains(shown, "hunter2pw") || strings.Contains(shown, strings.TrimPrefix(sts, "http://")) {
		t.Errorf("the refusal beside a URL that carries a credential = %q; want the refusal of the same exchange, %q, with its URL withheld", err, exchange)
	}
}

func TestACredentialsFilePrintsItsSettingAndNeverItsPathOrContent(t *testing.T) {
	// Not parallel: t.Setenv of credentialsFileVar
	const secret = "hunter2pwCREDFILE"
	check := func(t *testing.T, what, text string) {
		t.Helper()
		if strings.Contains(text, secret) {
			t.Errorf("%s = %q, which holds the credential", what, text)
		}
		if !strings.Contains(text, credentialsFileVar) {
			t.Errorf("%s = %q, want it to name %s", what, text, credentialsFileVar)
		}
	}
	t.Setenv(credentialsFileVar, filepath.Join(t.TempDir(), secret))
	if _, _, err := externalAccountFor("agent-secrets-vm", os.Getenv); err == nil {
		t.Fatal("externalAccountFor read a file that is not there")
	} else {
		check(t, "the missing file's error", err.Error())
	}

	file := filepath.Join(t.TempDir(), "credentials.json")
	if err := os.WriteFile(file, []byte(`{"type":"`+secret+`"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv(credentialsFileVar, file)
	if _, reason, err := externalAccountFor("agent-secrets-vm", os.Getenv); err != nil || reason == "" {
		t.Fatalf("externalAccountFor = %q, %v; want a reason it skipped the file", reason, err)
	} else {
		check(t, "the skip reason", reason)
	}

	sts := newRawServer(t, func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusBadRequest)
		w.Write([]byte(`{"error":"invalid_grant","error_description":"echo of ` + secret + `"}`))
	})
	subject := filepath.Join(t.TempDir(), "subject")
	if err := os.WriteFile(subject, []byte("a-subject-token"), 0o600); err != nil {
		t.Fatal(err)
	}
	identity := &ExternalAccountIdentity{
		CredentialsJSON: []byte(`{"type":"external_account","audience":"//iam.googleapis.com/example","subject_token_type":"urn:ietf:params:oauth:token-type:jwt","token_url":"` + sts + `/v1/token","credential_source":{"file":"` + subject + `"},"service_account_impersonation_url":"https://iamcredentials.googleapis.com/v1/projects/-/serviceAccounts/robot@example.iam.gserviceaccount.com:generateAccessToken"}`),
		ServiceAccount:  "robot@example.iam.gserviceaccount.com", Audience: "agent-secrets-vm", HTTP: HTTPClient(),
	}
	if _, _, err := identity.Token(context.Background()); err == nil {
		t.Fatal("the identity minted through a refusing security token service")
	} else {
		check(t, "the refused exchange", err.Error())
		if !strings.Contains(err.Error(), "HTTP 400") {
			t.Errorf("the refused exchange = %q, want its status", err)
		}
	}
}
