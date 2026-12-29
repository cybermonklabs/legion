package main

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"syscall"
	"testing"

	secretmanager "cloud.google.com/go/secretmanager/apiv1"
	"cloud.google.com/go/secretmanager/apiv1/secretmanagerpb"
	"github.com/cybermonklabs/legion/packages/envoy/testexec"
	"golang.org/x/oauth2"
	"golang.org/x/oauth2/google"
	"google.golang.org/api/option"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/credentials"

	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/secretstore/gcp"
	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/secretstore/gcp/gcptest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/shellword"
)

type roundTripFunc func(*http.Request) (*http.Response, error)

func (f roundTripFunc) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func useGoogleAPIsStandIn(t *testing.T, answer func(*http.Request) (*http.Response, error)) *atomic.Int32 {
	t.Helper()
	base := http.DefaultTransport
	calls := &atomic.Int32{}
	http.DefaultTransport = roundTripFunc(func(r *http.Request) (*http.Response, error) {
		if r.URL.Host != "www.googleapis.com" {
			return base.RoundTrip(r)
		}
		calls.Add(1)
		return answer(r)
	})
	t.Cleanup(func() { http.DefaultTransport = base })
	return calls
}

func googleAnswer(r *http.Request, status int, body string) *http.Response {
	return &http.Response{
		StatusCode: status, Status: fmt.Sprintf("%d %s", status, http.StatusText(status)),
		Header: http.Header{"Content-Type": {"application/json"}}, Body: io.NopCloser(strings.NewReader(body)),
		Request: r,
	}
}

func TestGCPUserinfoPrintsItsStatusAndCodeNeverItsBody(t *testing.T) {
	// Not parallel: it sets environment variables of the whole process (t.Setenv); it signals the test process or changes its signal handling (main.runSecretOn, (*testStores).env, main.runChild, main.watchSignalsWhileChildRuns' signal.Notify); it replaces a value of the whole process (main.useGoogleAPIsStandIn, which sets http.DefaultTransport); it sets a package variable the package's other tests read (main.refuseValueReads, which sets secretStdin).
	const secret = "hunter2pw-userinfo-4b7e19"
	real := gcp.Options{}.WithDefaults().Userinfo
	for _, row := range []struct {
		name   string
		signIn func(t *testing.T, o *gcp.Options)
		answer func(*http.Request) (*http.Response, error)
		want   []string
	}{
		{"a refusal whose body echoes the token", func(t *testing.T, o *gcp.Options) {
			t.Setenv("CLOUDSDK_AUTH_ACCESS_TOKEN", "lent-ada-token")
		}, func(r *http.Request) (*http.Response, error) {
			return googleAnswer(r, http.StatusUnauthorized, `{"error":{"code":401,"message":"Request had invalid authentication credentials: `+secret+`","status":"UNAUTHENTICATED"}}`), nil
		}, []string{"https://www.googleapis.com/oauth2/v2/userinfo", "the server answered HTTP 401 UNAUTHENTICATED"}},
		{"a token refresh the token endpoint refuses", func(t *testing.T, o *gcp.Options) {
			tokens := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				w.Header().Set("Content-Type", "application/json")
				w.WriteHeader(http.StatusBadRequest)
				_, _ = w.Write([]byte(`{"error":"invalid_grant","error_description":"echo of ` + secret + `"}`))
			}))
			t.Cleanup(tokens.Close)
			o.MetadataToken = func(ctx context.Context) (*google.Credentials, error) {
				config := &oauth2.Config{ClientID: "client", Endpoint: oauth2.Endpoint{TokenURL: tokens.URL}}
				refresh := "refresh-" + secret
				return &google.Credentials{TokenSource: config.TokenSource(ctx, &oauth2.Token{RefreshToken: refresh})}, nil
			}
		}, func(r *http.Request) (*http.Response, error) {
			return googleAnswer(r, http.StatusOK, `{"email":"ada@example.com"}`), nil
		}, []string{"https://www.googleapis.com/oauth2/v2/userinfo", "the server answered HTTP 400 invalid_grant"}},
		{"a transport failure whose words name a secret", func(t *testing.T, o *gcp.Options) {
			t.Setenv("CLOUDSDK_AUTH_ACCESS_TOKEN", "lent-ada-token")
		}, func(*http.Request) (*http.Response, error) {
			return nil, fmt.Errorf("proxyconnect tcp: dial proxy-%s.example:3128: %w", secret, syscall.ECONNREFUSED)
		}, []string{"https://www.googleapis.com/oauth2/v2/userinfo", "connection refused"}},
	} {
		t.Run(row.name, func(t *testing.T) {
			fake := gcptest.NewFakeSecretManager()
			stores := newTestStores(t)
			gcptest.UseFake(t, &stores.gcp, fake)
			gcptest.UseNoADC(t, &stores.gcp)
			gcptest.UseNoGcloud(t, &stores.gcp)
			stores.gcp.Userinfo = real
			row.signIn(t, &stores.gcp)
			useGoogleAPIsStandIn(t, row.answer)
			broker := startSecretBrokerWith(t, gcpTestSettings(), gcpServedBy(fake, gcpTestSettings()))
			refuseValueReads(t)

			_, stderr, code := runSecretOn(t, stores, "create", "NEW_TEST", "--owner", "me", "--tier", "agent")
			if code != exitUsageError {
				t.Fatalf("exit %d, stderr %q; want %d", code, stderr, exitUsageError)
			}
			wantNamedNotPrinted(t, "stderr", stderr, append(row.want, "--owner <email>"), secret)
			requireNothingWritten(t, fake, broker)
		})
	}
	t.Run("control: a userinfo answer that names a person", func(t *testing.T) {
		fake := gcptest.NewFakeSecretManager()
		stores := newTestStores(t)
		gcptest.UseFake(t, &stores.gcp, fake)
		gcptest.UseNoADC(t, &stores.gcp)
		gcptest.UseNoGcloud(t, &stores.gcp)
		stores.gcp.Userinfo = real
		t.Setenv("CLOUDSDK_AUTH_ACCESS_TOKEN", "lent-ada-token")
		calls := useGoogleAPIsStandIn(t, func(r *http.Request) (*http.Response, error) {
			if r.URL.Path != "/oauth2/v2/userinfo" || r.Header.Get("Authorization") != "Bearer lent-ada-token" {
				return googleAnswer(r, http.StatusNotFound, `{}`), nil
			}
			return googleAnswer(r, http.StatusOK, `{"email":"Ada@Example.com"}`), nil
		})
		startSecretBrokerWith(t, gcpTestSettings(), gcpServedBy(fake, gcpTestSettings()))
		useStdin(t, "shh")

		if _, stderr, code := runSecretOn(t, stores, "create", "NEW_TEST", "--owner", "me", "--tier", "agent"); code != 0 {
			t.Fatalf("exit %d, stderr %q; want 0", code, stderr)
		}
		if owner := fakeOwnerOf(fake, "new-test"); owner != "ada@example.com" {
			t.Fatalf("NEW_TEST's owner = %q, want ada@example.com", owner)
		}
		if n := calls.Load(); n != 1 {
			t.Fatalf("the userinfo stand-in took %d requests, want 1", n)
		}
	})
}

