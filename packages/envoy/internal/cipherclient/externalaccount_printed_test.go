package cipherclient

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"log/slog"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"cloud.google.com/go/auth/credentials"

	"github.com/sjawhar/envoy/internal/oauthrefusal"
	"github.com/sjawhar/envoy/internal/redact"
	"github.com/sjawhar/envoy/testexec"
)

func TestAnExternalAccountIdentityPrintsItsAudienceAndAccountOnlyWhereTheyAreWhatTheyName(t *testing.T) {
	t.Parallel()
	const secret = "hunter2pw-externalaccount-3f81a0"
	refusing := func(t *testing.T) string {
		return newRawServer(t, func(w http.ResponseWriter, _ *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusForbidden)
			_, _ = w.Write([]byte(`{"error":"access_denied"}`))
		})
	}
	trading := func(t *testing.T) string {
		return newRawServer(t, func(w http.ResponseWriter, _ *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"` + accessField + `":"federated","issued_token_type":"urn:ietf:params:oauth:token-type:access_token","token_type":"Bearer","expires_in":3600}`))
		})
	}
	identity := func(t *testing.T, sts, audience, account string) *ExternalAccountIdentity {
		t.Helper()
		dir := t.TempDir()
		subject := filepath.Join(dir, "subject")
		if err := os.WriteFile(subject, []byte("the.workload.credential"), 0o600); err != nil {
			t.Fatal(err)
		}
		data, err := json.Marshal(map[string]any{
			"type":               "external_account",
			"audience":           "//iam.googleapis.com/projects/1/locations/global/workloadIdentityPools/p/providers/v",
			"subject_token_type": "urn:ietf:params:oauth:token-type:jwt",
			"token_url":          sts + "/v1/token",
			"credential_source":  map[string]any{"file": subject},
		})
		if err != nil {
			t.Fatal(err)
		}
		return &ExternalAccountIdentity{CredentialsJSON: data, ServiceAccount: account, Audience: audience, HTTP: ownHTTPClient(t), IAMCredentialsURL: refusing(t)}
	}
	const robot = "fleet-robot@example-project.iam.gserviceaccount.com"
	for _, row := range []struct {
		name, audience, account string
		other                   [2]string
		want, withheld          []string
	}{
		{"an audience with a user and a password", "https://tokuser9f3:" + secret + "@aud.example", robot,
			[2]string{"https://otheruser:other-" + secret + "@other-aud.example", robot}, []string{robot}, []string{"aud.example"}},
		{"an account that is no service account's", "https://aud.example", secret,
			[2]string{"https://aud.example", "another-" + secret}, []string{"https://aud.example", credentialsFileVar}, nil},
		{"control: a plain audience and a service account's email", "https://aud.example", robot,
			[2]string{}, []string{"https://aud.example", robot}, nil},
	} {
		t.Run(row.name, func(t *testing.T) {
			refused := identity(t, refusing(t), row.audience, row.account)
			_, _, stsErr := refused.Token(context.Background())
			minted := identity(t, trading(t), row.audience, row.account)
			_, _, iamErr := minted.Token(context.Background())
			if stsErr == nil || iamErr == nil {
				t.Fatalf("Token = %v, %v; want the refusals of the security token service and of IAM Credentials", stsErr, iamErr)
			}
			for what, text := range map[string]string{"Describe": refused.Describe(), "the security token service's refusal": stsErr.Error(), "IAM Credentials' refusal": iamErr.Error()} {
				for _, leaked := range append([]string{secret, "tokuser9f3"}, row.withheld...) {
					if strings.Contains(text, leaked) {
						t.Errorf("%s %q holds %q", what, text, leaked)
					}
				}
			}
			for _, want := range row.want {
				if !strings.Contains(refused.Describe(), want) {
					t.Errorf("Describe %q does not say %q", refused.Describe(), want)
				}
			}
			if row.other != [2]string{} {
				if other := identity(t, refusing(t), row.other[0], row.other[1]).Describe(); other != refused.Describe() {
					t.Errorf("Describe = %q, and %q for another value it withholds; want the two the same", refused.Describe(), other)
				}
			} else if withheld := identity(t, refusing(t), "https://tokuser9f3:"+secret+"@aud.example", secret).Describe(); withheld == refused.Describe() {
				t.Errorf("Describe %q is the text it prints in place of withheld values, so the control prints nothing of its own", withheld)
			}
			if account := row.want[len(row.want)-1]; !strings.Contains(stsErr.Error()+iamErr.Error(), account) {
				t.Errorf("the refusals %q and %q do not name the account as %q", stsErr, iamErr, account)
			}
		})
	}
}

func TestAnExternalAccountMintsFailureSaysWhatFailed(t *testing.T) {
	t.Parallel()
	const secret = "hunter2pw-externalmint-62c0"
	sts := newRawServer(t, func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusBadRequest)
		_, _ = w.Write([]byte(`{"error":"invalid_grant","error_description":"echo: ` + secret + `"}`))
	})
	x509Missing := func(t *testing.T, missing func(x509Files) string, chain string) map[string]any {
		t.Helper()
		dir := filepath.Join(t.TempDir(), secret)
		if err := os.Mkdir(dir, 0o700); err != nil {
			t.Fatal(err)
		}
		files := writeX509Credential(t, dir, sts, "https://iamcredentials.invalid")
		if missing != nil {
			if err := os.Remove(missing(files)); err != nil {
				t.Fatal(err)
			}
		}
		certificate := map[string]any{"certificate_config_location": files.config}
		if chain != "" {
			certificate["trust_chain_path"] = filepath.Join(dir, chain)
		}
		return map[string]any{"certificate": certificate}
	}
	x509Configured := func(t *testing.T, config string) map[string]any {
		t.Helper()
		source := x509Missing(t, nil, "")
		path := source["certificate"].(map[string]any)["certificate_config_location"].(string)
		if err := os.WriteFile(path, []byte(config), 0o600); err != nil {
			t.Fatal(err)
		}
		return source
	}
	x509Edited := func(t *testing.T, edit func(t *testing.T, f x509Files) (chain string)) map[string]any {
		t.Helper()
		dir := filepath.Join(t.TempDir(), secret)
		if err := os.Mkdir(dir, 0o700); err != nil {
			t.Fatal(err)
		}
		files := writeX509Credential(t, dir, sts, "https://iamcredentials.invalid")
		certificate := map[string]any{"certificate_config_location": files.config}
		if chain := edit(t, files); chain != "" {
			certificate["trust_chain_path"] = chain
		}
		return map[string]any{"certificate": certificate}
	}
	write := func(t *testing.T, path, content string) {
		t.Helper()
		if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	chainOf := func(t *testing.T, f x509Files, content func(cert string) string) string {
		t.Helper()
		cert, err := os.ReadFile(f.cert)
		if err != nil {
			t.Fatal(err)
		}
		path := filepath.Join(filepath.Dir(f.cert), "chain.pem")
		write(t, path, content(string(cert)))
		return path
	}
	said := map[string]string{}
	for _, row := range []struct {
		name   string
		source func(t *testing.T) map[string]any
		want   []string
	}{
		{"a subject token file that is not there", func(t *testing.T) map[string]any {
			return map[string]any{"file": filepath.Join(t.TempDir(), secret)}
		}, []string{"credential_source", "open: no such file or directory"}},
		{"a subject token file that is a directory", func(t *testing.T) map[string]any {
			dir := filepath.Join(t.TempDir(), secret)
			if err := os.Mkdir(dir, 0o700); err != nil {
				t.Fatal(err)
			}
			return map[string]any{"file": dir}
		}, []string{"credential_source", "read: is a directory"}},
		{"a credential_source of no kind", func(t *testing.T) map[string]any {
			return map[string]any{}
		}, []string{"external_account", credentialsFileVar}},
		{"a subject token url that refuses", func(t *testing.T) map[string]any {
			source := newRawServer(t, func(w http.ResponseWriter, _ *http.Request) {
				w.Header().Set("Content-Type", "application/json")
				w.WriteHeader(http.StatusForbidden)
				_, _ = w.Write([]byte(`{"error":"access_denied","error_description":"echo: ` + secret + `"}`))
			})
			return map[string]any{"url": source + "/token"}
		}, []string{"credential_source", "HTTP 403 access_denied"}},
		{"a certificate configuration that is not there", func(t *testing.T) map[string]any {
			return x509Missing(t, func(f x509Files) string { return f.config }, "")
		}, []string{"credential_source", "open: no such file or directory"}},
		{"a certificate configuration that is not JSON", func(t *testing.T) map[string]any {
			return x509Configured(t, "not json "+secret)
		}, []string{"credential_source", "JSON"}},
		{"a certificate configuration that names no private key", func(t *testing.T) map[string]any {
			return x509Configured(t, `{"cert_configs":{"workload":{"cert_path":"/`+secret+`"}}}`)
		}, []string{"credential_source"}},
		{"a trust chain that is not there", func(t *testing.T) map[string]any {
			return x509Missing(t, nil, "chain.pem")
		}, []string{"credential_source", "open: no such file or directory"}},
		{"a certificate that is not there", func(t *testing.T) map[string]any {
			return x509Missing(t, func(f x509Files) string { return f.cert }, "")
		}, []string{"open: no such file or directory"}},
		{"a private key that is not there", func(t *testing.T) map[string]any {
			return x509Missing(t, func(f x509Files) string { return f.key }, "")
		}, []string{"open: no such file or directory"}},
		{"a certificate that does not parse", func(t *testing.T) map[string]any {
			return x509Edited(t, func(t *testing.T, f x509Files) string { write(t, f.cert, "not a certificate "+secret); return "" })
		}, []string{"PEM"}},
		{"a private key that does not parse", func(t *testing.T) map[string]any {
			return x509Edited(t, func(t *testing.T, f x509Files) string { write(t, f.key, "not a key "+secret); return "" })
		}, []string{"PEM"}},
		{"a trust chain that does not parse", func(t *testing.T) map[string]any {
			return x509Edited(t, func(t *testing.T, f x509Files) string {
				return chainOf(t, f, func(string) string { return "-----BEGIN CERTIFICATE-----\n" + secret + "\n-----END CERTIFICATE-----\n" })
			})
		}, []string{"credential_source", "PEM"}},
		{"a trust chain that holds the certificate below its top", func(t *testing.T) map[string]any {
			return x509Edited(t, func(t *testing.T, f x509Files) string {
				return chainOf(t, f, func(cert string) string { return cert + cert })
			})
		}, []string{"credential_source"}},
		{"control: a trust chain whose top is the certificate", func(t *testing.T) map[string]any {
			return x509Edited(t, func(t *testing.T, f x509Files) string {
				return chainOf(t, f, func(cert string) string { return cert })
			})
		}, []string{"HTTP 400 invalid_grant"}},
		{"control: the token service refuses the exchange", func(t *testing.T) map[string]any {
			return map[string]any{"file": subjectTokenFile(t, "the.workload.credential")}
		}, []string{"HTTP 400 invalid_grant"}},
		{"control: the token service refuses an X.509 certificate's exchange", func(t *testing.T) map[string]any {
			return x509Missing(t, nil, "")
		}, []string{"HTTP 400 invalid_grant"}},
	} {
		t.Run(row.name, func(t *testing.T) {
			identity := &ExternalAccountIdentity{CredentialsJSON: externalAccountJSON(t, sts, row.source(t)), ServiceAccount: "deploy-bot@example-project.iam.gserviceaccount.com",
				Audience: "https://aud.example", HTTP: ownHTTPClient(t)}
			_, _, err := identity.Token(context.Background())
			if err == nil {
				t.Fatal("the exchange minted a token")
			}
			if strings.Contains(err.Error(), secret) || strings.Contains(err.Error(), "error_description") {
				t.Errorf("the error %q holds the path or the answer's body", err)
			}
			for _, want := range row.want {
				if !strings.Contains(err.Error(), want) {
					t.Errorf("the error %q does not say %q", err, want)
				}
			}
			if strings.HasPrefix(row.name, "control:") {
				return
			}
			if other, ok := said[err.Error()]; ok {
				t.Errorf("the error %q is the one %q gave, so it does not say which of the two failed", err, other)
			}
			said[err.Error()] = row.name
		})
	}
}

//nolint:paralleltest // t.Setenv through externalAccountFile
func TestARefusalAtIAMCredentialsImpersonationNamesIt(t *testing.T) {
	const secret = "hunter2pw-impersonation-4be7"
	sts, _ := federatedExchange(t)
	impersonation := newRawServer(t, func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusForbidden)
		_, _ = w.Write([]byte(`{"error":{"code":403,"message":"echo: ` + secret + `","status":"PERMISSION_DENIED"}}`))
	})
	iam, _ := accountIAM(t)
	externalAccountFile(t, sts, "https://iamcredentials.googleapis.com")
	source, _, err := externalAccountFor(testAudience)
	if err != nil {
		t.Fatal(err)
	}
	identity := source.(*ExternalAccountIdentity)
	identity.IAMCredentialsURL = iam
	identity.HTTP = iamCredentialsAt(t, impersonation)
	_, _, err = identity.Token(context.Background())
	if err == nil || strings.Contains(err.Error(), secret) || strings.ContainsAny(err.Error(), "\r\n") {
		t.Fatalf("Token: %v; want a one-line refusal without the answer's message", err)
	}
	for _, want := range []string{"robot@example.iam.gserviceaccount.com", "external_account", credentialsFileVar, "IAM", redact.Answered(http.StatusForbidden, []byte(`{"error":{"status":"PERMISSION_DENIED"}}`))} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("Token: %q, which does not name %q", err, want)
		}
	}
}

func TestOnlyTheLibrarysOwnQuoteIsReadAsAnAnswer(t *testing.T) {
	t.Parallel()
	const mtls = "https://sts.mtls.googleapis.com/v1/token"
	google, named := "Google's token service", "the credential's token service"
	prefixes := map[string]string{}
	for _, row := range []struct {
		name, tokenURL, text, service string
		status                        int
		code                          string
	}{
		{"the library's quote of a refusal", mtls, `credentials: status code 403: {"error":"access_denied","error_description":"echo"}`, google, 403, "access_denied"},
		{"the library's quote of a body of many lines", mtls, "credentials: status code 400: {\n  \"error\": \"invalid_target\",\n  \"error_description\": \"echo\"\n}\n", google, 400, "invalid_target"},
		{"a credential that names no token_url", "", `credentials: status code 403: {"error":"access_denied"}`, google, 403, "access_denied"},
		{"control: a token_url of another service", "https://sts.example/v1/token", `credentials: status code 403: {"error":"access_denied"}`, named, 403, "access_denied"},
		{"another wording", mtls, `credentials: HTTP 403: {"error":"access_denied"}`, "", 0, ""},
		{"an error that quotes the library's words further in", mtls, `a certificate parse error containing credentials: status code 403: {"error":"access_denied"}`, "", 0, ""},
	} {
		t.Run(row.name, func(t *testing.T) {
			var fields credentialFields
			fields.TokenURL = row.tokenURL
			fields.Source = &credentialSource{Certificate: &certificateSource{}}
			got := externalAccountFailure(fields, &oauthrefusal.Recorder{}, errors.New(row.text))
			if row.service == "" {
				if got != redact.ClassRequestFailed {
					t.Fatalf("externalAccountFailure(%q) = %q; want %q, the class of a failure that is no answer", row.text, got, redact.ClassRequestFailed)
				}
				return
			}
			answer := ": " + redact.Answered(row.status, []byte(`{"error":"`+row.code+`"}`))
			prefix, ok := strings.CutSuffix(got, answer)
			if !ok || prefix == "" || strings.ContainsAny(got, "\r\n") || strings.Contains(got, "echo") {
				t.Fatalf("externalAccountFailure(%q) = %q; want one line naming the service, then %q", row.text, got, answer)
			}
			if seen, ok := prefixes[row.service]; ok && seen != prefix {
				t.Errorf("externalAccountFailure(%q) names %s as %q, and as %q before", row.text, row.service, prefix, seen)
			}
			prefixes[row.service] = prefix
			if prefixes[google] != "" && prefixes[google] == prefixes[named] {
				t.Errorf("externalAccountFailure names Google's token service and the credential's own token service alike, %q", prefix)
			}
		})
	}
}

func externalAccountJSON(t *testing.T, sts string, source map[string]any) []byte {
	t.Helper()
	data, err := json.Marshal(map[string]any{
		"type":               "external_account",
		"audience":           "//iam.googleapis.com/projects/1/locations/global/workloadIdentityPools/p/providers/v",
		"subject_token_type": "urn:ietf:params:oauth:token-type:jwt",
		"token_url":          sts + "/v1/token",
		"credential_source":  source,
	})
	if err != nil {
		t.Fatal(err)
	}
	return data
}

func subjectTokenFile(t *testing.T, token string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "subject")
	if err := os.WriteFile(path, []byte(token), 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}

func TestAnEnterpriseCertificateProxyConfigurationRunsNothing(t *testing.T) {
	t.Parallel()
	said := map[string]string{}
	for _, row := range []struct{ name, workload, refusal string }{
		{"an enterprise certificate proxy's configuration", ``, "no workload"},
		{"a workload, then a null workload", `"workload":{"cert_path":%q,"key_path":%q},"workload":null,`, "a repeated key"},
		{"a workload, then a null Workload", `"workload":{"cert_path":%q,"key_path":%q},"Workload":null,`, "a repeated key"},
	} {
		t.Run(row.name, func(t *testing.T) {
			dir := t.TempDir()
			ran := filepath.Join(dir, "ran")
			signer := filepath.Join(dir, "signer")
			if err := testexec.WriteFile(signer, []byte("#!/bin/sh\ntouch '"+ran+"'\n"), 0o700); err != nil {
				t.Fatal(err)
			}
			files := writeX509Credential(t, dir, "http://127.0.0.1:9", "https://iamcredentials.invalid")
			workload := row.workload
			if workload != "" {
				workload = fmt.Sprintf(workload, files.cert, files.key)
			}
			config := `{"cert_configs":{` + workload + `"pkcs11":{"module":"/nowhere","slot":1,"label":"key"}},"libs":{"ecp":"` + signer + `"}}`
			if err := os.WriteFile(files.config, []byte(config), 0o600); err != nil {
				t.Fatal(err)
			}
			data, err := os.ReadFile(files.credential)
			if err != nil {
				t.Fatal(err)
			}
			_, _ = credentials.NewCredentialsFromJSON(credentials.ExternalAccount, data,
				&credentials.DetectOptions{Scopes: []string{poolScope}, Logger: slog.New(slog.DiscardHandler)})
			if err := os.Remove(ran); err != nil {
				t.Fatalf("control: Google's library did not start the signer the configuration names: %v", err)
			}

			identity := &ExternalAccountIdentity{CredentialsJSON: data, ServiceAccount: "robot@example.iam.gserviceaccount.com",
				Audience: testAudience, HTTP: HTTPClient()}
			_, _, err = identity.Token(context.Background())
			if err == nil || !strings.Contains(err.Error(), "credential_source") || strings.ContainsAny(err.Error(), "\r\n") {
				t.Fatalf("Token: %v; want a one-line refusal of the certificate configuration its credential_source names", err)
			}
			if before, ok := said[row.refusal]; ok && before != err.Error() {
				t.Errorf("Token: %q, and %q for the same %s under another case", err, before, row.refusal)
			}
			said[row.refusal] = err.Error()
			if repeated, none := said["a repeated key"], said["no workload"]; repeated != "" && repeated == none {
				t.Errorf("Token: %q, for a repeated key and for no workload alike", err)
			}
			if _, err := os.Stat(ran); !errors.Is(err, fs.ErrNotExist) {
				t.Fatalf("the enterprise certificate proxy's signer ran (stat: %v)", err)
			}
		})
	}
}

func captureStderr(t *testing.T, fn func()) string {
	t.Helper()
	captured, err := os.CreateTemp(t.TempDir(), "stderr")
	if err != nil {
		t.Fatal(err)
	}
	stderr := os.Stderr
	os.Stderr = captured
	func() {
		defer func() { os.Stderr = stderr }()
		fn()
	}()
	captured.Close()
	printed, err := os.ReadFile(captured.Name())
	if err != nil {
		t.Fatal(err)
	}
	return string(printed)
}

func TestAnExternalAccountMintPrintsNothingWhenGoogleLibrariesLog(t *testing.T) {
	// Not parallel: t.Setenv of GOOGLE_SDK_GO_LOGGING_LEVEL, and captureStderr swaps os.Stderr
	const subjectToken = "subject-token-externallog-5d1e"
	const federated = "federated-token-externallog-a07c"
	const account = "account-token-externallog-91b2"
	t.Setenv("GOOGLE_SDK_GO_LOGGING_LEVEL", "debug")
	sts := newRawServer(t, func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"` + accessField + `":"` + federated + `","issued_token_type":"urn:ietf:params:oauth:token-type:access_token","token_type":"Bearer","expires_in":3600}`))
	})
	impersonation := newRawServer(t, func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"accessToken":"` + account + `","expireTime":"` + time.Now().Add(time.Hour).UTC().Format(time.RFC3339) + `"}`))
	})
	iam := newRawServer(t, func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"token":"robot-identity-token"}`))
	})
	var credential map[string]any
	if err := json.Unmarshal(externalAccountJSON(t, sts, map[string]any{"file": subjectTokenFile(t, subjectToken)}), &credential); err != nil {
		t.Fatal(err)
	}
	credential["service_account_impersonation_url"] = impersonation + "/v1/projects/-/serviceAccounts/robot@example.iam.gserviceaccount.com:generateAccessToken"
	data, err := json.Marshal(credential)
	if err != nil {
		t.Fatal(err)
	}

	control := captureStderr(t, func() {
		creds, err := credentials.NewCredentialsFromJSON(credentials.ExternalAccount, data,
			&credentials.DetectOptions{Scopes: []string{poolScope}, Client: HTTPClient()})
		if err != nil {
			t.Fatal(err)
		}
		if _, err := creds.Token(context.Background()); err != nil {
			t.Fatal(err)
		}
	})
	for _, logged := range []string{subjectToken, federated, account} {
		if !strings.Contains(control, logged) {
			t.Fatalf("control: the library's own mint at debug printed no %q, so this probe cannot see its log:\n%s", logged, control)
		}
	}

	identity := &ExternalAccountIdentity{CredentialsJSON: data, ServiceAccount: "robot@example.iam.gserviceaccount.com",
		Audience: "https://aud.example", HTTP: HTTPClient(), IAMCredentialsURL: iam}
	var token string
	var mintErr error
	out := captureStderr(t, func() { token, _, mintErr = identity.Token(context.Background()) })
	if mintErr != nil || token != "robot-identity-token" {
		t.Fatalf("Token = %q, %v; want the identity token", token, mintErr)
	}
	for _, leaked := range []string{subjectToken, federated, account} {
		if strings.Contains(out, leaked) {
			t.Errorf("the mint printed %q to stderr:\n%s", leaked, out)
		}
	}
}
