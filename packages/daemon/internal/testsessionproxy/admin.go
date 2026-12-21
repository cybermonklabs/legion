package testsessionproxy

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/json"
	"encoding/pem"
	"errors"
	"io"
	"math/big"
	"net/http"
	"net/http/httptest"
	"slices"
	"sync"
	"testing"
	"time"

	sqladmin "google.golang.org/api/sqladmin/v1beta4"
)

const (
	connectSettingsPath       = "/sql/v1beta4/projects/example-project/instances/example-instance/connectSettings"
	generateEphemeralCertPath = "/sql/v1beta4/projects/example-project/instances/example-instance:generateEphemeralCert"
)

type AdminCall struct {
	Path, Authorization, AccessToken string
	Complete                         bool
}

type AdminAPI struct {
	URL         string
	PrivateIP   string
	BeforeIssue func(context.Context, string) error

	t     testing.TB
	ca    *x509.Certificate
	caKey *ecdsa.PrivateKey
	caPEM string

	mu     sync.Mutex
	calls  []AdminCall
	issued map[string]string
	serial int64
}

func NewAdminAPI(t testing.TB) *AdminAPI {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatalf("generate the server CA's key: %v", err)
	}
	now := time.Now()
	template := &x509.Certificate{
		SerialNumber:          big.NewInt(1),
		Subject:               pkix.Name{CommonName: "example-instance server CA"},
		NotBefore:             now.Add(-time.Hour),
		NotAfter:              now.Add(24 * time.Hour),
		IsCA:                  true,
		BasicConstraintsValid: true,
		KeyUsage:              x509.KeyUsageCertSign,
	}
	der, err := x509.CreateCertificate(rand.Reader, template, template, key.Public(), key)
	if err != nil {
		t.Fatalf("create the server CA: %v", err)
	}
	ca, err := x509.ParseCertificate(der)
	if err != nil {
		t.Fatalf("parse the server CA: %v", err)
	}
	f := &AdminAPI{t: t, ca: ca, caKey: key, caPEM: certificatePEM(der)}
	server := httptest.NewServer(f)
	t.Cleanup(func() { StopServing(server) })
	f.URL = server.URL
	return f
}

func (f *AdminAPI) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	call := AdminCall{Path: r.URL.Path, Authorization: r.Header.Get("Authorization")}
	switch {
	case r.Method == http.MethodGet && r.URL.Path == connectSettingsPath:
		call.Complete = true
		f.record(call)
		ipType, address := "PRIMARY", "127.0.0.1"
		if f.PrivateIP != "" {
			ipType, address = "PRIVATE", f.PrivateIP
		}
		WriteJSON(f.t, w, &sqladmin.ConnectSettings{
			Region:          "us-central1",
			DatabaseVersion: "POSTGRES_16",
			BackendType:     "SECOND_GEN",
			IpAddresses:     []*sqladmin.IpMapping{{Type: ipType, IpAddress: address}},
			ServerCaCert:    &sqladmin.SslCert{Cert: f.caPEM},
		})
	case r.Method == http.MethodPost && r.URL.Path == generateEphemeralCertPath:
		// Record the authorization even when the connector abandons the body.
		i := f.record(call)
		var body sqladmin.GenerateEphemeralCertRequest
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			// A canceled refresh can end between its headers and body. Its
			// incomplete record must not be mistaken for an empty login token.
			if errors.Is(err, io.ErrUnexpectedEOF) || errors.Is(err, io.EOF) {
				return
			}
			f.t.Errorf("read the body of generateEphemeralCert: %v", err)
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		f.completeCall(i, body.AccessToken)
		if f.BeforeIssue != nil {
			if err := f.BeforeIssue(r.Context(), body.AccessToken); err != nil {
				http.Error(w, err.Error(), http.StatusBadRequest)
				return
			}
		}
		cert, err := f.issue(body.PublicKey)
		if err != nil {
			f.t.Errorf("issue the ephemeral certificate: %v", err)
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		f.mu.Lock()
		if f.issued == nil {
			f.issued = make(map[string]string)
		}
		f.issued[cert] = body.AccessToken
		f.mu.Unlock()
		WriteJSON(f.t, w, &sqladmin.GenerateEphemeralCertResponse{EphemeralCert: &sqladmin.SslCert{Cert: cert}})
	default:
		f.record(call)
		f.t.Errorf("the connector called %s %s, which the Admin API fake does not answer", r.Method, r.URL.Path)
		http.Error(w, "not found", http.StatusNotFound)
	}
}

func (f *AdminAPI) certificateToken(cert *x509.Certificate) string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.issued[certificatePEM(cert.Raw)]
}

func (f *AdminAPI) issue(publicKeyPEM string) (string, error) {
	block, _ := pem.Decode([]byte(publicKeyPEM))
	if block == nil {
		return "", errors.New("the public key is not PEM")
	}
	key, err := x509.ParsePKIXPublicKey(block.Bytes)
	if err != nil {
		return "", err
	}
	f.mu.Lock()
	f.serial++
	serial := f.serial + 1
	f.mu.Unlock()
	now := time.Now()
	der, err := x509.CreateCertificate(rand.Reader, &x509.Certificate{
		SerialNumber: big.NewInt(serial),
		Subject:      pkix.Name{CommonName: "legion-sessions"},
		NotBefore:    now.Add(-time.Minute),
		NotAfter:     now.Add(time.Hour),
		KeyUsage:     x509.KeyUsageDigitalSignature,
		ExtKeyUsage:  []x509.ExtKeyUsage{x509.ExtKeyUsageClientAuth},
	}, f.ca, key, f.caKey)
	if err != nil {
		return "", err
	}
	return certificatePEM(der), nil
}

func (f *AdminAPI) record(call AdminCall) int {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.calls = append(f.calls, call)
	return len(f.calls) - 1
}

func (f *AdminAPI) completeCall(i int, accessToken string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.calls[i].AccessToken = accessToken
	f.calls[i].Complete = true
}

func (f *AdminAPI) Requests() []AdminCall {
	f.mu.Lock()
	defer f.mu.Unlock()
	return slices.Clone(f.calls)
}

func certificatePEM(der []byte) string {
	return string(pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der}))
}