func TestGCPCredentialsFilePrintsItsVariableNeverItsPathOrContent(t *testing.T) {
	// Not parallel: it sets environment variables of the whole process (t.Setenv); it signals the test process or changes its signal handling (main.runSecretOn, (*testStores).env, main.runChild, main.watchSignalsWhileChildRuns' signal.Notify); it sets a package variable the package's other tests read (main.runSecretOn, (*testStores).env, main.runChild, which sets runningChildren).
	const secret = "hunter2pw-credfile-91c3d7"
	writeIn := func(t *testing.T, data string) string {
		t.Helper()
		path := filepath.Join(t.TempDir(), secret, "credentials.json")
		if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(data), 0o600); err != nil {
			t.Fatal(err)
		}
		return path
	}
	for _, row := range []struct {
		name string
		use  func(t *testing.T, dir string)
		want []string
	}{
		{"the variable holds the credential itself", func(t *testing.T, _ string) {
			t.Setenv("GOOGLE_APPLICATION_CREDENTIALS", secret)
		}, []string{"GOOGLE_APPLICATION_CREDENTIALS", "open: no such file or directory"}},
		{"the file is a credential of a type of its own", func(t *testing.T, _ string) {
			t.Setenv("GOOGLE_APPLICATION_CREDENTIALS", writeIn(t, `{"type":"`+secret+`"}`))
		}, []string{"GOOGLE_APPLICATION_CREDENTIALS", "holds no Google Cloud credential this command can load"}},
		{"the file is not JSON", func(t *testing.T, _ string) {
			t.Setenv("GOOGLE_APPLICATION_CREDENTIALS", writeIn(t, secret))
		}, []string{"GOOGLE_APPLICATION_CREDENTIALS", "holds no Google Cloud credential this command can load"}},
		{"the well-known file is a credential of a type of its own", func(t *testing.T, dir string) {
			if err := os.WriteFile(filepath.Join(dir, "application_default_credentials.json"), []byte(`{"type":"`+secret+`"}`), 0o600); err != nil {
				t.Fatal(err)
			}
		}, []string{"the well-known credentials file", "holds no Google Cloud credential this command can load"}},
	} {
		t.Run(row.name, func(t *testing.T) {
			fake := gcptest.NewFakeSecretManager()
			stores := newTestStores(t)
			gcptest.UseCredentialsFileLoading(&stores.gcp)
			gcptest.UseFake(t, &stores.gcp, fake)
			gcptest.HoldScratchTest(fake)
			gcptest.StartMetadataServer(t, "machine@example.iam.gserviceaccount.com")
			dir := gcptest.UseGcloudConfigurations(t, &stores.gcp, "box", gcptest.VMConfigurations)
			row.use(t, dir)
			startSecretBrokerWith(t, gcpTestSettings(), gcpServedBy(fake, gcpTestSettings()))

			_, stderr, code := runSecretOn(t, stores, "show", "SCRATCH_TEST")
			if code != 1 {
				t.Fatalf("exit %d, stderr %q; want 1", code, stderr)
			}
			wantNamedNotPrinted(t, "stderr", stderr, row.want, secret, "unknown credential type", "invalid character")
			if _, calls := fake.CalledUnder(); calls != 0 {
				t.Errorf("Secret Manager saw %d calls, want none", calls)
			}
		})
	}
	t.Run("control: a file that holds a key", func(t *testing.T) {
		const gac = "gac@example.iam.gserviceaccount.com"
		fake := gcptest.NewFakeSecretManager()
		stores := newTestStores(t)
		gcptest.UseCredentialsFileLoading(&stores.gcp)
		gcptest.UseFake(t, &stores.gcp, fake)
		gcptest.HoldScratchTest(fake)
		gcptest.StartMetadataServer(t, "machine@example.iam.gserviceaccount.com")
		gcptest.UseGcloudConfigurations(t, &stores.gcp, "box", gcptest.VMConfigurations)
		path := filepath.Join(t.TempDir(), secret, "credentials.json")
		gcptest.WriteServiceAccountFile(t, path, gac, gcptest.StartGoogleTokenServer(t))
		t.Setenv("GOOGLE_APPLICATION_CREDENTIALS", path)
		startSecretBrokerWith(t, gcpTestSettings(), gcpServedBy(fake, gcpTestSettings()))

		_, stderr, code := runSecretOn(t, stores, "show", "SCRATCH_TEST")
		if code != 0 {
			t.Fatalf("exit %d, stderr %q; want 0", code, stderr)
		}
		if got, calls := fake.CalledUnder(); got != "Bearer not-a-secret-for-"+gac || calls == 0 {
			t.Fatalf("Secret Manager calls ran under %q (%d calls), want only the key's", got, calls)
		}
		wantNamedNotPrinted(t, "stderr", stderr, []string{"using the credentials file GOOGLE_APPLICATION_CREDENTIALS names: " + gac + "\n"}, secret)
	})
}

