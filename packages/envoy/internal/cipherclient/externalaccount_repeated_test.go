package cipherclient

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"io/fs"
	"log/slog"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"

	"cloud.google.com/go/auth/credentials"

	"github.com/sjawhar/envoy/internal/cipher/oauthwire"
	"github.com/sjawhar/envoy/internal/cipherclient/repeatprobe"
	"github.com/sjawhar/envoy/roundtrip"
	"github.com/sjawhar/envoy/testexec"
)

func TestACredentialThatRepeatsAKeyIsRefused(t *testing.T) {
	t.Parallel()
	const credentialRepeats, configRepeats = "the credentials file repeats a key", "the certificate configuration repeats a key"
	configRefusal := configRepeatRefusal(t, false)
	for _, row := range []struct {
		name string
		edit func(t *testing.T, credential string, f x509Files) string
		want string
	}{
		{"control: no key repeated", func(_ *testing.T, credential string, _ x509Files) string {
			return credential
		}, ""},
		{"a top-level key repeated exactly", func(_ *testing.T, credential string, _ x509Files) string {
			return strings.Replace(credential, `{`, `{"token_url":"https://sts.invalid/v1/token",`, 1)
		}, credentialRepeats},
		{"a top-level key repeated in another case", func(_ *testing.T, credential string, _ x509Files) string {
			return strings.Replace(credential, `{`, `{"TYPE":"external_account",`, 1)
		}, credentialRepeats},
		{"a top-level key repeated in a Unicode case fold", func(_ *testing.T, credential string, _ x509Files) string {
			return strings.Replace(credential, `{`, `{"credential_ſource":null,`, 1)
		}, credentialRepeats},
		{"a key of the credential_source repeated in another case", func(_ *testing.T, credential string, f x509Files) string {
			return strings.Replace(credential, `"certificate":{`, `"certificate":{"Certificate_Config_Location":"`+f.config+`",`, 1)
		}, credentialRepeats},
		{"a key of the certificate configuration repeated in another case", func(t *testing.T, credential string, f x509Files) string {
			rewrite(t, f.config, `{"cert_configs":{"workload":{"cert_path":"`+f.cert+`","key_path":"`+f.key+`"},"WORKLOAD":{"cert_path":"`+f.cert+`","key_path":"`+f.key+`"}}}`)
			return credential
		}, configRepeats},
		{"a key of the certificate configuration's workload repeated exactly", func(t *testing.T, credential string, f x509Files) string {
			rewrite(t, f.config, `{"cert_configs":{"workload":{"cert_path":"`+f.cert+`","cert_path":"`+f.cert+`","key_path":"`+f.key+`"}}}`)
			return credential
		}, configRepeats},
	} {
		t.Run(row.name, func(t *testing.T) {
			sts, _ := federatedExchange(t)
			impersonation, _ := impersonationStandIn(t)
			iam, _ := federationIAM(t)
			files := writeX509Credential(t, t.TempDir(), sts, impersonation)
			data, err := os.ReadFile(files.credential)
			if err != nil {
				t.Fatal(err)
			}
			identity := &ExternalAccountIdentity{CredentialsJSON: []byte(row.edit(t, string(data), files)),
				ServiceAccount: "robot@example.iam.gserviceaccount.com", Audience: testAudience, HTTP: ownHTTPClient(t), IAMCredentialsURL: iam}
			token, _, err := identity.Token(context.Background())
			switch {
			case row.want == "" && (err != nil || token != "robot-identity-token"):
				t.Fatalf("control: Token = %q, %v; want the identity token", token, err)
			case row.want == credentialRepeats && !errors.Is(err, errCredentialRepeatsKey):
				t.Fatalf("Token = %q, %v; want the refusal of a credentials file that repeats a key", token, err)
			case row.want == configRepeats && (err == nil || errors.Is(err, errCredentialRepeatsKey) || !strings.HasSuffix(err.Error(), configRefusal)):
				t.Fatalf("Token = %q, %v; want it to end with %q, the refusal of a certificate configuration that repeats a key", token, err, configRefusal)
			case row.want != "" && strings.Contains(err.Error(), files.config):
				t.Fatalf("Token: %v names the configuration's path", err)
			}
		})
	}
}

