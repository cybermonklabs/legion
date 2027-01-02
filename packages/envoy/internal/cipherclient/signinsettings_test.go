package cipherclient

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"github.com/sjawhar/envoy/cipheraddr"
	"github.com/sjawhar/envoy/roundtrip"
	"github.com/sjawhar/envoy/testexec"
)

func TestSignInFlowReadsTheClientSecretFileBounded(t *testing.T) {
	t.Parallel()
	reader, writer, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		_ = writer.Close()
		_ = reader.Close()
	})
	pipe := fmt.Sprintf("/proc/self/fd/%d", reader.Fd())
	if info, err := os.Stat(pipe); err != nil || info.Mode().Type() != os.ModeNamedPipe {
		t.Skip("opening a pipe by name uses /proc/self/fd")
	}
	dir := t.TempDir()
	large := filepath.Join(dir, "secret.large")
	if err := os.WriteFile(large, []byte(strings.Repeat("s", 64<<10+1)), 0o600); err != nil {
		t.Fatal(err)
	}
	plain := filepath.Join(dir, "secret")
	if err := os.WriteFile(plain, []byte("fixture-client-secret\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	for _, row := range []struct {
		name, path string
		want       error
	}{
		{"a pipe", pipe, errDispatchFileNotRegular},
		{"a file over 64 KiB", large, errDispatchFileTooLarge},
		{"a secret file", plain, nil},
	} {
		type result struct {
			flow *DeviceFlow
			err  error
		}
		done := make(chan result, 1)
		go func() {
			flow, err := SignInFlow(getenvOf(map[string]string{SignInClientIDVar: "example-person-client", SignInClientSecretFileVar: row.path}))
			done <- result{flow, err}
		}()
		select {
		case got := <-done:
			if !errors.Is(got.err, row.want) {
				t.Errorf("reading the client secret from %s returned error %t, want the bounded reader's answer", row.name, got.err != nil)
			}
			if row.want == nil && (got.flow == nil || got.flow.ClientSecret != "fixture-client-secret") {
				t.Errorf("reading the client secret from %s did not return the secret", row.name)
			}
		case <-time.After(5 * time.Second):
			t.Errorf("reading the client secret from %s did not return within 5s", row.name)
		}
	}
}