// TestGCPPrintedCommandsCarryTheCredentialsFileItSignedInWith: a create signed in with the file
// GOOGLE_APPLICATION_CREDENTIALS names prints the commands that settle what it left with that
// file's absolute path, shell-quoted, before agent-secrets (GOOGLE_APPLICATION_CREDENTIALS=) and
// before gcloud (CLOUDSDK_AUTH_CREDENTIAL_FILE_OVERRIDE=), so a pasted command signs in with the
// same file in any shell and from any directory, though the variable named it relative to this
// one. The file was read and signed in with, so its path is no credential a person pasted. No
// command carries the access token the file's key was given. Where no variable chose the source
// (the metadata server) the commands carry no prefix, and under a gcloud login they carry the
// login (the controls).
//
//nolint:paralleltest // it sets environment variables of the whole process (t.Setenv); it changes the whole process's working directory (t.Chdir); it signals the test process or changes its signal handling (main.runSecretOn, (*testStores).env, main.runChild, main.watchSignalsWhileChildRuns' signal.Notify); it sets a package variable the package's other tests read (main.useStdin, which sets secretStdin).
func TestGCPPrintedCommandsCarryTheCredentialsFileItSignedInWith(t *testing.T) {
	const secret = "hunter2pw-cmdtoken-27d0ae"
	for _, mode := range []struct {
		name   string
		signIn func(t *testing.T, o *gcp.Options) (agent, gcloud string)
		absent []string
	}{
		{"a key file named by a relative path", func(t *testing.T, o *gcp.Options) (string, string) {
			gcptest.UseGcloudConfigurations(t, o, "box", gcptest.VMConfigurations)
			tokens := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				w.Header().Set("Content-Type", "application/json")
				_, _ = w.Write([]byte(`{"access_token":"` + secret + `","expires_in":3600,"token_type":"Bearer"}`))
			}))
			t.Cleanup(tokens.Close)
			dir := filepath.Join(t.TempDir(), "the key's dir")
			gcptest.WriteServiceAccountFile(t, filepath.Join(dir, "credentials.json"), "gac@example.iam.gserviceaccount.com", tokens.URL)
			t.Chdir(dir)
			t.Setenv("GOOGLE_APPLICATION_CREDENTIALS", "credentials.json")
			quoted := shellword.Word(filepath.Join(dir, "credentials.json"))
			return "GOOGLE_APPLICATION_CREDENTIALS=" + quoted + " ", "CLOUDSDK_AUTH_CREDENTIAL_FILE_OVERRIDE=" + quoted + " "
		}, []string{secret, "$GOOGLE_APPLICATION_CREDENTIALS"}},
		{"control: the metadata server, no variable set", func(t *testing.T, o *gcp.Options) (string, string) {
			gcptest.UseIdentity(t, o, "", "robot@example.iam.gserviceaccount.com")
			gcptest.UseNoGcloud(t, o)
			return "", ""
		}, []string{"GOOGLE_APPLICATION_CREDENTIALS=", "CLOUDSDK_AUTH_CREDENTIAL_FILE_OVERRIDE="}},
		{"control: a named gcloud login", func(t *testing.T, o *gcp.Options) (string, string) {
			gcptest.UseNoADC(t, o)
			gcptest.UseGcloud(t, o, "ada@example.com", "grace@example.com")
			t.Setenv("CLOUDSDK_CORE_ACCOUNT", "grace@example.com")
			return "CLOUDSDK_CORE_ACCOUNT=grace@example.com ", "CLOUDSDK_CORE_ACCOUNT=grace@example.com "
		}, []string{"GOOGLE_APPLICATION_CREDENTIALS=", "CLOUDSDK_AUTH_CREDENTIAL_FILE_OVERRIDE="}},
	} {
		for _, scenario := range []struct {
			name  string
			setUp func(fake *gcptest.FakeSecretManager)
			want  func(agent, gcloud string) []string
		}{
			{"another writer's version kept", func(fake *gcptest.FakeSecretManager) {
				fake.BeforeCall = func(method string) {
					if method == "ListSecretVersions" {
						if _, err := fake.AddSecretVersion(context.Background(), &secretmanagerpb.AddSecretVersionRequest{Parent: newTestID, Payload: &secretmanagerpb.SecretPayload{Data: []byte("theirs")}}); err != nil {
							panic(err)
						}
					}
				}
			}, func(agent, _ string) []string {
				return []string{"`" + agent + "agent-secrets secret show NEW_TEST`", "`" + agent + "agent-secrets secret set NEW_TEST`"}
			}},
			{"the empty secret's delete refused", func(fake *gcptest.FakeSecretManager) {
				fake.RefuseMethods = map[string]codes.Code{"DeleteSecret": codes.PermissionDenied}
			}, func(_, gcloud string) []string { return []string{"`" + gcloud + clearEmptySecret + "`"} }},
		} {
			t.Run(mode.name+", "+scenario.name, func(t *testing.T) {
				fake := gcptest.NewFakeSecretManager()
				scenario.setUp(fake)
				stores := newTestStores(t)
				gcptest.UseCredentialsFileLoading(&stores.gcp)
				gcptest.UseFake(t, &stores.gcp, fake)
				agent, gcloud := mode.signIn(t, &stores.gcp)
				startSecretBrokerWith(t, gcpTestSettings(), gcpServedBy(fake, gcpTestSettings()))
				useStdin(t, "")

				_, stderr, code := runSecretOn(t, stores, "create", "NEW_TEST", "--owner", "ada@example.com", "--tier", "agent")
				if code != 1 {
					t.Fatalf("exit %d, stderr %q; want 1", code, stderr)
				}
				wantNamedNotPrinted(t, "stderr", stderr, scenario.want(agent, gcloud), mode.absent...)
			})
		}
	}
}