func TestACredentialSourceThatNamesBothConfigurationsIsRefused(t *testing.T) {
	t.Parallel()
	files := writeX509Credential(t, t.TempDir(), "http://127.0.0.1:9", "https://iamcredentials.invalid")
	original, err := os.ReadFile(files.credential)
	if err != nil {
		t.Fatal(err)
	}
	data := strings.Replace(string(original), `"certificate":{`, `"certificate":{"use_default_certificate_config":true,`, 1)
	if data == string(original) {
		t.Fatalf("the credential %s names no certificate to add the default configuration to", original)
	}
	identity := &ExternalAccountIdentity{CredentialsJSON: []byte(data), ServiceAccount: "robot@example.iam.gserviceaccount.com", Audience: testAudience, HTTP: HTTPClient()}
	_, _, err = identity.Token(context.Background())
	control := &ExternalAccountIdentity{CredentialsJSON: original, ServiceAccount: "robot@example.iam.gserviceaccount.com", Audience: testAudience, HTTP: HTTPClient()}
	_, _, controlErr := control.Token(context.Background())
	if controlErr == nil || strings.Contains(controlErr.Error(), "credential_source") {
		t.Fatalf("control: Token of the credential without use_default_certificate_config: %v; want a refusal that does not name its credential_source", controlErr)
	}
	if err == nil || !strings.Contains(err.Error(), "credential_source") || strings.ContainsAny(err.Error(), "\r\n") {
		t.Fatalf("Token: %v; want a one-line refusal naming its credential_source", err)
	}
}

func configRepeatRefusal(t *testing.T, byDefault bool) string {
	t.Helper()
	clause := func(config func(f x509Files) string) string {
		t.Helper()
		files := writeX509Credential(t, t.TempDir(), "http://127.0.0.1:9", "https://iamcredentials.invalid")
		rewrite(t, files.config, config(files))
		data, err := os.ReadFile(files.credential)
		if err != nil {
			t.Fatal(err)
		}
		if byDefault {
			t.Setenv(certificateConfigVar, files.config)
			var credential map[string]any
			if err := json.Unmarshal(data, &credential); err != nil {
				t.Fatal(err)
			}
			certificate := credential["credential_source"].(map[string]any)["certificate"].(map[string]any)
			delete(certificate, "certificate_config_location")
			certificate["use_default_certificate_config"] = true
			if data, err = json.Marshal(credential); err != nil {
				t.Fatal(err)
			}
		}
		identity := &ExternalAccountIdentity{CredentialsJSON: data, ServiceAccount: "robot@example.iam.gserviceaccount.com", Audience: testAudience, HTTP: HTTPClient()}
		_, _, err = identity.Token(context.Background())
		if err == nil || errors.Is(err, errCredentialRepeatsKey) {
			t.Fatalf("Token of a certificate configuration fixture: %v; want the configuration refused", err)
		}
		return err.Error()[strings.LastIndex(err.Error(), ": ")+2:]
	}
	repeated := clause(func(f x509Files) string {
		return `{"cert_configs":{"workload":{"cert_path":"` + f.cert + `","cert_path":"` + f.cert + `","key_path":"` + f.key + `"}}}`
	})
	empty := clause(func(x509Files) string { return `{"cert_configs":{}}` })
	names := "credential_source"
	if byDefault {
		names = certificateConfigVar
	}
	if !strings.Contains(repeated, names) || repeated == empty {
		t.Fatalf("the refusal of a configuration that repeats a key ends %q, and of one with no workload %q; want each to name %s, and the two to differ", repeated, empty, names)
	}
	return repeated
}