func TestSignInSettingsReportsCloseFailure(t *testing.T) {
	t.Parallel()
	path := filepath.Join(t.TempDir(), "config")
	if err := os.WriteFile(path, []byte("AGENT_SECRETS_SIGNIN_CLIENT_ID=example-person-client\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	owner := func(os.FileInfo) (int, bool) { return os.Getuid(), true }
	settings, err := readSettingsFile(path, settingsFileShown, owner, (*os.File).Close)
	if err != nil || settings[SignInClientIDVar] != "example-person-client" {
		t.Fatalf("the settings fixture must read successfully when close succeeds: %v", err)
	}

	settings, err = readSettingsFile(path, settingsFileShown, owner, func(file *os.File) error {
		if err := file.Close(); err != nil {
			return err
		}
		return &os.PathError{Op: "close", Path: path, Err: syscall.EIO}
	})
	if settings != nil || !errors.Is(err, syscall.EIO) {
		t.Fatal("a failed close must return its cause and discard the settings")
	}
	if strings.Contains(err.Error(), path) || !strings.Contains(err.Error(), settingsFileShown) {
		t.Fatal("the close failure must name the display path and withhold the underlying path")
	}
}

func TestSignInFlowIgnoresIssuerFragmentAndEmptyQuery(t *testing.T) {
	t.Parallel()
	secretFile := filepath.Join(t.TempDir(), "secret")
	if err := os.WriteFile(secretFile, []byte("fixture-client-secret\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	const want = "https://accounts.example/providers/one"
	for _, tc := range []struct{ name, suffix string }{
		{"fragment", "/#reference"},
		{"empty query", "/?"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			flow, err := SignInFlow(getenvOf(map[string]string{
				SignInClientIDVar: "example-person-client", SignInClientSecretFileVar: secretFile, SignInIssuerVar: want + tc.suffix,
			}))
			if err != nil {
				t.Fatalf("read the issuer setting: %v", err)
			}
			if flow == nil || flow.Issuer != want {
				t.Fatal("discovery must use the issuer's scheme, host and path")
			}
		})
	}
}

func TestSignInFlowRefusesIssuerCredentials(t *testing.T) {
	t.Parallel()
	secretFile := filepath.Join(t.TempDir(), "secret")
	if err := os.WriteFile(secretFile, []byte("fixture-client-secret\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	const credential = "fixture-url-credential"
	for _, tc := range []struct{ name, issuer string }{
		{"userinfo", "https://user:" + credential + "@accounts.example/provider"},
		{"userinfo after the host", "https://accounts.example/user:" + credential + "@accounts.example/provider"},
		{"query", "https://accounts.example/provider?credential=" + credential},
	} {
		t.Run(tc.name, func(t *testing.T) {
			flow, err := SignInFlow(getenvOf(map[string]string{
				SignInClientIDVar: "example-person-client", SignInClientSecretFileVar: secretFile, SignInIssuerVar: tc.issuer,
			}))
			if flow != nil || err == nil {
				t.Fatal("an issuer URL that could send embedded credentials must be refused")
			}
			if strings.Contains(err.Error(), credential) {
				t.Fatal("the issuer error disclosed the credential")
			}
		})
	}
}

const fileSettingWatchdog = 5 * time.Second

type fileSettingRow struct {
	setting, name string
	limit         int
	arrange       func(t *testing.T) fileSettingCase
}

type fileSettingCase struct {
	path     string
	call     func(ctx context.Context) error
	requests func() int64
}

func TestEveryFileASettingNamesIsReadBoundedWithoutWaiting(t *testing.T) {
	// Not parallel: rows set credentialsFileVar, certificateConfigVar, GCE_METADATA_HOST and GOOGLE_EXTERNAL_ACCOUNT_ALLOW_EXECUTABLES.
	if runtime.GOOS == "windows" {
		t.Skip("a named pipe at a path needs a Unix file system")
	}
	for _, row := range fileSettingRows() {
		for _, kind := range []string{"a regular file", "a named pipe", "a file one byte over the bound"} {
			t.Run(row.setting+" "+row.name+" as "+kind, func(t *testing.T) {
				c := row.arrange(t)
				valid, err := os.ReadFile(c.path)
				if err != nil || len(valid) > row.limit {
					t.Fatal("the row's fixture file is not there or is over its bound")
				}
				switch kind {
				case "a named pipe":
					if err := os.Remove(c.path); err != nil {
						t.Fatal(err)
					}
					if out, err := exec.Command("mkfifo", "-m", "600", c.path).CombinedOutput(); err != nil {
						t.Fatalf("make a named pipe: %v: %s", err, out)
					}
				case "a file one byte over the bound":
					if err := os.WriteFile(c.path, append(valid, strings.Repeat("\n", row.limit+1-len(valid))...), 0o600); err != nil {
						t.Fatal(err)
					}
				}
				ctx, cancel := context.WithTimeout(t.Context(), 2*fileSettingWatchdog)
				defer cancel()
				done := make(chan error, 1)
				began := time.Now()
				go func() { done <- c.call(ctx) }()
				select {
				case err = <-done:
				case <-time.After(fileSettingWatchdog):
					if writer, err := os.OpenFile(c.path, os.O_RDWR|syscall.O_NONBLOCK, 0); err == nil {
						_ = writer.Close()
					}
					select {
					case <-done:
					case <-time.After(fileSettingWatchdog):
					}
					t.Fatalf("watchdog: reading %s did not return within %s", kind, fileSettingWatchdog)
				}
				took := time.Since(began).Round(time.Millisecond)
				var made int64
				if c.requests != nil {
					made = c.requests()
				}
				if kind == "a regular file" {
					if c.requests != nil && made == 0 || c.requests == nil && err != nil {
						t.Fatalf("with the regular file the call returned %v after %d requests; the row reaches nothing past its file", err, made)
					}
					return
				}
				if err == nil || made != 0 {
					t.Errorf("reading %s returned error %t after %s and %d requests; want a refusal and no request", kind, err != nil, took, made)
				}
			})
		}
	}
}

func fileSettingRows() []fileSettingRow {
	const credentialBound, systemBound = 64 << 10, 1 << 20
	return []fileSettingRow{
		{credentialsFileVar, "the credentials file", credentialBound, func(t *testing.T) fileSettingCase {
			sts, asked := countingExchange(t)
			impersonation, _ := impersonationStandIn(t)
			iam, _ := accountIAM(t)
			externalAccountFile(t, sts, impersonation)
			metadata := startDetectMetadata(t)
			return fileSettingCase{path: os.Getenv(credentialsFileVar), call: func(ctx context.Context) error {
				source, _, err := DetectMachineIdentity(ctx, testAudience, os.Getenv)
				if err != nil {
					return err
				}
				external, ok := source.(*ExternalAccountIdentity)
				if !ok {
					return errors.New("the credentials file did not make the identity")
				}
				external.IAMCredentialsURL = iam
				_, _, err = external.Token(ctx)
				return err
			}, requests: func() int64 { return asked.Load() + metadata.requests.Load() }}
		}},
		{"credential_source.file", "the subject token file", credentialBound, func(t *testing.T) fileSettingCase {
			path := subjectTokenFile(t, "the.workload.credential")
			return federatedFileSetting(t, path, map[string]any{"file": path})
		}},
		{"credential_source.executable.output_file", "the executable's output file", credentialBound, func(t *testing.T) fileSettingCase {
			t.Setenv("GOOGLE_EXTERNAL_ACCOUNT_ALLOW_EXECUTABLES", "1")
			dir := t.TempDir()
			command := filepath.Join(dir, "subject-token")
			if err := testexec.WriteFile(command, []byte("#!/bin/sh\nexit 1\n"), 0o700); err != nil {
				t.Fatal(err)
			}
			path := filepath.Join(dir, "output.json")
			answer := fmt.Sprintf(`{"version":1,"success":true,"token_type":"urn:ietf:params:oauth:token-type:jwt","id_token":"executable-subject-token","expiration_time":%d}`, time.Now().Add(time.Hour).Unix())
			if err := os.WriteFile(path, []byte(answer), 0o600); err != nil {
				t.Fatal(err)
			}
			return federatedFileSetting(t, path, map[string]any{"executable": map[string]any{"command": command, "timeout_millis": 5000, "output_file": path}})
		}},
		{"credential_source.certificate.certificate_config_location", "the certificate configuration", credentialBound, func(t *testing.T) fileSettingCase {
			return certifiedFileSetting(t, func(_ *testing.T, files x509Files, _ string) (map[string]any, string) {
				return map[string]any{"certificate_config_location": files.config}, files.config
			})
		}},
		{certificateConfigVar, "the default certificate configuration", credentialBound, func(t *testing.T) fileSettingCase {
			return certifiedFileSetting(t, func(t *testing.T, files x509Files, _ string) (map[string]any, string) {
				t.Setenv(certificateConfigVar, files.config)
				return map[string]any{"use_default_certificate_config": true}, files.config
			})
		}},
		{"cert_configs.workload.cert_path", "the workload certificate", credentialBound, func(t *testing.T) fileSettingCase {
			return certifiedFileSetting(t, func(_ *testing.T, files x509Files, _ string) (map[string]any, string) {
				return map[string]any{"certificate_config_location": files.config}, files.cert
			})
		}},
		{"cert_configs.workload.key_path", "the workload private key", credentialBound, func(t *testing.T) fileSettingCase {
			return certifiedFileSetting(t, func(_ *testing.T, files x509Files, _ string) (map[string]any, string) {
				return map[string]any{"certificate_config_location": files.config}, files.key
			})
		}},
		{"credential_source.certificate.trust_chain_path", "the trust chain", credentialBound, func(t *testing.T) fileSettingCase {
			return certifiedFileSetting(t, func(t *testing.T, files x509Files, dir string) (map[string]any, string) {
				chain := filepath.Join(dir, "chain.pem")
				leaf, err := os.ReadFile(files.cert)
				if err != nil || os.WriteFile(chain, leaf, 0o600) != nil {
					t.Fatal("write the trust chain")
				}
				return map[string]any{"certificate_config_location": files.config, "trust_chain_path": chain}, chain
			})
		}},
		{MachineTokenFileVar, "the projected token", credentialBound, func(t *testing.T) fileSettingCase {
			broker, trades := cacheAuditBroker(t, nil)
			env := sessionPodEnv(t, broker)
			const origin = "https://example.test"
			credential, err := NewSessionCredential(SessionCredentialConfig{Origin: origin, Session: sessionTradeName, Getenv: getenvOf(env)})
			if err != nil {
				t.Fatal("construct the session credential")
			}
			var sent atomic.Int64
			transport := credential.Transport(roundtrip.Func(func(*http.Request) (*http.Response, error) {
				sent.Add(1)
				return &http.Response{StatusCode: http.StatusOK, Body: http.NoBody}, nil
			}))
			return fileSettingCase{path: env[MachineTokenFileVar], call: func(ctx context.Context) error {
				status, err := credentialCall(ctx, transport, origin+"/service")
				if err == nil && status != http.StatusOK {
					return fmt.Errorf("the origin answered HTTP %d", status)
				}
				return err
			}, requests: func() int64 { return int64(len(trades)) + sent.Load() }}
		}},
		{KeyDirVar, RoleKeyFile, credentialBound, func(t *testing.T) fileSettingCase {
			dir := t.TempDir()
			writeRoleKey(t, dir, testKey(t))
			return fileSettingCase{path: filepath.Join(dir, RoleKeyFile), call: func(context.Context) error {
				_, err := MachineKey(getenvOf(map[string]string{IdentityVar: IdentityKubernetes, KeyDirVar: dir}))
				return err
			}}
		}},
		{KeyDirVar, boxEnrollmentFile, credentialBound, func(t *testing.T) fileSettingCase {
			dir := t.TempDir()
			writeRoleKey(t, dir, testKey(t))
			path := filepath.Join(dir, boxEnrollmentFile)
			if err := os.WriteFile(path, []byte("fixture-enrollment\n"), 0o600); err != nil {
				t.Fatal(err)
			}
			return fileSettingCase{path: path, call: func(ctx context.Context) error {
				key, err := enrolledBoxKey(ctx, getenvOf(map[string]string{IdentityVar: IdentityMetadata, KeyDirVar: dir, EnrollWaitVar: "0s"}))
				if err == nil && key == nil {
					return errors.New("the enrolled key directory gave no key")
				}
				return err
			}}
		}},
		{TokenFileVar, "the token file", credentialBound, func(t *testing.T) fileSettingCase {
			env := tokenFileEnv(t)
			path := env[TokenFileVar]
			replaceTokenFile(t, path, "first-token", env[SessionVar], time.Now().Add(time.Hour))
			client := tokenFileClient(t, env, false, "")
			return fileSettingCase{path: path, call: func(ctx context.Context) error {
				_, err := client.Token(ctx)
				return err
			}}
		}},
		{DeviceLoginFileVar, "the device login", credentialBound, func(t *testing.T) fileSettingCase {
			var asked atomic.Int64
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				asked.Add(1)
				w.Header().Set("Content-Type", "application/json")
			}))
			t.Cleanup(server.Close)
			path := filepath.Join(t.TempDir(), "device-login.json")
			writeDeviceLoginSpendFile(t, path, testKey(t), deviceLoginCorpusFields{
				CredentialID: "fixture-login", RefreshToken: "fixture-refresh", ExpiresAt: time.Now().Add(time.Hour), Broker: server.URL + "/",
				AccessToken: "fixture-access", AccessExpiresAt: time.Now().Add(15 * time.Minute), AccessLifeSeconds: 180,
			})
			identity, err := NewDeviceLoginIdentity(path, cipheraddr.New(server.URL), server.Client())
			if err != nil {
				t.Fatal("prepare the device login")
			}
			return fileSettingCase{path: path, call: func(ctx context.Context) error {
				return identity.Spend(ctx, 0, func(token, tokenType string) error {
					return postDeviceLoginTestTrade(ctx, server.Client(), server.URL, token, tokenType, "")
				})
			}, requests: asked.Load}
		}},
		{SignInClientSecretFileVar, "the sign-in client's secret", credentialBound, func(t *testing.T) fileSettingCase {
			path := filepath.Join(t.TempDir(), "secret")
			if err := os.WriteFile(path, []byte("fixture-client-secret\n"), 0o600); err != nil {
				t.Fatal(err)
			}
			return fileSettingCase{path: path, call: func(context.Context) error {
				_, err := SignInFlow(getenvOf(map[string]string{SignInClientIDVar: "example-person-client", SignInClientSecretFileVar: path}))
				return err
			}}
		}},
		{SignInDirVar, "a sign-in record", credentialBound, func(t *testing.T) fileSettingCase {
			store := storeFor(t)
			record := signedIn(t, "person@example.com")
			if err := store.Write(record); err != nil {
				t.Fatal("write the sign-in record")
			}
			return fileSettingCase{path: store.Path(record.Person), call: func(context.Context) error {
				_, err := SignIns(getenvOf(map[string]string{SignInDirVar: store.Dir})).Choose("")
				return err
			}}
		}},
		{settingsFileShown, "the settings file", credentialBound, func(t *testing.T) fileSettingCase {
			home := t.TempDir()
			path := filepath.Join(home, ".config", "agent-secrets", "config")
			if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(path, []byte(SignInClientIDVar+"=example-person-client\n"), 0o600); err != nil {
				t.Fatal(err)
			}
			return fileSettingCase{path: path, call: func(context.Context) error {
				settings, err := ReadSettingsFile(getenvOf(map[string]string{"HOME": home}), func(os.FileInfo) (int, bool) { return os.Getuid(), true })
				if err == nil && settings[SignInClientIDVar] != "example-person-client" {
					return errors.New("the settings file did not give its setting")
				}
				return err
			}}
		}},
		{"DISPATCH_BROKER_TOKEN_FILE", "the Dispatch broker token", credentialBound, func(t *testing.T) fileSettingCase {
			return dispatchFileSetting(t, func(files TokenFiles) string { return files.TokenFile })
		}},
		{"DISPATCH_BROKER_DPOP_KEY_FILE", "the Dispatch broker token's key", credentialBound, func(t *testing.T) fileSettingCase {
			return dispatchFileSetting(t, func(files TokenFiles) string { return files.KeyFile })
		}},
		{"/etc/passwd", "the users", systemBound, func(t *testing.T) fileSettingCase {
			return systemRecordsSetting(t, "root:x:0:0:root:/root:/bin/sh\n", 7, 2, 3)
		}},
		{"/etc/group", "the groups", systemBound, func(t *testing.T) fileSettingCase {
			return systemRecordsSetting(t, "root:x:0:\n", 4, 2)
		}},
		{"/proc/self/uid_map", "the user namespace's uid map", systemBound, func(t *testing.T) fileSettingCase {
			return systemFileSetting(t, "0 0 4294967295\n")
		}},
		{"/proc/sys/kernel/overflowuid", "the overflow uid", systemBound, func(t *testing.T) fileSettingCase {
			return systemFileSetting(t, "65534\n")
		}},
	}
}

func countingExchange(t *testing.T) (string, *atomic.Int64) {
	t.Helper()
	var asked atomic.Int64
	return newRawServer(t, func(w http.ResponseWriter, _ *http.Request) {
		asked.Add(1)
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"access_token":"not-a-secret-federated-access-token","issued_token_type":"urn:ietf:params:oauth:token-type:access_token","token_type":"Bearer","expires_in":3600}`))
	}), &asked
}

func federatedFileSetting(t *testing.T, path string, source map[string]any) fileSettingCase {
	t.Helper()
	sts, asked := countingExchange(t)
	iam, _ := federationIAM(t)
	identity := &ExternalAccountIdentity{CredentialsJSON: externalAccountJSON(t, sts, source), ServiceAccount: "robot@example.iam.gserviceaccount.com",
		Audience: testAudience, HTTP: ownHTTPClient(t), IAMCredentialsURL: iam}
	return fileSettingCase{path: path, call: func(ctx context.Context) error {
		_, _, err := identity.Token(ctx)
		return err
	}, requests: asked.Load}
}

func certifiedFileSetting(t *testing.T, certificate func(t *testing.T, files x509Files, dir string) (map[string]any, string)) fileSettingCase {
	t.Helper()
	var connected atomic.Int64
	sts := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		http.Error(w, "no exchange here", http.StatusForbidden)
	}))
	sts.Config.ConnState = func(_ net.Conn, state http.ConnState) {
		if state == http.StateNew {
			connected.Add(1)
		}
	}
	sts.StartTLS()
	t.Cleanup(sts.Close)
	iam, _ := federationIAM(t)
	dir := t.TempDir()
	files := writeX509Credential(t, dir, sts.URL, "https://iamcredentials.invalid")
	source, path := certificate(t, files, dir)
	data, err := os.ReadFile(files.credential)
	if err != nil {
		t.Fatal(err)
	}
	var credential map[string]any
	if err := json.Unmarshal(data, &credential); err != nil {
		t.Fatal(err)
	}
	credential["credential_source"] = map[string]any{"certificate": source}
	if data, err = json.Marshal(credential); err != nil {
		t.Fatal(err)
	}
	identity := &ExternalAccountIdentity{CredentialsJSON: data, ServiceAccount: "robot@example.iam.gserviceaccount.com",
		Audience: testAudience, HTTP: ownHTTPClient(t), IAMCredentialsURL: iam}
	return fileSettingCase{path: path, call: func(ctx context.Context) error {
		_, _, err := identity.Token(ctx)
		return err
	}, requests: connected.Load}
}

func dispatchFileSetting(t *testing.T, pick func(TokenFiles) string) fileSettingCase {
	t.Helper()
	dir := t.TempDir()
	files := TokenFiles{TokenFile: filepath.Join(dir, "token.txt"), KeyFile: filepath.Join(dir, "key.pem"), URL: "http://dispatch.namespace.svc.cluster.local/api", ProofOrigin: "https://dispatch.example"}
	credentialFileWrite(t, files.TokenFile, []byte("example-one\n"))
	credentialFileWrite(t, files.KeyFile, credentialPEM(t, testKey(t)))
	var sent atomic.Int64
	transport, err := NewTokenFilesTransport(files, roundtrip.Func(func(*http.Request) (*http.Response, error) {
		sent.Add(1)
		return &http.Response{StatusCode: http.StatusOK, Body: http.NoBody}, nil
	}))
	if err != nil {
		t.Fatal("the transport refused valid settings")
	}
	return fileSettingCase{path: pick(files), call: func(ctx context.Context) error {
		_, err := credentialCall(ctx, transport, files.URL+"/issues")
		return err
	}, requests: sent.Load}
}

func systemRecordsSetting(t *testing.T, records string, fields int, numeric ...int) fileSettingCase {
	t.Helper()
	path := filepath.Join(t.TempDir(), "records")
	if err := os.WriteFile(path, []byte(records), 0o600); err != nil {
		t.Fatal(err)
	}
	return fileSettingCase{path: path, call: func(context.Context) error {
		if deviceLoginSystemRecords(path, fields, numeric...) == nil {
			return errors.New("the records were not read")
		}
		return nil
	}}
}

func systemFileSetting(t *testing.T, text string) fileSettingCase {
	t.Helper()
	path := filepath.Join(t.TempDir(), "system")
	if err := os.WriteFile(path, []byte(text), 0o600); err != nil {
		t.Fatal(err)
	}
	return fileSettingCase{path: path, call: func(context.Context) error {
		_, err := deviceLoginSystemFile(path)
		return err
	}}
}