func useProductionShapedDial(t *testing.T, o *gcp.Options, fake *gcptest.FakeSecretManager) {
	t.Helper()
	server := grpc.NewServer(grpc.UnaryInterceptor(fake.Intercept))
	secretmanagerpb.RegisterSecretManagerServiceServer(server, fake)
	listener := httptest.NewUnstartedServer(server)
	listener.EnableHTTP2 = true
	listener.StartTLS()
	t.Cleanup(listener.Close)
	roots := x509.NewCertPool()
	roots.AddCert(listener.Certificate())
	o.ClientDial = func(ctx context.Context, creds *google.Credentials, interceptor grpc.UnaryClientInterceptor) (*secretmanager.Client, error) {
		return secretmanager.NewClient(ctx, option.WithCredentials(creds), option.WithLogger(slog.New(slog.DiscardHandler)),
			option.WithEndpoint(listener.Listener.Addr().String()),
			option.WithGRPCDialOption(grpc.WithTransportCredentials(credentials.NewTLS(&tls.Config{RootCAs: roots}))),
			option.WithGRPCDialOption(grpc.WithChainUnaryInterceptor(interceptor)))
	}
}

func TestGCPStoreCallUnderARefusedTokenRefreshPrintsItsClass(t *testing.T) {
	// Not parallel: it sets environment variables of the whole process (t.Setenv); it signals the test process or changes its signal handling (main.runSecretOn, (*testStores).env, main.runChild, main.watchSignalsWhileChildRuns' signal.Notify); it sets a package variable the package's other tests read (main.runSecretOn, (*testStores).env, main.runChild, which sets runningChildren).
	const secret = "hunter2pw-refresh-5d82c1"
	refusing := func(t *testing.T) string {
		t.Helper()
		tokens := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusBadRequest)
			_, _ = w.Write([]byte(`{"error":"invalid_grant","error_description":"echo of ` + secret + `"}`))
		}))
		t.Cleanup(tokens.Close)
		return tokens.URL
	}
	for _, row := range []struct {
		name       string
		wellKnown  bool
		production bool
	}{
		{"a key file GOOGLE_APPLICATION_CREDENTIALS names", false, false},
		{"a key file GOOGLE_APPLICATION_CREDENTIALS names, the real dial", false, true},
		{"the well-known credentials file", true, false},
	} {
		t.Run(row.name, func(t *testing.T) {
			fake := gcptest.NewFakeSecretManager()
			stores := newTestStores(t)
			gcptest.UseCredentialsFileLoading(&stores.gcp)
			gcptest.UseFake(t, &stores.gcp, fake)
			if row.production {
				useProductionShapedDial(t, &stores.gcp, fake)
			}
			gcptest.HoldScratchTest(fake)
			dir := gcptest.UseGcloudConfigurations(t, &stores.gcp, "box", gcptest.VMConfigurations)
			path := filepath.Join(t.TempDir(), "credentials.json")
			if row.wellKnown {
				path = filepath.Join(dir, "application_default_credentials.json")
			}
			gcptest.WriteServiceAccountFile(t, path, "gac@example.iam.gserviceaccount.com", refusing(t))
			if !row.wellKnown {
				t.Setenv("GOOGLE_APPLICATION_CREDENTIALS", path)
			}
			startSecretBrokerWith(t, gcpTestSettings(), gcpServedBy(fake, gcpTestSettings()))

			_, stderr, code := runSecretOn(t, stores, "show", "SCRATCH_TEST")
			if code != 1 {
				t.Fatalf("exit %d, stderr %q; want 1", code, stderr)
			}
			wantNamedNotPrinted(t, "stderr", stderr, []string{"Secret Manager GetSecret answered Unauthenticated: fetch an access token with the credentials file: the server answered HTTP 400"}, []string{secret, "Response:", "error_description"}...)
		})
	}
	t.Run("control: a token endpoint that answers, the real dial", func(t *testing.T) {
		fake := gcptest.NewFakeSecretManager()
		stores := newTestStores(t)
		gcptest.UseCredentialsFileLoading(&stores.gcp)
		gcptest.UseFake(t, &stores.gcp, fake)
		useProductionShapedDial(t, &stores.gcp, fake)
		gcptest.HoldScratchTest(fake)
		gcptest.UseGcloudConfigurations(t, &stores.gcp, "box", gcptest.VMConfigurations)
		path := filepath.Join(t.TempDir(), "credentials.json")
		gcptest.WriteServiceAccountFile(t, path, "gac@example.iam.gserviceaccount.com", gcptest.StartGoogleTokenServer(t))
		t.Setenv("GOOGLE_APPLICATION_CREDENTIALS", path)
		startSecretBrokerWith(t, gcpTestSettings(), gcpServedBy(fake, gcpTestSettings()))

		if _, stderr, code := runSecretOn(t, stores, "show", "SCRATCH_TEST"); code != 0 {
			t.Fatalf("exit %d, stderr %q; want 0", code, stderr)
		}
		if got, calls := fake.CalledUnder(); got != "Bearer not-a-secret-for-gac@example.iam.gserviceaccount.com" || calls == 0 {
			t.Fatalf("Secret Manager calls ran under %q (%d calls), want the key's token", got, calls)
		}
	})
}