//nolint:paralleltest // t.Setenv through externalAccountFile and startDetectMetadata
func TestAMachineCredentialsFileThatRepeatsAKeyIsAnError(t *testing.T) {
	externalAccountFile(t, "http://127.0.0.1:9", "https://iamcredentials.invalid")
	path := os.Getenv(credentialsFileVar)
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	rewrite(t, path, strings.Replace(string(data), `{`, `{"Type":"external_account",`, 1))
	metadata := startDetectMetadata(t)
<<<<<<< HEAD
	source, _, err := DetectMachineIdentity(context.Background(), testAudience, os.Getenv)
	if err == nil || source != nil || !strings.Contains(err.Error(), credentialsFileVar+" names repeats a key") || strings.Contains(err.Error(), path) {
=======
	source, _, err := DetectMachineIdentity(context.Background(), testAudience)
	if source != nil || !errors.Is(err, errCredentialRepeatsKey) || !strings.Contains(err.Error(), credentialsFileVar) || strings.Contains(err.Error(), path) {
>>>>>>> b79892a6e63e4e59d184ec3ba02194f9eebe43dd
		t.Fatalf("DetectMachineIdentity = %#v, %v; want an error that the file repeats a key, naming %s and not its path", source, err, credentialsFileVar)
	}
	if n := metadata.requests.Load(); n != 0 {
		t.Fatalf("the metadata server saw %d requests; a broken credentials file stops before it", n)
	}
}

func TestARepeatedKeyIsFoundWhereTheLibraryDecodesOnePlace(t *testing.T) {
	t.Parallel()
	file, config := credentialFieldsType, certificateConfigType
	for _, row := range []struct {
		name    string
		schema  reflect.Type
		data    string
		repeats bool
	}{
		{"a field repeated exactly", file, `{"type":"a","type":"b"}`, true},
		{"a field repeated in another case", file, `{"type":"x","TYPE":"y"}`, true},
		{"a field repeated with ſ for s", file, `{"credential_source":{},"credential_ſource":{}}`, true},
		{"a field repeated through an escape", file, `{"type":"a","\u0074ype":"b"}`, true},
		{"a field repeated after a null", file, `{"credential_source":{"file":"a"},"credential_source":null}`, true},
		{"a field of the certificate repeated in another case", file, `{"credential_source":{"certificate":{"trust_chain_path":"a","TRUST_CHAIN_PATH":"b"}}}`, true},
		{"a header repeated exactly", file, `{"credential_source":{"headers":{"X-Example":"a","X-Example":"b"}}}`, true},
		{"a field of the configuration repeated with the Kelvin sign for k", config, `{"cert_configs":{"workload":{"key_path":"a","\u212aey_path":"b"}}}`, true},
		{"a field of the configuration repeated in another case", config, `{"cert_configs":{},"Cert_Configs":{}}`, true},
		{"control: headers whose names differ in case", file, `{"credential_source":{"headers":{"X-Example":"e","x-example":"e"}}}`, false},
		{"control: a key that names no field, in another case", file, `{"extension":1,"EXTENSION":2}`, false},
		{"control: keys repeated under a key that names no field", file, `{"extension":{"type":1,"type":2}}`, false},
		{"control: keys repeated under libs, of which this client reads nothing", config, `{"libs":{"ecp":"a","ecp":"b"}}`, false},
		{"control: one field at two depths", file, `{"type":"a","credential_source":{"format":{"type":"b"}}}`, false},
		{"control: an object where the library decodes a string, which it refuses", file, `{"type":{"a":1,"a":2}}`, false},
		{"control: a number outside float64's range", file, `{"type":"external_account","unknown_extension":1e400}`, false},
		{"control: no object", file, `[1,"a",null]`, false},
	} {
		t.Run(row.name, func(t *testing.T) {
			repeats, err := repeatsKey([]byte(row.data), row.schema)
			if err != nil || repeats != row.repeats {
				t.Fatalf("repeatsKey(%s) = %t, %v; want %t", row.data, repeats, err, row.repeats)
			}
		})
	}
	for _, data := range []string{``, `{`, `{"a":1`, `{"a" 1}`, `{} {}`, `{}x`, `{"a":1,}`, `{"a":[1}`} {
		if _, err := repeatsKey([]byte(data), file); err == nil {
			t.Errorf("repeatsKey(%q) answered no error; want one, as for data that is not one JSON value", data)
		}
	}
	var syntax *json.SyntaxError
	if _, err := repeatsKey([]byte(`{} {}`), file); err == nil || errors.As(err, &syntax) || errors.Is(err, io.ErrUnexpectedEOF) {
		t.Errorf("repeatsKey of two values: %v; want its own error for data that holds a second value, not the decoder's syntax error", err)
	}
	if repeats, err := repeatsKey([]byte(`{"type":"a","type":"b"`), file); !repeats || err != nil {
		t.Errorf("repeatsKey of a truncated object that repeats a key = %t, %v; want true and no error", repeats, err)
	}
}

func TestAGcloudFileWithHeadersThatDifferInCaseMints(t *testing.T) {
	// Not parallel: t.Setenv of credentialsFileVar
	path, err := filepath.Abs(filepath.Join("testdata", "gcloud-credential-case-distinct-headers.json"))
	if err != nil {
		t.Fatal(err)
	}
	var mu sync.Mutex
	var sent []string
	subject := newRawServer(t, func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		sent = r.Header.Values("X-Example")
		mu.Unlock()
		_, _ = w.Write([]byte("the.url.subject"))
	})
	sts, exchange := federatedExchange(t)
	impersonation, impersonated := impersonationStandIn(t)
	iam, _ := accountIAM(t)
	t.Setenv(credentialsFileVar, path)
	source, reason, err := externalAccountFor(testAudience, os.Getenv)
	if err != nil || source == nil {
		t.Fatalf("externalAccountFor = %v, %q, %v; want the file's identity", source, reason, err)
	}
	identity := source.(*ExternalAccountIdentity)
	identity.IAMCredentialsURL = iam
	identity.HTTP = routedClient(t, map[string]string{"tokens.example.invalid": subject, "sts.googleapis.com": sts, "iamcredentials.googleapis.com": impersonation})
	token, tokenType, err := identity.Token(context.Background())
	if err != nil || token != "robot-identity-token" || tokenType != oauthwire.SubjectTokenTypeGoogle {
		t.Fatalf("Token = %q, %q, %v; want the identity token", token, tokenType, err)
	}
	mu.Lock()
	defer mu.Unlock()
	if !slices.Equal(sent, []string{"example", "example"}) {
		t.Errorf("the subject token source was sent X-Example %q; want both headers the file names", sent)
	}
	if got := exchange().Get("subject_token"); got != "the.url.subject" {
		t.Errorf("the security token service was sent the subject token %q", got)
	}
	if n := impersonated.Load(); n != 1 {
		t.Errorf("the impersonation URL saw %d requests; want the one that mints the account's access token", n)
	}
}

