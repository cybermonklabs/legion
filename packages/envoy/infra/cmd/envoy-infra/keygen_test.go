package main

import (
	"bytes"
	"crypto/ed25519"
	"encoding/base64"
	"encoding/pem"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"cloud.google.com/go/secretmanager/apiv1/secretmanagerpb"
	"github.com/stretchr/testify/require"
	"google.golang.org/grpc"
	"google.golang.org/grpc/credentials"

	"github.com/sjawhar/envoy/infra/writerhold"
	"github.com/sjawhar/envoy/internal/cipher/secretstore/gcp/gcptest"
	"github.com/sjawhar/envoy/internal/testgrpc"
)

// `hold keygen` as a stand-up's Job runs it: the built command on Secret Manager's own client, with
// the pod's identity from GKE's metadata server, which refuses the first token as it does before a
// new Workload Identity member applies. The run then waits out one real interval of 15 seconds.
func TestHoldKeygenWaitsForItsPodsNewIdentity(t *testing.T) {
	t.Parallel()
	binary := buildCLI(t, "envoy-infra")
	const name = "projects/example-project/secrets/" + writerhold.SigningKeySecret
	secret := func(annotations map[string]string) *secretmanagerpb.Secret {
		return &secretmanagerpb.Secret{Name: name, Etag: "0", Annotations: annotations}
	}
	fake := gcptest.NewFakeSecretManager()
	fake.Secrets[name] = &gcptest.FakeSecret{Secret: secret(map[string]string{"owner": "example"})}

	// A certificate for 127.0.0.1 that the command trusts through SSL_CERT_FILE.
	https := httptest.NewTLSServer(http.NotFoundHandler())
	t.Cleanup(https.Close)
	home := t.TempDir()
	roots := filepath.Join(home, "roots.pem")
	require.NoError(t, os.WriteFile(roots, pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: https.Certificate().Raw}), 0o600))
	server := grpc.NewServer(grpc.Creds(credentials.NewServerTLSFromCert(&https.TLS.Certificates[0])), grpc.UnaryInterceptor(fake.Intercept))
	secretmanagerpb.RegisterSecretManagerServiceServer(server, fake)
	endpoint := testgrpc.Serve(t, server)

	var tokenRequests atomic.Int32
	metadata := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Metadata-Flavor", "Google")
		if r.URL.Path != gcptest.MetadataTokenPath {
			http.NotFound(w, r)
			return
		}
		if tokenRequests.Add(1) == 1 {
			http.Error(w, "the pod's member has not applied", http.StatusForbidden)
			return
		}
		_, _ = w.Write([]byte(`{"access_token":"example-access-token","expires_in":3600,"token_type":"Bearer"}`))
	}))
	t.Cleanup(metadata.Close)

	keygen := func() (code int, stdout, stderr string) {
		var out, errs bytes.Buffer
		cmd := exec.Command(binary, "hold", "keygen", "--signing-key-secret", name)
		cmd.Env = []string{"PATH=/usr/bin:/bin", "HOME=" + home, "SSL_CERT_FILE=" + roots,
			"SECRET_MANAGER_ENDPOINT=https://" + endpoint, "GCE_METADATA_HOST=" + strings.TrimPrefix(metadata.URL, "http://")}
		cmd.Stdout, cmd.Stderr = &out, &errs
		var exit *exec.ExitError
		if err := cmd.Run(); err != nil && !errors.As(err, &exit) {
			t.Fatalf("run hold keygen: %v", err)
		}
		return cmd.ProcessState.ExitCode(), out.String(), errs.String()
	}
	stored := func() (annotations map[string]string, payloads [][]byte) {
		fake.Mu.Lock()
		defer fake.Mu.Unlock()
		return fake.Secrets[name].Secret.GetAnnotations(), fake.Secrets[name].Payloads
	}

	began := time.Now()
	code, stdout, stderr := keygen()
	require.Zero(t, code, stderr)
	require.GreaterOrEqual(t, time.Since(began), 15*time.Second)
	require.Contains(t, stderr, "failed: Unauthenticated; a new grant can take minutes to apply")
	made := []string{"GetSecret", "AccessSecretVersion", "AccessSecretVersion", "UpdateSecret", "AccessSecretVersion", "AddSecretVersion", "AccessSecretVersion", "GetSecret"}
	require.Equal(t, made, fake.Called(), "the first is the admitted try's: Secret Manager gets no call without a token")
	annotations, payloads := stored()
	require.Len(t, payloads, 1)
	seedBytes, err := base64.RawURLEncoding.DecodeString(string(payloads[0]))
	require.NoError(t, err)
	half := base64.RawURLEncoding.EncodeToString(ed25519.NewKeyFromSeed(seedBytes).Public().(ed25519.PublicKey))
	require.Equal(t, half+"\n", stdout)
	require.Equal(t, map[string]string{"owner": "example", writerhold.PublicKeyAnnotation: half}, annotations)

	code, stdout, stderr = keygen()
	require.Zero(t, code, stderr)
	require.Equal(t, half+"\n", stdout)
	require.Equal(t, append(made, "GetSecret", "AccessSecretVersion"), fake.Called(), "a rerun on the recorded key wrote something")

	fake.Mu.Lock()
	unrecorded := *fake.Secrets[name]
	unrecorded.Secret = secret(nil)
	fake.Secrets[name] = &unrecorded
	fake.Mu.Unlock()
	code, stdout, stderr = keygen()
	require.Equal(t, 1, code, stderr)
	require.Empty(t, stdout)
	require.Contains(t, stderr, "records no public half; nothing was written")
	annotations, payloads = stored()
	require.Empty(t, annotations)
	require.Len(t, payloads, 1)
}