func TestARefusedGcloudSelectorIsNotPrinted(t *testing.T) {
	// Not parallel: it sets environment variables of the whole process (t.Setenv); it signals the test process or changes its signal handling (main.runSecretOn, (*testStores).env, main.runChild, main.watchSignalsWhileChildRuns' signal.Notify); it sets a package variable the package's other tests read (main.runSecretOn, (*testStores).env, main.runChild, which sets runningChildren).
	const secret = "hunter2pw-selector-5f21a8"
	t.Run("CLOUDSDK_CORE_ACCOUNT", func(t *testing.T) {
		fake := gcptest.NewFakeSecretManager()
		stores := newTestStores(t)
		gcptest.UseFake(t, &stores.gcp, fake)
		gcptest.UseNoADC(t, &stores.gcp)
		gcptest.UseGcloud(t, &stores.gcp, "ada@example.com", "grace@example.com")
		t.Setenv("CLOUDSDK_CORE_ACCOUNT", secret+"@example.com")
		startSecretBrokerWith(t, gcpTestSettings(), alwaysServed)

		_, stderr, code := runSecretOn(t, stores, "list")
		if code != 1 {
			t.Fatalf("exit %d, stderr %q; want 1", code, stderr)
		}
		wantNamedNotPrinted(t, "stderr", stderr, []string{"CLOUDSDK_CORE_ACCOUNT names an account gcloud holds no login for (not printed; it holds ada@example.com, grace@example.com)"}, []string{secret}...)
	})
	t.Run("control: CLOUDSDK_CORE_ACCOUNT naming a login gcloud holds", func(t *testing.T) {
		fake := gcptest.NewFakeSecretManager()
		stores := newTestStores(t)
		gcptest.UseFake(t, &stores.gcp, fake)
		gcptest.UseNoADC(t, &stores.gcp)
		gcptest.UseGcloud(t, &stores.gcp, "ada@example.com", "grace@example.com")
		t.Setenv("CLOUDSDK_CORE_ACCOUNT", "grace@example.com")
		startSecretBrokerWith(t, gcpTestSettings(), alwaysServed)
		if _, stderr, code := runSecretOn(t, stores, "list"); code != 0 {
			t.Fatalf("exit %d, stderr %q; want 0", code, stderr)
		}
	})
	for _, gcloud := range []bool{true, false} {
		t.Run(fmt.Sprintf("CLOUDSDK_ACTIVE_CONFIG_NAME, gcloud on PATH %v", gcloud), func(t *testing.T) {
			fake := gcptest.NewFakeSecretManager()
			stores := newTestStores(t)
			gcptest.UseFake(t, &stores.gcp, fake)
			gcptest.HoldScratchTest(fake)
			gcptest.StartMetadataServer(t, "machine@example.iam.gserviceaccount.com")
			gcptest.UseGcloudConfigurations(t, &stores.gcp, "box", gcptest.VMConfigurations)
			if !gcloud {
				t.Setenv("PATH", t.TempDir())
			}
			t.Setenv("CLOUDSDK_ACTIVE_CONFIG_NAME", secret)
			startSecretBrokerWith(t, gcpTestSettings(), gcpServedBy(fake, gcpTestSettings()))

			_, stderr, code := runSecretOn(t, stores, "show", "SCRATCH_TEST")
			if code != 1 {
				t.Fatalf("exit %d, stderr %q; want 1", code, stderr)
			}
			wantNamedNotPrinted(t, "stderr", stderr, []string{"CLOUDSDK_ACTIVE_CONFIG_NAME names a gcloud configuration this machine does not hold (not printed; gcloud configurations here: box, person)"}, []string{secret}...)
		})
	}
	t.Run("control: CLOUDSDK_ACTIVE_CONFIG_NAME naming a configuration this machine holds", func(t *testing.T) {
		fake := gcptest.NewFakeSecretManager()
		stores := newTestStores(t)
		gcptest.UseFake(t, &stores.gcp, fake)
		gcptest.HoldScratchTest(fake)
		gcptest.StartMetadataServer(t, "machine@example.iam.gserviceaccount.com")
		gcptest.UseGcloudConfigurations(t, &stores.gcp, "box", gcptest.VMConfigurations)
		t.Setenv("CLOUDSDK_ACTIVE_CONFIG_NAME", "person")
		startSecretBrokerWith(t, gcpTestSettings(), gcpServedBy(fake, gcpTestSettings()))
		if _, stderr, code := runSecretOn(t, stores, "show", "SCRATCH_TEST"); code != 0 {
			t.Fatalf("exit %d, stderr %q; want 0", code, stderr)
		}
	})
}