func TestAnOutOfRangeNumberHidesNothingFromTheCheck(t *testing.T) {
	t.Parallel()
	const extension = `"unknown_extension":1e400,`
	t.Run("a credential that mints", func(t *testing.T) {
		for _, where := range []string{"credentials file", "certificate configuration"} {
			sts, _ := federatedExchange(t)
			iam, _ := federationIAM(t)
			files := writeX509Credential(t, t.TempDir(), sts, "https://iamcredentials.invalid")
			data, err := os.ReadFile(files.credential)
			if err != nil {
				t.Fatal(err)
			}
			if where == "credentials file" {
				data = []byte(strings.Replace(string(data), `{`, `{`+extension, 1))
			} else {
				config, err := os.ReadFile(files.config)
				if err != nil {
					t.Fatal(err)
				}
				rewrite(t, files.config, strings.Replace(string(config), `{`, `{`+extension, 1))
			}
			identity := &ExternalAccountIdentity{CredentialsJSON: data, ServiceAccount: "robot@example.iam.gserviceaccount.com",
				Audience: testAudience, HTTP: ownHTTPClient(t), IAMCredentialsURL: iam}
			if token, _, err := identity.Token(context.Background()); err != nil || token != "robot-identity-token" {
				t.Errorf("%s with %s: Token = %q, %v; want the identity token", where, extension, token, err)
			}
		}
	})
	t.Run("a proxy's configuration", func(t *testing.T) {
		dir := t.TempDir()
		files := writeX509Credential(t, dir, "http://127.0.0.1:9", "https://iamcredentials.invalid")
		ecp, ran := proxyConfiguration(t, dir)
		data, err := os.ReadFile(files.credential)
		if err != nil {
			t.Fatal(err)
		}
		credential := strings.Replace(strings.Replace(string(data), `{`, `{"x":1e400,`, 1), strconv.Quote(files.config), strconv.Quote(ecp), 1)
		_, _ = credentials.NewCredentialsFromJSON(credentials.ExternalAccount, stripped([]byte(credential)),
			&credentials.DetectOptions{Scopes: []string{poolScope}, Logger: slog.New(slog.DiscardHandler)})
		if err := os.Remove(ran); err != nil {
			t.Fatalf("control: Google's library did not start the signer: %v", err)
		}
		identity := &ExternalAccountIdentity{CredentialsJSON: []byte(credential), ServiceAccount: "robot@example.iam.gserviceaccount.com",
			Audience: testAudience, HTTP: HTTPClient()}
		_, _, err = identity.Token(context.Background())
		inRange := &ExternalAccountIdentity{CredentialsJSON: []byte(strings.Replace(credential, `"x":1e400,`, "", 1)), ServiceAccount: "robot@example.iam.gserviceaccount.com",
			Audience: testAudience, HTTP: HTTPClient()}
		_, _, want := inRange.Token(context.Background())
		if want == nil || !strings.Contains(want.Error(), "credential_source") {
			t.Fatalf("control: Token without the out-of-range number: %v; want the proxy's configuration refused", want)
		}
		if err == nil || err.Error() != want.Error() {
			t.Fatalf("Token: %v; want %q, the refusal of the same credential without the out-of-range number", err, want)
		}
		if _, err := os.Stat(ran); !errors.Is(err, fs.ErrNotExist) {
			t.Fatalf("the enterprise certificate proxy's signer ran (stat: %v)", err)
		}
	})
}