func TestGcloudsStandardErrorIsNotPrinted(t *testing.T) {
	// Not parallel: it sets environment variables of the whole process (t.Setenv); it signals the test process or changes its signal handling (main.runSecretOn, (*testStores).env, main.runChild, main.watchSignalsWhileChildRuns' signal.Notify); it sets a package variable the package's other tests read (main.runSecretOn, (*testStores).env, main.runChild, which sets runningChildren).
	const secret = "hunter2pw-gcloudstderr-7c40b2"
	refused := `echo "ERROR: (gcloud.auth.print-access-token) There was a problem refreshing your current auth tokens: ('invalid_grant: echo of ` + secret + `', {'error': 'invalid_grant', 'error_description': 'echo of ` + secret + `'})" >&2; exit 1`
	for _, row := range []struct {
		name, authList, token string
		code                  int
		want                  string
	}{
		{"the token refresh", `printf '%s\n' '[{"account":"ada@example.com","status":"ACTIVE"}]'`, refused, 1,
			"`gcloud auth print-access-token` failed for ada@example.com: exit status 1: run the same gcloud command yourself to see its message"},
		{"the login list", strings.ReplaceAll(refused, "print-access-token", "list"), `printf '%s\n' 'unused'`, 1,
			"`gcloud auth list` failed: exit status 1: run the same gcloud command yourself to see its message"},
		{"control: a gcloud that answers", `printf '%s\n' '[{"account":"ada@example.com","status":"ACTIVE"}]'`, `printf '%s\n' ` + shellword.Word(gcptest.StubTokenPrefix+"ada@example.com"), 0,
			"using the active gcloud account (gcloud configuration default): ada@example.com"},
	} {
		t.Run(row.name, func(t *testing.T) {
			stores := newTestStores(t)
			gcptest.UsePathGcloud(&stores.gcp)
			gcptest.UseNoADC(t, &stores.gcp)
			script := strings.Join([]string{
				"#!/bin/sh",
				`case "$1 $2" in`,
				`"auth list") ` + row.authList + ` ;;`,
				`"config list") printf '%s\n' '{"auth":{}}' ;;`,
				`"auth print-access-token") ` + row.token + ` ;;`,
				`*) exit 2 ;;`,
				"esac",
				"",
			}, "\n")
			dir := t.TempDir()
			if err := testexec.WriteFile(filepath.Join(dir, "gcloud"), []byte(script), 0o755); err != nil {
				t.Fatal(err)
			}
			t.Setenv("PATH", dir)
			t.Setenv("CLOUDSDK_CORE_ACCOUNT", "")
			fake := gcptest.NewFakeSecretManager()
			gcptest.UseFake(t, &stores.gcp, fake)
			startSecretBrokerWith(t, gcpTestSettings(), gcpServedBy(fake, gcpTestSettings()))

			_, stderr, code := runSecretOn(t, stores, "list")
			if code != row.code {
				t.Fatalf("exit %d, stderr %q; want %d", code, stderr, row.code)
			}
			wantNamedNotPrinted(t, "stderr", stderr, []string{row.want}, []string{secret, "error_description"}...)
		})
	}
}

func TestTheWellKnownCredentialsFileIsNamedByItsSettingNeverItsPath(t *testing.T) {
	// Not parallel: it sets environment variables of the whole process (t.Setenv); it signals the test process or changes its signal handling (main.runSecretOn, (*testStores).env, main.runChild, main.watchSignalsWhileChildRuns' signal.Notify); it sets a package variable the package's other tests read (main.runSecretOn, (*testStores).env, main.runChild, which sets runningChildren).
	secret := "hunter2pw-" + "wellknown-" + strings.Repeat("a1b2c3d4", 40)
	const named = "the well-known credentials file (application_default_credentials.json in the directory CLOUDSDK_CONFIG names)"
	for _, row := range []struct {
		name string
		dir  func(t *testing.T) string
		code int
		want string
	}{
		{"a long credential in CLOUDSDK_CONFIG", func(*testing.T) string { return secret }, 1,
			"read " + named + ": open: file name too long"},
		{"CLOUDSDK_CONFIG names a file", func(t *testing.T) string {
			path := filepath.Join(t.TempDir(), secret[:40])
			if err := os.WriteFile(path, []byte("x"), 0o600); err != nil {
				t.Fatal(err)
			}
			return path
		}, 1, "read " + named + ": open: not a directory"},
		{"control: CLOUDSDK_CONFIG names a directory that holds a key file", func(t *testing.T) string {
			dir := filepath.Join(t.TempDir(), secret[:40])
			gcptest.WriteServiceAccountFile(t, filepath.Join(dir, "application_default_credentials.json"), "gac@example.iam.gserviceaccount.com", gcptest.StartGoogleTokenServer(t))
			return dir
		}, 0, "using " + named + ": gac@example.iam.gserviceaccount.com"},
	} {
		t.Run(row.name, func(t *testing.T) {
			fake := gcptest.NewFakeSecretManager()
			stores := newTestStores(t)
			gcptest.UseCredentialsFileLoading(&stores.gcp)
			gcptest.UseFake(t, &stores.gcp, fake)
			gcptest.HoldScratchTest(fake)
			gcptest.StartMetadataServer(t, "machine@example.iam.gserviceaccount.com")
			gcptest.UseGcloudConfigurations(t, &stores.gcp, "box", gcptest.VMConfigurations)
			t.Setenv("CLOUDSDK_CONFIG", row.dir(t))
			startSecretBrokerWith(t, gcpTestSettings(), gcpServedBy(fake, gcpTestSettings()))
			_, stderr, code := runSecretOn(t, stores, "show", "SCRATCH_TEST")
			if code != row.code {
				t.Fatalf("exit %d, stderr %q; want %d", code, stderr, row.code)
			}
			wantNamedNotPrinted(t, "stderr", stderr, []string{row.want}, "hunter2pw-")
		})
	}
}