func routedClient(t *testing.T, routes map[string]string) *http.Client {
	t.Helper()
	to := map[string]*url.URL{}
	for host, base := range routes {
		u, err := url.Parse(base)
		if err != nil {
			t.Fatal(err)
		}
		to[host] = u
	}
	return &http.Client{Transport: roundtrip.Func(func(r *http.Request) (*http.Response, error) {
		if standIn, ok := to[r.URL.Host]; ok {
			r = r.Clone(r.Context())
			r.URL.Scheme, r.URL.Host, r.Host = standIn.Scheme, standIn.Host, standIn.Host
		}
		return http.DefaultTransport.RoundTrip(r)
	})}
}

func TestACredentialSourceReadsAsGooglesLibraryReadsIt(t *testing.T) {
	t.Parallel()
	fields, err := readCredentialFields([]byte(`{"credential_source":{"certificate":{"certificate_config_location":"/workload.json"}},` +
		`"credential_source":null,"credential_source":{"certificate":{"use_default_certificate_config":true}}}`))
	if err != nil {
		t.Fatal(err)
	}
	if certificate := fields.certificate(); certificate == nil || certificate.Config != "" || !certificate.UseDefault {
		t.Fatalf("the certificate source read %+v; want the default configuration and no location, as the library reads it", certificate)
	}
	var config certificateConfig
	if err := json.Unmarshal([]byte(`{"cert_configs":{"workload":{"cert_path":"/c","key_path":"/k"},"workload":null}}`), &config); err != nil {
		t.Fatal(err)
	}
	if config.CertConfigs.Workload != nil {
		t.Fatalf("the workload read %+v; want none, as the library reads it", config.CertConfigs.Workload)
	}
}

func TestNoCredentialThatRepeatsAKeyStartsASigner(t *testing.T) {
	// Not parallel: t.Setenv of certificateConfigVar
	surface, err := repeatprobe.New(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	refusals := []string{configRepeatRefusal(t, false), configRepeatRefusal(t, true)}
	t.Setenv(certificateConfigVar, surface.Proxy)
	inputs, err := surface.Inputs("http://127.0.0.1:9/v1/token",
		"https://iamcredentials.invalid/v1/projects/-/serviceAccounts/robot@example.iam.gserviceaccount.com:generateAccessToken")
	if err != nil {
		t.Fatal(err)
	}
	ran := func() bool {
		_, err := os.Stat(surface.Ran)
		_ = os.Remove(surface.Ran)
		return err == nil
	}
	reached := 0
	for _, input := range inputs {
		library := false
		for _, data := range [][]byte{input.Credential, stripped(input.Credential)} {
			_, _ = credentials.NewCredentialsFromJSON(credentials.ExternalAccount, data,
				&credentials.DetectOptions{Scopes: []string{poolScope}, Logger: slog.New(slog.DiscardHandler)})
			library = ran() || library
		}
		if library {
			reached++
		}
		identity := &ExternalAccountIdentity{CredentialsJSON: input.Credential, ServiceAccount: "robot@example.iam.gserviceaccount.com",
			Audience: testAudience, HTTP: HTTPClient()}
		_, _, err := identity.Token(context.Background())
		if ran() {
			t.Errorf("SIGNER RAN: %s", input.Name)
		}
		if !errors.Is(err, errCredentialRepeatsKey) && (err == nil || !strings.HasSuffix(err.Error(), refusals[0]) && !strings.HasSuffix(err.Error(), refusals[1])) {
			t.Errorf("NOT REFUSED: %s: %v", input.Name, err)
		}
	}
	if reached == 0 {
		t.Fatalf("control: Google's library started the signer for none of %d inputs, so this probe cannot see one run", len(inputs))
	}
	t.Logf("%d inputs; Google's library alone started the signer for %d of them", len(inputs), reached)
}

func stripped(data []byte) []byte {
	out, err := withoutImpersonation(data)
	if err != nil {
		return data
	}
	return out
}

func proxyConfiguration(t *testing.T, dir string) (config, ran string) {
	t.Helper()
	ran = filepath.Join(dir, "ran")
	signer := filepath.Join(dir, "signer")
	if err := testexec.WriteFile(signer, []byte("#!/bin/sh\ntouch '"+ran+"'\n"), 0o700); err != nil {
		t.Fatal(err)
	}
	config = filepath.Join(dir, "proxy_config.json")
	rewrite(t, config, `{"cert_configs":{"pkcs11":{"module":"/nowhere","slot":1,"label":"key"}},"libs":{"ecp":"`+signer+`"}}`)
	return config, ran
}

func rewrite(t *testing.T, path, content string) {
	t.Helper()
	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
}