func TestAnAccountGooglesAnswerNamesPrintsOnlyWhereItIsAServiceAccounts(t *testing.T) {
	// Not parallel: it sets environment variables of the whole process (t.Setenv); it signals the test process or changes its signal handling (main.runSecretOn, (*testStores).env, main.runChild, main.watchSignalsWhileChildRuns' signal.Notify); it sets a package variable the package's other tests read (main.refuseValueReads, which sets secretStdin).
	planted := "hunter2pw-" + "accountanswer-" + "c71d"
	for _, row := range []struct {
		name, email, want string
		owner             bool
	}{
		{"the metadata server's email, two lines", planted + "\nagent-secrets secret list: forged line", "using the metadata server: this machine's or this pod's identity", false},
		{"control: the metadata server's email, a service account's", "machine@example.iam.gserviceaccount.com", "using the metadata server: machine@example.iam.gserviceaccount.com", false},
		{"userinfo's email, no person's", planted, "names the access token in CLOUDSDK_AUTH_ACCESS_TOKEN as an account that is no person's email (not printed", true},
		{"control: userinfo's email, Compute Engine's default service account", "123456789012-compute@developer.gserviceaccount.com", "as the service account 123456789012-compute@developer.gserviceaccount.com, which is no person's email", true},
	} {
		t.Run(row.name, func(t *testing.T) {
			fake := gcptest.NewFakeSecretManager()
			stores := newTestStores(t)
			gcptest.UseFake(t, &stores.gcp, fake)
			gcptest.UseNoADC(t, &stores.gcp)
			gcptest.UseNoGcloud(t, &stores.gcp)
			args := []string{"list"}
			if row.owner {
				stores.gcp.Userinfo = func(context.Context, *google.Credentials) (string, error) { return row.email, nil }
				t.Setenv("CLOUDSDK_AUTH_ACCESS_TOKEN", "lent-ada-token")
				args = []string{"create", "NEW_TEST", "--owner", "me", "--tier", "agent"}
			} else {
				gcptest.UseIdentity(t, &stores.gcp, "", row.email)
			}
			broker := startSecretBrokerWith(t, gcpTestSettings(), gcpServedBy(fake, gcpTestSettings()))
			refuseValueReads(t)
			_, stderr, _ := runSecretOn(t, stores, args...)
			wantNamedNotPrinted(t, "stderr", stderr, []string{row.want}, "hunter2pw-", "forged line")
			if row.owner {
				requireNothingWritten(t, fake, broker)
			}
		})
	}
}
